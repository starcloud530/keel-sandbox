package sandbox

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type shellMeta struct {
	ShellID       string            `json:"shellId"`
	Status        ShellStatus       `json:"status"`
	Cwd           string            `json:"cwd"`
	CreatedAt     string            `json:"createdAt"`
	LastUsedAt    string            `json:"lastUsedAt"`
	Path          string            `json:"path,omitempty"`
	Export        map[string]string `json:"export,omitempty"`
	IdleTimeoutMs int               `json:"idleTimeoutMs"`
}

type liveShell struct {
	meta      shellMeta
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdoutBuf strings.Builder
	stderrBuf strings.Builder
	mu        sync.Mutex
	queue     chan func()
	idleTimer *time.Timer
	closed    bool
}

// Shells manages persistent bash sessions.
type Shells struct {
	exec        *roomExec
	assertAlive func() error
	approve     Approver
	env         *EnvStore
	metaRoot    string

	mu   sync.Mutex
	live map[string]*liveShell
	dead map[string]shellMeta
}

func newShells(execCfg *roomExec, assertAlive func() error, approve Approver, env *EnvStore) *Shells {
	return &Shells{
		exec:        execCfg,
		assertAlive: assertAlive,
		approve:     approve,
		env:         env,
		metaRoot:    filepath.Join(execCfg.spec.WorkspaceRoot, ShellsMetaDir),
		live:        make(map[string]*liveShell),
		dead:        make(map[string]shellMeta),
	}
}

func newShellID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	// UUID-like
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (s *Shells) ensureMetaDir() error {
	return os.MkdirAll(s.metaRoot, 0o755)
}

func (s *Shells) persist(meta shellMeta) error {
	if err := s.ensureMetaDir(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(s.metaRoot, meta.ShellID+".json"), b, 0o644)
}

func (s *Shells) touch(shell *liveShell) {
	shell.mu.Lock()
	if shell.closed {
		shell.mu.Unlock()
		return
	}
	shell.meta.LastUsedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if shell.idleTimer != nil {
		shell.idleTimer.Stop()
		shell.idleTimer = nil
	}
	if shell.meta.IdleTimeoutMs > 0 {
		id := shell.meta.ShellID
		shell.idleTimer = time.AfterFunc(time.Duration(shell.meta.IdleTimeoutMs)*time.Millisecond, func() {
			_ = s.killShell(id)
		})
	}
	meta := shell.meta
	shell.mu.Unlock()
	go func() { _ = s.persist(meta) }()
}

func (s *Shells) killShell(shellID string) error {
	s.mu.Lock()
	shell, ok := s.live[shellID]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	delete(s.live, shellID)
	s.mu.Unlock()

	shell.mu.Lock()
	if shell.idleTimer != nil {
		shell.idleTimer.Stop()
	}
	shell.meta.Status = ShellDead
	shell.meta.LastUsedAt = time.Now().UTC().Format(time.RFC3339Nano)
	shell.closed = true
	meta := shell.meta
	cmd := shell.cmd
	stdin := shell.stdin
	shell.mu.Unlock()

	s.mu.Lock()
	s.dead[shellID] = meta
	s.mu.Unlock()
	_ = s.persist(meta)

	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = killProcessGroup(cmd)
	}
	return nil
}

