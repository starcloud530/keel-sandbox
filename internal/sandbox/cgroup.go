package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// PoolSliceName is the top-level systemd slice bounding total memory across ALL tenant sandboxes.
	// Note: no dash '-' is used so child room slices named "keel_sandbox-<room>.slice" nest directly beneath it per systemd.slice(5).
	PoolSliceName = "keel_sandbox.slice"
	// DefaultTotalMemoryMaxBytes caps combined memory across all tenant sandboxes at 6 GiB on a 10.6 GiB host,
	// guaranteeing >= 4.6 GiB headroom for the host OS and co-located AgentOS.
	DefaultTotalMemoryMaxBytes int64 = 6144 * 1024 * 1024
	// DefaultRoomMemoryMaxBytes caps per-room total RSS+cache (foreground + background + shells combined) at 768 MiB.
	DefaultRoomMemoryMaxBytes int64 = 768 * 1024 * 1024
	// DefaultRoomCPUQuotaPercent caps per-room combined CPU at 100% (1 core on a 2-core host).
	DefaultRoomCPUQuotaPercent int = 100
	// DefaultRoomTasksMax caps per-room combined tasks/threads to block fork bombs.
	DefaultRoomTasksMax int = 256
)

// QuotaSpec defines per-room Linux cgroup v2 resource ceilings shared across all foreground & background processes in the room.
type QuotaSpec struct {
	MemoryMaxBytes  int64 `json:"memoryMaxBytes,omitempty"`
	CPUQuotaPercent int   `json:"cpuQuotaPercent,omitempty"`
	TasksMax        int   `json:"tasksMax,omitempty"`
}

// DefaultQuotaSpec returns baseline resource limits suitable for 15-20 tenants on a 2C/10.6G host.
func DefaultQuotaSpec() QuotaSpec {
	return QuotaSpec{
		MemoryMaxBytes:  DefaultRoomMemoryMaxBytes,
		CPUQuotaPercent: DefaultRoomCPUQuotaPercent,
		TasksMax:        DefaultRoomTasksMax,
	}
}

// Normalize fills zero fields from baseline defaults and validates bounds.
func (q QuotaSpec) Normalize(base QuotaSpec) QuotaSpec {
	out := q
	if out.MemoryMaxBytes <= 0 {
		out.MemoryMaxBytes = base.MemoryMaxBytes
	}
	if out.CPUQuotaPercent <= 0 {
		out.CPUQuotaPercent = base.CPUQuotaPercent
	}
	if out.TasksMax <= 0 {
		out.TasksMax = base.TasksMax
	}
	return out
}

// CgroupMode identifies how cgroup v2 scopes and slices are managed on Linux.
type CgroupMode string

const (
	CgroupModeNone          CgroupMode = "none"
	CgroupModeSystemdUser   CgroupMode = "systemd-user"
	CgroupModeSystemdSystem CgroupMode = "systemd-system"
)

// CgroupRunner places all foreground commands, background jobs, and persistent shells of a room
// inside a shared per-room systemd slice beneath PoolSliceName.
type CgroupRunner struct {
	mode             CgroupMode
	systemdRun       string
	systemctl        string
	seq              atomic.Uint64
	configuredSlices sync.Map // map[string]struct{}
}

