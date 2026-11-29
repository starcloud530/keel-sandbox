package sandbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ExecStatus explicitly distinguishes normal exit, timeout, active cancellation, and room TTL expiry (#6).
type ExecStatus string

const (
	ExecStatusRunning   ExecStatus = "running"
	ExecStatusCompleted ExecStatus = "completed"
	ExecStatusTimeout   ExecStatus = "timeout"
	ExecStatusCancelled ExecStatus = "cancelled"
	ExecStatusExpired   ExecStatus = "expired"
	ExecStatusFailed    ExecStatus = "failed"
)

// RoomExecRequest describes POST /rooms/{token}/exec parameters.
type RoomExecRequest struct {
	Command        string `json:"command"`
	Cwd            string `json:"cwd,omitempty"`
	ShellID        string `json:"shellId,omitempty"`
	TimeoutMs      *int   `json:"timeoutMs,omitempty"`
	QueueTimeoutMs *int   `json:"queueTimeoutMs,omitempty"`
	MaxOutputChars *int   `json:"maxOutputChars,omitempty"`
	Async          bool   `json:"async,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

// ExecSnapshot is the status/result payload of a managed room execution.
type ExecSnapshot struct {
	ExecID     string     `json:"execId"`
	RoomID     string     `json:"roomId"`
	Status     ExecStatus `json:"status"`
	ExitCode   int        `json:"exitCode"`
	Signal     string     `json:"signal,omitempty"`
	Stdout     string     `json:"stdout"`
	Stderr     string     `json:"stderr"`
	Truncated  bool       `json:"truncated"`
	Error      string     `json:"error,omitempty"`
	StartedAt  string     `json:"startedAt"`
	FinishedAt string     `json:"finishedAt,omitempty"`
}

type execRecord struct {
	mu         sync.Mutex
	snap       ExecSnapshot
	cancelExec context.CancelFunc
	userCancel bool
	done       chan struct{}
}

func (r *execRecord) snapshot() ExecSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snap
}

// Exec runs or starts a managed command inside a leased room with idempotency, tree-kill cancel, and explicit terminal status.
func (m *RoomManager) Exec(reqCtx context.Context, token string, req RoomExecRequest) (ExecSnapshot, error) {
	if strings.TrimSpace(req.Command) == "" {
		return ExecSnapshot{}, &RoomError{HTTPStatus: http.StatusBadRequest, Code: "invalid_command", Message: "缺少字符串参数 command"}
	}
	entry, err := m.lookupEntry(token)
	if err != nil {
		return ExecSnapshot{}, err
	}

	idemKey := strings.TrimSpace(req.IdempotencyKey)
	if idemKey != "" {
		entry.execMu.Lock()
		if existingID, ok := entry.execIdem[idemKey]; ok {
			if rec, ok2 := entry.execByID[existingID]; ok2 {
				entry.execMu.Unlock()
				if !req.Async {
					select {
					case <-rec.done:
					case <-reqCtx.Done():
						return ExecSnapshot{}, reqCtx.Err()
					}
				}
				return rec.snapshot(), nil
			}
		}
		entry.execMu.Unlock()
	}

	// For async executions, bind lifetime to the room rather than the short HTTP request context.
	baseCtx := reqCtx
	if req.Async {
		baseCtx = context.Background()
	}
	sb, roomMergedCtx, releasePin, err := m.AcquireSandbox(baseCtx, token)
	if err != nil {
		return ExecSnapshot{}, err
	}

	var qt *time.Duration
	if req.QueueTimeoutMs != nil {
		d := time.Duration(*req.QueueTimeoutMs) * time.Millisecond
		qt = &d
	}

	// For async background tasks, acquire background slots synchronously before returning 202 Accepted
	// so saturated background pools fail fast with 429 bg_busy / room_bg_busy without blocking foreground work.
	preReleaseBg := func() {}
	if req.Async {
		relBg, bgErr := sb.AcquireBgSlots(reqCtx, qt)
		if bgErr != nil {
			releasePin()
			var busyErr *BusyError
			if errors.As(bgErr, &busyErr) {
				return ExecSnapshot{}, &RoomError{HTTPStatus: http.StatusTooManyRequests, Code: busyErr.Code, Message: busyErr.Message}
			}
			return ExecSnapshot{}, bgErr
		}
		preReleaseBg = relBg
	}

	execCtx, cancelExec := context.WithCancel(roomMergedCtx)
	nowStr := m.cfg.Now().UTC().Format(time.RFC3339Nano)
	execID := "exec_" + strings.ReplaceAll(newShellID(), "-", "")
	rec := &execRecord{
		snap: ExecSnapshot{
			ExecID:    execID,
			RoomID:    sb.ID,
			Status:    ExecStatusRunning,
			StartedAt: nowStr,
		},
		cancelExec: cancelExec,
		done:       make(chan struct{}),
	}

	entry.execMu.Lock()
	if idemKey != "" {
		if existingID, ok := entry.execIdem[idemKey]; ok {
			if prev, ok2 := entry.execByID[existingID]; ok2 {
				entry.execMu.Unlock()
				preReleaseBg()
				cancelExec()
				releasePin()
				if !req.Async {
					<-prev.done
				}
				return prev.snapshot(), nil
			}
		}
		entry.execIdem[idemKey] = execID
	}
	entry.execByID[execID] = rec
	entry.execMu.Unlock()

	runFn := func() error {
		defer func() {
			preReleaseBg()
			cancelExec()
			releasePin()
			close(rec.done)
		}()

		res, runErr := sb.Commands.Run(execCtx, req.Command, CommandRunOptions{
			Cwd:            req.Cwd,
			ShellID:        req.ShellID,
			TimeoutMs:      req.TimeoutMs,
			QueueTimeout:   qt,
			MaxOutputChars: req.MaxOutputChars,
			Background:     req.Async,
			PreAcquired:    req.Async,
		})

		var busyErr *BusyError
		if errors.As(runErr, &busyErr) {
			rec.mu.Lock()
			rec.snap.Status = ExecStatusFailed
			rec.snap.Error = busyErr.Message
			rec.snap.FinishedAt = m.cfg.Now().UTC().Format(time.RFC3339Nano)
			rec.mu.Unlock()
			return &RoomError{HTTPStatus: http.StatusTooManyRequests, Code: busyErr.Code, Message: busyErr.Message}
		}

		entry.mu.Lock()
		roomState := entry.meta.Status
		entry.mu.Unlock()

		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.snap.FinishedAt = m.cfg.Now().UTC().Format(time.RFC3339Nano)
		rec.snap.Stdout = res.Stdout
		rec.snap.Stderr = res.Stderr
		rec.snap.ExitCode = res.ExitCode
		rec.snap.Signal = res.Signal
		rec.snap.Truncated = res.Truncated

		switch {
		case rec.userCancel:
			rec.snap.Status = ExecStatusCancelled
			if rec.snap.ExitCode == 0 {
				rec.snap.ExitCode = -1
			}
		case roomState == RoomStatusExpired || roomState == RoomStatusReleased:
			rec.snap.Status = ExecStatusExpired
			if rec.snap.ExitCode == 0 {
				rec.snap.ExitCode = -1
			}
		case res.Signal == "timeout":
			rec.snap.Status = ExecStatusTimeout
		case runErr != nil:
			if errors.Is(runErr, context.Canceled) && reqCtx.Err() != nil && !req.Async {
				rec.snap.Status = ExecStatusCancelled
			} else {
				rec.snap.Status = ExecStatusFailed
			}
			rec.snap.Error = runErr.Error()
			if rec.snap.ExitCode == 0 {
				rec.snap.ExitCode = 1
			}
		default:
			rec.snap.Status = ExecStatusCompleted
		}
		return nil
	}

	if req.Async {
		go func() { _ = runFn() }()
		return rec.snapshot(), nil
	}

	if syncErr := runFn(); syncErr != nil {
		return ExecSnapshot{}, syncErr
	}
	snap := rec.snapshot()
	if snap.Status == ExecStatusExpired {
		return snap, &RoomError{HTTPStatus: http.StatusGone, Code: "expired", Message: "执行期间房间租约到期销毁"}
	}
	return snap, nil
}

// GetExec queries a managed execution record inside a room.
func (m *RoomManager) GetExec(token, execID string) (ExecSnapshot, error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return ExecSnapshot{}, err
	}
	entry.execMu.Lock()
	rec, ok := entry.execByID[strings.TrimSpace(execID)]
	entry.execMu.Unlock()
	if !ok {
		return ExecSnapshot{}, &RoomError{HTTPStatus: http.StatusNotFound, Code: "exec_not_found", Message: "未找到执行记录 " + execID}
	}
	return rec.snapshot(), nil
}

// CancelExec cancels a running execution (killing its process group) and returns its terminal snapshot. Idempotent.
func (m *RoomManager) CancelExec(token, execID string) (ExecSnapshot, error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return ExecSnapshot{}, err
	}
	entry.execMu.Lock()
	rec, ok := entry.execByID[strings.TrimSpace(execID)]
	entry.execMu.Unlock()
	if !ok {
		return ExecSnapshot{}, &RoomError{HTTPStatus: http.StatusNotFound, Code: "exec_not_found", Message: "未找到执行记录 " + execID}
	}

	rec.mu.Lock()
	if rec.snap.Status == ExecStatusRunning {
		rec.userCancel = true
		if rec.cancelExec != nil {
			rec.cancelExec()
		}
	}
	rec.mu.Unlock()

	select {
	case <-rec.done:
	case <-time.After(2 * time.Second):
	}
	return rec.snapshot(), nil
}

// Internal helpers shared with rooms.go

func (m *RoomManager) lookupEntry(token string) (*roomEntry, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, &RoomError{HTTPStatus: http.StatusNotFound, Code: "not_found", Message: "未知的房间租约句柄"}
	}
	sum := hashLeaseToken(token)
	m.mu.RLock()
	entry, ok := m.byHash[sum]
	m.mu.RUnlock()
	if !ok {
		return nil, &RoomError{HTTPStatus: http.StatusNotFound, Code: "not_found", Message: "未知的房间租约句柄"}
	}
	return entry, nil
}

func (m *RoomManager) openEntrySandboxLocked(entry *roomEntry) error {
	denyReads := make([]string, 0, 1+len(m.cfg.DenyReadPaths))
	denyReads = append(denyReads, m.cfg.RoomsRoot)
	denyReads = append(denyReads, m.cfg.DenyReadPaths...)

	sb, err := Open(CreateOptions{
		RoomID:             entry.meta.RoomID,
		WorkspaceRoot:      entry.workspaceDir,
		VaultDir:           filepath.Join(entry.roomDir, "vault"),
		Mode:               entry.meta.Mode,
		Paths:              entry.meta.Paths,
		ReadOnlyMounts:     m.cfg.ReadOnlyMounts,
		DenyReadPaths:      denyReads,
		EgressAllowDomains: entry.meta.EgressAllowDomains,
		EgressTLSConfig:    m.cfg.EgressTLSConfig,
		EgressLookupIP:     m.cfg.EgressLookupIP,
		EgressDialTCP:      m.cfg.EgressDialTCP,
		Quota:              entry.meta.Quota,
		Cgroup:             m.cfg.Cgroup,
		MaxRoomFg:          m.cfg.MaxRoomFg,
		MaxRoomBg:          m.cfg.MaxRoomBg,
		HostGate:           m.cfg.HostGate,
		HostBgGate:         m.cfg.HostBgGate,
		BridgeBin:          m.cfg.BridgeBin,
		AllowFallback:      m.cfg.AllowFallback,
		Approve:            m.cfg.Approve,
	})
	if err != nil {
		return err
	}
	sb.Runtime = m.cfg.Runtime
	sb.Version = m.cfg.Version
	sb.MultiRoomEnabled = true

	roomCtx, cancel := context.WithCancel(context.Background())
	entry.sb = sb
	entry.roomCtx = roomCtx
	entry.cancelRoom = cancel
	return nil
}

func (m *RoomManager) transitionLockedToTerminal(entry *roomEntry, terminal RoomStatus, now time.Time) {
	if entry.cancelRoom != nil {
		entry.cancelRoom()
		entry.cancelRoom = nil
	}
	if entry.sb != nil {
		entry.sb.Kill()
		entry.sb = nil
	} else if m.cfg.Cgroup != nil {
		m.cfg.Cgroup.KillRoomScopes(entry.meta.RoomID)
	}
	_ = os.RemoveAll(entry.workspaceDir)
	_ = os.RemoveAll(filepath.Join(entry.roomDir, "vault"))
	entry.meta.Status = terminal
	entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
	_ = writeRoomMeta(filepath.Join(entry.roomDir, "meta.json"), entry.meta)
}

func (m *RoomManager) liveRoomCountLocked(now time.Time) int {
	n := 0
	for _, e := range m.byHash {
		e.mu.Lock()
		st := e.meta.Status
		exp := e.expiresAt
		e.mu.Unlock()
		if (st == RoomStatusActive || st == RoomStatusHibernated) && now.Before(exp) {
			n++
		}
	}
	return n
}

func (m *RoomManager) reapLoop() {
	defer close(m.doneCh)
	ticker := time.NewTicker(m.cfg.ReapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.ReapOnce()
		}
	}
}

// ReapOnce runs a single lease expiration and soft-idle hibernation pass (exposed for deterministic tests).
func (m *RoomManager) ReapOnce() {
	now := m.cfg.Now().UTC()
	m.mu.RLock()
	entries := make([]*roomEntry, 0, len(m.byHash))
	for _, e := range m.byHash {
		entries = append(entries, e)
	}
	m.mu.RUnlock()

	for _, entry := range entries {
		entry.mu.Lock()
		st := entry.meta.Status
		if st == RoomStatusExpired || st == RoomStatusReleased {
			entry.mu.Unlock()
			continue
		}
		// Hard TTL expiry preempts everything immediately.
		if !now.Before(entry.expiresAt) {
			m.transitionLockedToTerminal(entry, RoomStatusExpired, now)
			entry.mu.Unlock()
			continue
		}
		// Soft idle hibernation waits for in-flight foreground/async requests AND background jobs to finish.
		if st == RoomStatusActive && entry.inFlight == 0 && entry.idleTimeout > 0 && !now.Before(entry.lastActive.Add(entry.idleTimeout)) {
			hasBgJobs := entry.sb != nil && entry.sb.Commands != nil && entry.sb.Commands.ActiveJobCount() > 0
			if !hasBgJobs {
				if entry.cancelRoom != nil {
					entry.cancelRoom()
					entry.cancelRoom = nil
				}
				if entry.sb != nil {
					entry.sb.Kill()
					entry.sb = nil
				}
				entry.meta.Status = RoomStatusHibernated
				entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
				_ = writeRoomMeta(filepath.Join(entry.roomDir, "meta.json"), entry.meta)
			}
		}
		entry.mu.Unlock()
	}
}

func (e *roomEntry) toViewLocked(now time.Time, rawLeaseToken string) RoomView {
	rem := e.expiresAt.Sub(now).Milliseconds()
	if rem < 0 || e.meta.Status == RoomStatusExpired || e.meta.Status == RoomStatusReleased {
		rem = 0
	}
	ws := ""
	if e.meta.Status == RoomStatusActive || e.meta.Status == RoomStatusHibernated {
		ws = e.workspaceDir
	}
	return RoomView{
		LeaseToken:    rawLeaseToken,
		RoomID:        e.meta.RoomID,
		Owner:         e.meta.Owner,
		Status:        e.meta.Status,
		Mode:          e.meta.Mode,
		WorkspaceRoot: ws,
		Quota:         e.meta.Quota,
		IdleTimeoutMs: e.meta.IdleTimeoutMs,
		CreatedAt:     e.meta.CreatedAt,
		ExpiresAt:     e.meta.ExpiresAt,
		RemainingMs:   rem,
	}
}

func checkOwnerMatch(roomOwner, callerOwner string) error {
	callerOwner = strings.TrimSpace(callerOwner)
	if roomOwner == "" && callerOwner == "" {
		return nil
	}
	if roomOwner != callerOwner {
		return &RoomError{HTTPStatus: http.StatusForbidden, Code: "forbidden", Message: "无权操作其他归属方的房间租约"}
	}
	return nil
}

func newLeaseToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return "ksb_" + hex.EncodeToString(b[:])
}

func hashLeaseToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func writeRoomMeta(path string, meta RoomMeta) error {
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func mergeContexts(a, b context.Context) (context.Context, context.CancelFunc) {
	if b == nil {
		return context.WithCancel(a)
	}
	ctx, cancel := context.WithCancel(a)
	stop := context.AfterFunc(b, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}
