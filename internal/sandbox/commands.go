package sandbox

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Job is a background command.
type Job struct {
	JobID  string
	cmd    *exec.Cmd
	output *OutputBuffer
	mu     sync.Mutex
	done   chan struct{}
	exit   CommandResult
	err    error
}

func (j *Job) ReadOutput() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.output.Take()
}

func (j *Job) Kill() {
	if j.cmd != nil && j.cmd.Process != nil {
		_ = killProcessGroup(j.cmd)
	}
	<-j.waitDone()
}

func (j *Job) waitDone() <-chan struct{} {
	return j.done
}

// Commands runs one-shot and background jobs.
type Commands struct {
	exec        *roomExec
	assertAlive func() error
	shells      *Shells
	approve     Approver
	env         *EnvStore

	mu     sync.Mutex
	jobs   map[string]*Job
	nextID int
}

func newCommands(execCfg *roomExec, assertAlive func() error, shells *Shells, approve Approver, env *EnvStore) *Commands {
	return &Commands{
		exec:        execCfg,
		assertAlive: assertAlive,
		shells:      shells,
		approve:     approve,
		env:         env,
		jobs:        make(map[string]*Job),
		nextID:      1,
	}
}

// roomEnv is the raw room map applied to new processes (one-shot and jobs).
func (c *Commands) roomEnv() (map[string]string, error) {
	if c.env == nil {
		return nil, nil
	}
	return c.env.Snapshot()
}

// Run waits for command completion. Non-zero exit is still a result.
func (c *Commands) Run(ctx context.Context, command string, opts CommandRunOptions) (CommandResult, error) {
	if err := c.assertAlive(); err != nil {
		return CommandResult{}, err
	}
	if opts.ShellID != "" {
		if c.shells == nil {
			return CommandResult{}, fmt.Errorf("这间房间没有会话级 shell")
		}
		// Already-running shells keep the env they were created with.
		// Later room-env updates apply only to new shells and one-shots.
		return c.shells.RunIn(ctx, opts.ShellID, command, opts)
	}
	if err := AssertApproved(ctx, c.approve, ApprovalRequest{Type: ApprovalRun, Command: command}); err != nil {
		return CommandResult{}, err
	}
	cwdTarget := "."
	if opts.Cwd != "" {
		cwdTarget = opts.Cwd
	}
	cwd, err := ResolveSandboxPath(c.exec.spec.Paths, c.exec.spec.WorkspaceRoot, cwdTarget)
	if err != nil {
		return CommandResult{}, err
	}

	argv, err := c.exec.Wrap(ShellArgv(command))
	if err != nil {
		return CommandResult{}, err
	}
	runCtx := ctx
	var cancel context.CancelFunc
	if opts.TimeoutMs != nil && *opts.TimeoutMs > 0 {
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(*opts.TimeoutMs)*time.Millisecond)
		defer cancel()
	}

	if !opts.PreAcquired {
		acquireFn := c.exec.AcquireSlots
		if opts.Background {
			acquireFn = c.exec.AcquireBgSlots
		}
		releaseSlots, err := acquireFn(runCtx, opts.QueueTimeout)
		if err != nil {
			if runCtx.Err() == context.DeadlineExceeded && opts.TimeoutMs != nil && *opts.TimeoutMs > 0 {
				return CommandResult{
					Stderr:   fmt.Sprintf("等待执行槽位超时 %dms", *opts.TimeoutMs),
					ExitCode: 1,
					Signal:   "timeout",
				}, nil
			}
			return CommandResult{}, err
		}
		defer releaseSlots()
	}

	room, err := c.roomEnv()
	if err != nil {
		return CommandResult{}, err
	}
	launch := c.exec.commandLaunch(argv, room, "", nil)
	cmd := exec.CommandContext(runCtx, launch.Argv[0], launch.Argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = launch.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return killProcessGroup(cmd)
	}
	cmd.WaitDelay = 200 * time.Millisecond

	limit := OutputLimit(opts.MaxOutputChars)
	stdoutBuf := NewOutputBuffer(limit)
	stderrBuf := NewOutputBuffer(limit)
	cmd.Stdout = &writerPush{buf: stdoutBuf}
	cmd.Stderr = &writerPush{buf: stderrBuf}

	if err := cmd.Start(); err != nil {
		return CommandResult{}, fmt.Errorf("命令启动失败: %v", err)
	}
	waitErr := cmd.Wait()
	res := CommandResult{
		Stdout:    stdoutBuf.Text(),
		Stderr:    stderrBuf.Text(),
		Truncated: stdoutBuf.Truncated() || stderrBuf.Truncated(),
		ExitCode:  0,
	}
	if runCtx.Err() == context.DeadlineExceeded {
		_ = killProcessGroup(cmd)
		res.ExitCode = 1
		res.Signal = "timeout"
		if res.Stderr != "" {
			res.Stderr += "\n"
		}
		res.Stderr += fmt.Sprintf("命令超时 %dms", *opts.TimeoutMs)
		return res, nil
	}
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
			if status, ok := ee.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				res.Signal = status.Signal().String()
			}
		} else if runCtx.Err() != nil {
			_ = killProcessGroup(cmd)
			return CommandResult{}, runCtx.Err()
		} else {
			return CommandResult{}, waitErr
		}
	}
	return res, nil
}

