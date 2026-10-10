package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Runner executes commands and manages lightweight shell sessions in a workspace.
type Runner struct {
	workspaceRoot string

	mu     sync.RWMutex
	shells map[string]*Shell
}

// Shell is a tracked bash session (skeleton: spawn + list; no full PTY).
type Shell struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	Cwd       string    `json:"cwd"`
	Status    string    `json:"status"` // running | exited
}

// CommandResult is the outcome of a one-shot command.
type CommandResult struct {
	ExitCode int    `json:"exitCode"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Duration string `json:"duration"`
}

func NewRunner(workspaceRoot string) *Runner {
	return &Runner{
		workspaceRoot: workspaceRoot,
		shells:        make(map[string]*Shell),
	}
}

func (r *Runner) WorkspaceRoot() string { return r.workspaceRoot }

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Exec runs a shell command in the workspace (one-shot).
func (r *Runner) Exec(ctx context.Context, command string, timeout time.Duration) (*CommandResult, error) {
	if command == "" {
		return nil, fmt.Errorf("command is required")
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(ctx, "bash", "-lc", command)
	cmd.Dir = r.workspaceRoot
	cmd.Env = os.Environ()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := &CommandResult{
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: time.Since(start).String(),
	}
	if ctx.Err() == context.DeadlineExceeded {
		res.ExitCode = -1
		res.Stderr += "\n(command timed out)"
		return res, nil
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
			return res, nil
		}
		return nil, err
	}
	res.ExitCode = 0
	return res, nil
}

// CreateShell registers a new shell session id (skeleton; no PTY yet).
func (r *Runner) CreateShell(cwd string) *Shell {
	if cwd == "" {
		cwd = r.workspaceRoot
	}
	s := &Shell{
		ID:        newID(),
		CreatedAt: time.Now().UTC(),
		Cwd:       cwd,
		Status:    "running",
	}
	r.mu.Lock()
	r.shells[s.ID] = s
	r.mu.Unlock()
	return s
}

// ListShells returns all tracked shells.
func (r *Runner) ListShells() []*Shell {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Shell, 0, len(r.shells))
	for _, s := range r.shells {
		out = append(out, s)
	}
	return out
}

// GetShell returns a shell by id.
func (r *Runner) GetShell(id string) (*Shell, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.shells[id]
	return s, ok
}