// ProbeCgroupRunner detects Linux cgroup v2 + systemd-run transient scope/slice support.
// When require is true and cgroup v2 scopes cannot be created, it returns a Fail-Closed error.
func ProbeCgroupRunner(require bool) (*CgroupRunner, error) {
	if runtime.GOOS != "linux" {
		if require {
			return nil, fmt.Errorf("当前平台 %s 不支持 Linux cgroup v2（已启用 --require-cgroup）", runtime.GOOS)
		}
		return &CgroupRunner{mode: CgroupModeNone}, nil
	}

	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		if require {
			return nil, fmt.Errorf("未检测到统一层级 cgroup v2 (/sys/fs/cgroup/cgroup.controllers): %w", err)
		}
		return &CgroupRunner{mode: CgroupModeNone}, nil
	}

	systemdRun, err := exec.LookPath("systemd-run")
	if err != nil {
		if require {
			return nil, fmt.Errorf("未找到 systemd-run，无法挂载 cgroup v2 限额: %w", err)
		}
		return &CgroupRunner{mode: CgroupModeNone}, nil
	}
	systemctl, _ := exec.LookPath("systemctl")
	trueBin, err := exec.LookPath("true")
	if err != nil {
		trueBin = "/bin/true"
	}

	candidates := []CgroupMode{CgroupModeSystemdUser, CgroupModeSystemdSystem}
	if os.Geteuid() == 0 {
		candidates = []CgroupMode{CgroupModeSystemdSystem, CgroupModeSystemdUser}
	}

	var lastErr error
	for _, candidate := range candidates {
		r := &CgroupRunner{
			mode:       candidate,
			systemdRun: systemdRun,
			systemctl:  systemctl,
		}
		probeSlice := RoomSliceName(fmt.Sprintf("probe_%d", os.Getpid()))
		probeUnit := fmt.Sprintf("keel_probe_%d_%d", os.Getpid(), time.Now().UnixNano())
		args := BuildSystemdRunArgs(candidate, probeSlice, probeUnit, QuotaSpec{
			MemoryMaxBytes:  64 * 1024 * 1024,
			CPUQuotaPercent: 100,
			TasksMax:        32,
		}, []string{trueBin})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		// Env stays unset: the probe inherits the host process environment, including
		// XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS when the service unit sets them.
		out, runErr := exec.CommandContext(ctx, systemdRun, args...).CombinedOutput()
		cancel()
		if runErr == nil {
			r.KillRoomScopes(fmt.Sprintf("probe_%d", os.Getpid()))
			return r, nil
		}
		lastErr = fmt.Errorf("%s 探针失败 (%v): %s", candidate, runErr, strings.TrimSpace(string(out)))
	}

	if require {
		return nil, fmt.Errorf("检测 Linux cgroup v2 瞬态 scope 失败（Fail-Closed）: %w", lastErr)
	}
	return &CgroupRunner{mode: CgroupModeNone}, nil
}

// NewStaticCgroupRunner constructs a runner with an explicit mode (primarily for unit tests).
func NewStaticCgroupRunner(mode CgroupMode, systemdRunBin, systemctlBin string) *CgroupRunner {
	return &CgroupRunner{
		mode:       mode,
		systemdRun: systemdRunBin,
		systemctl:  systemctlBin,
	}
}

// Available reports whether transient cgroup v2 slices/scopes are active.
func (r *CgroupRunner) Available() bool {
	return r != nil && r.mode != CgroupModeNone && r.systemdRun != ""
}

// Mode returns the active cgroup runner mode.
func (r *CgroupRunner) Mode() CgroupMode {
	if r == nil {
		return CgroupModeNone
	}
	return r.mode
}

// ConfigurePoolSlice applies a host-wide total memory ceiling to PoolSliceName ("keel_sandbox.slice").
func (r *CgroupRunner) ConfigurePoolSlice(totalMemoryMaxBytes int64) {
	if !r.Available() || r.systemctl == "" || totalMemoryMaxBytes <= 0 {
		return
	}
	args := r.systemctlBaseArgs()
	args = append(args,
		"set-property", "--runtime", PoolSliceName,
		"MemoryMax="+strconv.FormatInt(totalMemoryMaxBytes, 10),
		"MemorySwapMax=0",
	)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, r.systemctl, args...).Run()
}