// Create starts a persistent bash.
func (s *Shells) Create(ctx context.Context, opts ShellCreateOptions) (ShellCreateResult, error) {
	if err := s.assertAlive(); err != nil {
		return ShellCreateResult{}, err
	}
	if err := s.ensureMetaDir(); err != nil {
		return ShellCreateResult{}, err
	}
	cwdPath := "."
	if opts.Cwd != "" {
		cwdPath = opts.Cwd
	}
	cwd, err := ResolveSandboxPath(s.exec.spec.Paths, s.exec.spec.WorkspaceRoot, cwdPath)
	if err != nil {
		return ShellCreateResult{}, err
	}
	idleMs := int(DefaultIdleTimeout / time.Millisecond)
	if opts.IdleTimeoutMs != nil {
		idleMs = *opts.IdleTimeoutMs
		if idleMs < 0 {
			idleMs = 0
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	shellID := newShellID()
	meta := shellMeta{
		ShellID:       shellID,
		Status:        ShellActive,
		Cwd:           cwd,
		CreatedAt:     now,
		LastUsedAt:    now,
		IdleTimeoutMs: idleMs,
	}
	if opts.Path != "" {
		meta.Path = opts.Path
	}
	if len(opts.Export) > 0 {
		meta.Export = copyMap(opts.Export)
	}

	argv, err := s.exec.Wrap([]string{"/bin/bash", "--noprofile", "--norc"})
	if err != nil {
		return ShellCreateResult{}, err
	}
	// Room env is applied once, at create. Shell path/export win on conflict.
	// init runs inside this process, so it (and children it spawns) inherit the merge.
	room, err := s.roomEnv()
	if err != nil {
		return ShellCreateResult{}, err
	}
	launch := s.exec.commandLaunch(argv, room, meta.Path, meta.Export)
	cmd := exec.Command(launch.Argv[0], launch.Argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = launch.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return ShellCreateResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return ShellCreateResult{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return ShellCreateResult{}, err
	}

	shell := &liveShell{
		meta:  meta,
		cmd:   cmd,
		stdin: stdin,
		queue: make(chan func(), 64),
	}

	if err := cmd.Start(); err != nil {
		return ShellCreateResult{}, fmt.Errorf("shell 启动失败: %v", err)
	}

	go s.readStream(shell, stdout, true)
	go s.readStream(shell, stderr, false)
	go s.worker(shell)
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		_, still := s.live[shellID]
		s.mu.Unlock()
		if still {
			_ = s.killShell(shellID)
		}
	}()

	s.mu.Lock()
	s.live[shellID] = shell
	s.mu.Unlock()
	_ = s.persist(meta)
	s.touch(shell)

	logs := ""
	if strings.TrimSpace(opts.Init) != "" {
		// Approval happens inside RunIn (same as a normal shell command).
		timeout := 60_000
		res, err := s.RunIn(ctx, shellID, opts.Init, CommandRunOptions{TimeoutMs: &timeout})
		if err != nil {
			if _, ok := err.(*ApprovalDenied); ok {
				_ = s.killShell(shellID)
				return ShellCreateResult{}, err
			}
			logs = err.Error()
		} else {
			parts := []string{}
			if res.Stdout != "" {
				parts = append(parts, res.Stdout)
			}
			if res.Stderr != "" {
				parts = append(parts, res.Stderr)
			}
			logs = strings.Join(parts, "\n")
		}
	}

	shell.mu.Lock()
	status := shell.meta.Status
	cwdOut := shell.meta.Cwd
	shell.mu.Unlock()

	return ShellCreateResult{
		ShellID: shellID,
		Status:  status,
		Logs:    logs,
		Cwd:     cwdOut,
	}, nil
}

func (s *Shells) readStream(shell *liveShell, r io.Reader, isStdout bool) {
	br := bufio.NewReader(r)
	buf := make([]byte, 4096)
	for {
		n, err := br.Read(buf)
		if n > 0 {
			shell.mu.Lock()
			if isStdout {
				shell.stdoutBuf.Write(buf[:n])
			} else {
				shell.stderrBuf.Write(buf[:n])
			}
			shell.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (s *Shells) worker(shell *liveShell) {
	for fn := range shell.queue {
		fn()
	}
}

// CwdOf returns live shell cwd.
func (s *Shells) CwdOf(shellID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sh, ok := s.live[shellID]
	if !ok {
		return "", false
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.meta.Cwd, true
}

// List returns active and dead shells.
func (s *Shells) List() ([]ShellInfo, error) {
	if err := s.assertAlive(); err != nil {
		return nil, err
	}
	items := make([]ShellInfo, 0)
	seen := map[string]bool{}

	s.mu.Lock()
	for _, sh := range s.live {
		sh.mu.Lock()
		items = append(items, infoOf(sh.meta))
		seen[sh.meta.ShellID] = true
		sh.mu.Unlock()
	}
	for id, meta := range s.dead {
		if seen[id] {
			continue
		}
		items = append(items, infoOf(meta))
		seen[id] = true
	}
	s.mu.Unlock()

	_ = s.ensureMetaDir()
	entries, err := os.ReadDir(s.metaRoot)
	if err == nil {
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".json") {
				continue
			}
			id := strings.TrimSuffix(name, ".json")
			if seen[id] {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.metaRoot, name))
			if err != nil {
				continue
			}
			var meta shellMeta
			if json.Unmarshal(b, &meta) != nil || meta.ShellID == "" {
				continue
			}
			meta.Status = ShellDead
			items = append(items, infoOf(meta))
			seen[id] = true
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt < items[j].CreatedAt
	})
	return items, nil
}

// roomEnv is the raw room map. Nil store means no room env.
func (s *Shells) roomEnv() (map[string]string, error) {
	if s.env == nil {
		return nil, nil
	}
	return s.env.Snapshot()
}

// RunIn executes a command inside a persistent shell.
// The room env is not consulted here: the shell already received it at Create.
func (s *Shells) RunIn(ctx context.Context, shellID, command string, opts CommandRunOptions) (CommandResult, error) {
	if err := s.assertAlive(); err != nil {
		return CommandResult{}, err
	}
	s.mu.Lock()
	shell, ok := s.live[shellID]
	s.mu.Unlock()
	if !ok {
		return CommandResult{}, fmt.Errorf("没有活着的 shell %s", shellID)
	}

	if err := AssertApproved(ctx, s.approve, ApprovalRequest{Type: ApprovalRun, Command: command}); err != nil {
		return CommandResult{}, err
	}

	if !opts.PreAcquired {
		acquireFn := s.exec.AcquireSlots
		if opts.Background {
			acquireFn = s.exec.AcquireBgSlots
		}
		releaseSlots, err := acquireFn(ctx, opts.QueueTimeout)
		if err != nil {
			return CommandResult{}, err
		}
		defer releaseSlots()
	}

	runCommand := command
	if opts.Cwd != "" {
		resolved, err := ResolveSandboxPath(s.exec.spec.Paths, s.exec.spec.WorkspaceRoot, opts.Cwd)
		if err != nil {
			return CommandResult{}, err
		}
		runCommand = "cd " + shellQuote(resolved) + " && " + command
	}

	type result struct {
		res CommandResult
		err error
	}
	ch := make(chan result, 1)
	shell.queue <- func() {
		res, err := s.runPayload(ctx, shell, runCommand, opts)
		ch <- result{res, err}
	}
	select {
	case <-ctx.Done():
		return CommandResult{}, ctx.Err()
	case r := <-ch:
		return r.res, r.err
	}
}

func (s *Shells) runPayload(ctx context.Context, shell *liveShell, command string, opts CommandRunOptions) (CommandResult, error) {
	shell.mu.Lock()
	if shell.closed {
		shell.mu.Unlock()
		return CommandResult{}, fmt.Errorf("shell %s 已不可写", shell.meta.ShellID)
	}
	// Pause idle timer while an active command is running (soft idle wait).
	if shell.idleTimer != nil {
		shell.idleTimer.Stop()
		shell.idleTimer = nil
	}
	startStdout := shell.stdoutBuf.Len()
	startStderr := shell.stderrBuf.Len()
	shell.mu.Unlock()

	// High-entropy marker passed as printf arg (not format string).
	marker := "__KEEL_" + strings.ReplaceAll(newShellID(), "-", "") + "__"
	scriptPath := filepath.Join(s.metaRoot, shell.meta.ShellID+".cmd.sh")
	if err := os.WriteFile(scriptPath, []byte(command+"\n"), 0o600); err != nil {
		return CommandResult{}, err
	}
	defer func() { _ = os.Remove(scriptPath) }()
	payload := fmt.Sprintf(
		". %s\n__keel_ec=$?\nprintf '\\n%%s:%%s:%%s\\n' %s \"$__keel_ec\" \"$(pwd -P)\"\n",
		shellQuote(scriptPath),
		shellQuote(marker),
	)

	done := make(chan struct {
		exitCode int
		cwd      string
		stdout   string
		stderr   string
		err      error
	}, 1)

	go func() {
		res := waitForMarker(shell, marker, startStdout, startStderr, opts.TimeoutMs)
		done <- res
	}()

	if _, err := io.WriteString(shell.stdin, payload); err != nil {
		return CommandResult{}, fmt.Errorf("shell %s 已不可写", shell.meta.ShellID)
	}

	select {
	case <-ctx.Done():
		_ = s.killShell(shell.meta.ShellID)
		return CommandResult{}, ctx.Err()
	case r := <-done:
		if r.err != nil {
			_ = s.killShell(shell.meta.ShellID)
			return CommandResult{}, r.err
		}
		limit := OutputLimit(opts.MaxOutputChars)
		stdout, outTrunc := Clip(r.stdout, limit)
		stderr, errTrunc := Clip(r.stderr, limit)
		shell.mu.Lock()
		if r.cwd != "" {
			shell.meta.Cwd = r.cwd
		}
		shell.mu.Unlock()
		s.touch(shell)
		return CommandResult{
			Stdout:    stdout,
			Stderr:    stderr,
			ExitCode:  r.exitCode,
			Truncated: outTrunc || errTrunc,
			ShellID:   shell.meta.ShellID,
		}, nil
	}
}

func waitForMarker(shell *liveShell, marker string, startStdout, startStderr int, timeoutMs *int) (out struct {
	exitCode int
	cwd      string
	stdout   string
	stderr   string
	err      error
}) {
	prefix := "\n" + marker + ":"
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(marker) + `:(\d+):(.*)\r?\n`)
	deadline := time.Time{}
	if timeoutMs != nil && *timeoutMs > 0 {
		deadline = time.Now().Add(time.Duration(*timeoutMs) * time.Millisecond)
	}
	for {
		shell.mu.Lock()
		full := shell.stdoutBuf.String()
		if startStdout > len(full) {
			startStdout = len(full)
		}
		slice := full[startStdout:]
		idx := strings.Index(slice, prefix)
		if idx >= 0 {
			fromMarker := slice[idx+1:] // drop leading newline → "MARKER:code:cwd\n..."
			loc := re.FindStringIndex(fromMarker)
			m := re.FindStringSubmatch(fromMarker)
			if loc != nil && m != nil {
				stdout := slice[:idx]
				errFull := shell.stderrBuf.String()
				if startStderr > len(errFull) {
					startStderr = len(errFull)
				}
				stderr := errFull[startStderr:]
				consumed := startStdout + idx + 1 + loc[1]
				shell.stdoutBuf.Reset()
				shell.stdoutBuf.WriteString(full[consumed:])
				shell.stderrBuf.Reset()
				shell.mu.Unlock()
				out.exitCode = atoi(m[1])
				out.cwd = strings.TrimSpace(m[2])
				out.stdout = stdout
				out.stderr = stderr
				return
			}
		}
		closed := shell.closed
		shell.mu.Unlock()
		if closed {
			out.err = fmt.Errorf("shell 已退出")
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			out.err = fmt.Errorf("shell 命令超时 %dms", *timeoutMs)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// KillAll stops all live shells.
func (s *Shells) KillAll() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.live))
	for id := range s.live {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		_ = s.killShell(id)
	}
}

func infoOf(meta shellMeta) ShellInfo {
	info := ShellInfo{
		ShellID:    meta.ShellID,
		Status:     meta.Status,
		Cwd:        meta.Cwd,
		CreatedAt:  meta.CreatedAt,
		LastUsedAt: meta.LastUsedAt,
	}
	if meta.Path != "" {
		info.Path = meta.Path
	}
	if len(meta.Export) > 0 {
		info.Export = copyMap(meta.Export)
	}
	return info
}

func shellQuote(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