// Start registers a background job.
func (c *Commands) Start(ctx context.Context, command string, opts CommandStartOptions) (*Job, error) {
	if err := c.assertAlive(); err != nil {
		return nil, err
	}
	if err := AssertApproved(ctx, c.approve, ApprovalRequest{Type: ApprovalStart, Command: command}); err != nil {
		return nil, err
	}
	releaseBg, err := c.exec.AcquireBgSlots(ctx, nil)
	if err != nil {
		return nil, err
	}
	cwdTarget := "."
	if opts.Cwd != "" {
		cwdTarget = opts.Cwd
	}
	cwd, err := ResolveSandboxPath(c.exec.spec.Paths, c.exec.spec.WorkspaceRoot, cwdTarget)
	if err != nil {
		releaseBg()
		return nil, err
	}
	argv, err := c.exec.Wrap(ShellArgv(command))
	if err != nil {
		releaseBg()
		return nil, err
	}
	room, err := c.roomEnv()
	if err != nil {
		releaseBg()
		return nil, err
	}
	launch := c.exec.commandLaunch(argv, room, "", nil)
	cmd := exec.Command(launch.Argv[0], launch.Argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = launch.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	limit := OutputLimit(opts.MaxOutputChars)
	out := NewOutputBuffer(limit)
	cmd.Stdout = &writerPush{buf: out}
	cmd.Stderr = &writerPush{buf: out}

	c.mu.Lock()
	id := strconv.Itoa(c.nextID)
	c.nextID++
	c.mu.Unlock()

	job := &Job{JobID: id, cmd: cmd, output: out, done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		releaseBg()
		close(job.done)
		return nil, fmt.Errorf("命令启动失败: %v", err)
	}
	c.mu.Lock()
	c.jobs[id] = job
	c.mu.Unlock()

	go func() {
		defer releaseBg()
		waitErr := cmd.Wait()
		job.mu.Lock()
		job.exit.ExitCode = 0
		if waitErr != nil {
			if ee, ok := waitErr.(*exec.ExitError); ok {
				job.exit.ExitCode = ee.ExitCode()
			} else {
				job.err = waitErr
			}
		}
		job.mu.Unlock()
		c.mu.Lock()
		delete(c.jobs, id)
		c.mu.Unlock()
		close(job.done)
	}()
	return job, nil
}

// GetJob returns a live job.
func (c *Commands) GetJob(id string) (*Job, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	j, ok := c.jobs[id]
	return j, ok
}

// ActiveJobCount returns the number of currently running background jobs.
func (c *Commands) ActiveJobCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.jobs)
}

// KillAll stops background jobs.
func (c *Commands) KillAll() {
	c.mu.Lock()
	pending := make([]*Job, 0, len(c.jobs))
	for _, j := range c.jobs {
		pending = append(pending, j)
	}
	c.jobs = make(map[string]*Job)
	c.mu.Unlock()
	for _, j := range pending {
		j.Kill()
	}
}

type writerPush struct{ buf *OutputBuffer }

func (w *writerPush) Write(p []byte) (int, error) {
	w.buf.Push(string(p))
	return len(p), nil
}

var _ io.Writer = (*writerPush)(nil)

func killProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil && pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		time.Sleep(50 * time.Millisecond)
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return nil
	}
	return cmd.Process.Kill()
}