// EnsureRoomSlice configures shared cgroup v2 ceilings on the per-room parent slice once per room lifecycle
// so foreground commands, background jobs, and persistent shells share a single 768 MiB / 1-core / 256-task budget.
func (r *CgroupRunner) EnsureRoomSlice(roomID string, quota QuotaSpec) {
	if !r.Available() || r.systemctl == "" || roomID == "" {
		return
	}
	slice := RoomSliceName(roomID)
	if _, loaded := r.configuredSlices.LoadOrStore(slice, struct{}{}); loaded {
		return
	}
	args := r.systemctlBaseArgs()
	args = append(args, "set-property", "--runtime", slice)
	if quota.MemoryMaxBytes > 0 {
		args = append(args, "MemoryMax="+strconv.FormatInt(quota.MemoryMaxBytes, 10), "MemorySwapMax=0")
	}
	if quota.CPUQuotaPercent > 0 {
		args = append(args, fmt.Sprintf("CPUQuota=%d%%", quota.CPUQuotaPercent))
	}
	if quota.TasksMax > 0 {
		args = append(args, fmt.Sprintf("TasksMax=%d", quota.TasksMax))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, r.systemctl, args...).Run()
}

// Wrap places argv inside a transient scope under the room's shared parent slice.
func (r *CgroupRunner) Wrap(roomID string, quota QuotaSpec, argv []string) []string {
	if !r.Available() || len(argv) == 0 {
		return argv
	}
	r.EnsureRoomSlice(roomID, quota)
	n := r.seq.Add(1)
	noDashID := sanitizeNoDashToken(roomID)
	slice := RoomSliceName(roomID)
	unit := fmt.Sprintf("keel_exec_%s_%d", noDashID, n)
	args := BuildSystemdRunArgs(r.mode, slice, unit, quota, argv)
	out := make([]string, 0, 1+len(args))
	out = append(out, r.systemdRun)
	out = append(out, args...)
	return out
}

// KillRoomScopes stops the entire per-room parent slice (reaping all foreground, background, and shell scopes).
func (r *CgroupRunner) KillRoomScopes(roomID string) {
	if r == nil || r.mode == CgroupModeNone || r.systemctl == "" || roomID == "" {
		return
	}
	slice := RoomSliceName(roomID)
	r.configuredSlices.Delete(slice)
	scopeGlob := fmt.Sprintf("keel_exec_%s_*.scope", sanitizeNoDashToken(roomID))
	args := r.systemctlBaseArgs()
	args = append(args, "stop", slice, scopeGlob)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, r.systemctl, args...).Run()
}

// systemctlBaseArgs selects the user manager in systemd-user mode.
// Callers leave Cmd.Env unset so systemctl inherits the host user-bus variables.
func (r *CgroupRunner) systemctlBaseArgs() []string {
	if r.mode == CgroupModeSystemdUser {
		return []string{"--user"}
	}
	return nil
}

// hostUserBusEnvKeys are session-bus coordinates read from the keel-sandbox
// process. systemd-run --user needs them to open the user D-Bus. They are not
// sandbox configuration: ProtectHome=read-only and ProtectHome=true hide
// /run/user/<uid> from the service, so the unit must set both on the host
// process itself.
var hostUserBusEnvKeys = []string{
	"XDG_RUNTIME_DIR",
	"DBUS_SESSION_BUS_ADDRESS",
}

// scopeEnvBin rebuilds the payload environment. systemd-run --scope forks the
// command and the child inherits the launcher environment; --setenv only fills
// Environment= for a transient service the manager starts, and a service would
// drop the caller's stdio, working directory, and process group.
const scopeEnvBin = "/usr/bin/env"

// commandLaunch is the process image used to start one confined command.
type commandLaunch struct {
	Argv []string
	Env  []string
}

