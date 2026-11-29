package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DefaultRoomMemoryMaxBytes caps per-room RSS+cache at 768 MiB on a 10.6 GiB host.
	DefaultRoomMemoryMaxBytes int64 = 768 * 1024 * 1024
	// DefaultRoomCPUQuotaPercent caps per-room CPU at 100% (1 core on a 2-core host).
	DefaultRoomCPUQuotaPercent int = 100
	// DefaultRoomTasksMax caps per-room tasks/threads to block fork bombs.
	DefaultRoomTasksMax int = 256
)

// QuotaSpec defines per-room Linux cgroup v2 resource ceilings.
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

// CgroupMode identifies how cgroup v2 scopes are launched on Linux.
type CgroupMode string

const (
	CgroupModeNone          CgroupMode = "none"
	CgroupModeSystemdUser   CgroupMode = "systemd-user"
	CgroupModeSystemdSystem CgroupMode = "systemd-system"
)

// CgroupRunner wraps room commands in transient systemd cgroup v2 scopes when available.
type CgroupRunner struct {
	mode       CgroupMode
	systemdRun string
	systemctl  string
	seq        atomic.Uint64
}

// ProbeCgroupRunner detects Linux cgroup v2 + systemd-run transient scope support.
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
		probeUnit := fmt.Sprintf("keel-probe-%d-%d", os.Getpid(), time.Now().UnixNano())
		args := BuildSystemdRunArgs(candidate, probeUnit, QuotaSpec{
			MemoryMaxBytes:  64 * 1024 * 1024,
			CPUQuotaPercent: 100,
			TasksMax:        32,
		}, []string{trueBin})
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		out, runErr := exec.CommandContext(ctx, systemdRun, args...).CombinedOutput()
		cancel()
		if runErr == nil {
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

// Available reports whether transient cgroup v2 scopes are active.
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

// Wrap prefixes argv with systemd-run transient scope limits when cgroup v2 is available.
func (r *CgroupRunner) Wrap(roomID string, quota QuotaSpec, argv []string) []string {
	if !r.Available() || len(argv) == 0 {
		return argv
	}
	n := r.seq.Add(1)
	safeID := sanitizeUnitToken(roomID)
	unit := fmt.Sprintf("keel-room-%s-%d", safeID, n)
	args := BuildSystemdRunArgs(r.mode, unit, quota, argv)
	out := make([]string, 0, 1+len(args))
	out = append(out, r.systemdRun)
	out = append(out, args...)
	return out
}

// KillRoomScopes stops any lingering transient scopes matching keel-room-<roomID>-*.scope.
func (r *CgroupRunner) KillRoomScopes(roomID string) {
	if r == nil || r.mode == CgroupModeNone || r.systemctl == "" || roomID == "" {
		return
	}
	pattern := fmt.Sprintf("keel-room-%s-*.scope", sanitizeUnitToken(roomID))
	args := make([]string, 0, 4)
	if r.mode == CgroupModeSystemdUser {
		args = append(args, "--user")
	}
	args = append(args, "stop", pattern)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, r.systemctl, args...).Run()
}

// BuildSystemdRunArgs constructs the argument slice passed to systemd-run (excluding argv[0] "systemd-run").
func BuildSystemdRunArgs(mode CgroupMode, unitName string, quota QuotaSpec, innerArgv []string) []string {
	args := make([]string, 0, 16+len(innerArgv))
	if mode == CgroupModeSystemdUser {
		args = append(args, "--user")
	}
	args = append(args,
		"--scope",
		"--quiet",
		"--collect",
		"--unit="+unitName,
	)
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

func sanitizeUnitToken(raw string) string {
	var b strings.Builder
	for _, ch := range raw {
		switch {
		case (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-':
			b.WriteRune(ch)
		default:
			b.WriteByte('_')
		}
	}
	s := b.String()
	if s == "" {
		return "default"
	}
	if len(s) > 48 {
		return s[:48]
	}
	return s
}