// commandLaunch attaches host user-bus variables to an outer systemd-run --user
// process and keeps them out of the sandboxed command. Foreground commands,
// background jobs, skill commands, and persistent shells all go through here
// after Wrap.
func (r *roomExec) commandLaunch(argv []string, room map[string]string, pathOverride string, export map[string]string) commandLaunch {
	child := r.ChildEnv(room, pathOverride, export)
	if r.cgroup == nil || r.cgroup.Mode() != CgroupModeSystemdUser {
		return commandLaunch{Argv: argv, Env: child}
	}
	sealed, outer, ok := isolateSystemdUserScope(argv, child)
	if !ok {
		return commandLaunch{Argv: argv, Env: child}
	}
	return commandLaunch{Argv: sealed, Env: outer}
}

// isolateSystemdUserScope returns the systemd-run argv and the environment for
// that launcher. The payload after the first "--" runs under `env -i` with
// childEnv only, so host bus values added to the launcher are not inherited.
// Host values replace any same-named room values on the launcher; the inner
// environment is left as the sanitized child environment.
func isolateSystemdUserScope(argv, childEnv []string) (outArgv, outerEnv []string, ok bool) {
	if !systemdUserArgv(argv) {
		return nil, nil, false
	}
	sep := systemdRunSeparator(argv)
	if sep < 0 || sep+1 >= len(argv) {
		return nil, nil, false
	}
	payload := argv[sep+1:]
	out := make([]string, 0, sep+1+2+len(childEnv)+len(payload))
	out = append(out, argv[:sep+1]...)
	out = append(out, scopeEnvBin, "-i")
	out = append(out, childEnv...)
	out = append(out, payload...)
	return out, overlayHostUserBus(childEnv), true
}

func systemdUserArgv(argv []string) bool {
	if len(argv) == 0 || filepath.Base(argv[0]) != "systemd-run" {
		return false
	}
	for _, arg := range argv[1:] {
		if arg == "--" {
			return false
		}
		if arg == "--user" {
			return true
		}
	}
	return false
}

func systemdRunSeparator(argv []string) int {
	for i, arg := range argv {
		if arg == "--" {
			return i
		}
	}
	return -1
}

func overlayHostUserBus(childEnv []string) []string {
	out := append([]string{}, childEnv...)
	for _, key := range hostUserBusEnvKeys {
		value, ok := os.LookupEnv(key)
		if !ok || value == "" {
			continue
		}
		out = setEnv(out, key, value)
	}
	return out
}

// RoomSliceName builds a valid child slice name ("keel_sandbox-r_<id>.slice") directly under PoolSliceName.
func RoomSliceName(roomID string) string {
	return "keel_sandbox-r_" + sanitizeNoDashToken(roomID) + ".slice"
}

// BuildSystemdRunArgs constructs the argument slice passed to systemd-run (excluding argv[0] "systemd-run").
func BuildSystemdRunArgs(mode CgroupMode, sliceName, unitName string, quota QuotaSpec, innerArgv []string) []string {
	args := make([]string, 0, 18+len(innerArgv))
	if mode == CgroupModeSystemdUser {
		args = append(args, "--user")
	}
	args = append(args,
		"--scope",
		"--quiet",
		"--collect",
	)
	if sliceName != "" {
		args = append(args, "--slice="+sliceName)
	}
	args = append(args, "--unit="+unitName)
	if quota.MemoryMaxBytes > 0 {
		args = append(args, "-p", "MemoryMax="+strconv.FormatInt(quota.MemoryMaxBytes, 10))
		args = append(args, "-p", "MemorySwapMax=0")
	}
	if quota.CPUQuotaPercent > 0 {
		args = append(args, "-p", fmt.Sprintf("CPUQuota=%d%%", quota.CPUQuotaPercent))
	}
	if quota.TasksMax > 0 {
		args = append(args, "-p", fmt.Sprintf("TasksMax=%d", quota.TasksMax))
	}
	args = append(args, "--")
	args = append(args, innerArgv...)
	return args
}

func sanitizeNoDashToken(raw string) string {
	var b strings.Builder
	for _, ch := range raw {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			b.WriteRune(ch)
		} else {
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "default"
	}
	if len(s) > 40 {
		return s[:40]
	}
	return s
}
