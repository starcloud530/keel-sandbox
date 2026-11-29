package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Backend is the kernel isolation backend.
type Backend string

const (
	BackendBwrap    Backend = "bwrap"
	BackendSeatbelt Backend = "seatbelt"
	BackendNone     Backend = "none"
	BackendDocker   Backend = "docker" // container isolation; no inner wrap
)

const (
	innerEgressSock = "/tmp/.keel-egress.sock"
	innerBridgeBin  = "/tmp/.keel-sandbox-bridge"
)

// ConfineSpec describes the per-room isolation boundary applied to child commands.
type ConfineSpec struct {
	Mode           Mode
	Paths          Paths
	WorkspaceRoot  string
	ReadOnlyMounts []string
	DenyReadPaths  []string
	ProxyUnixSock  string // Linux bwrap: host Unix socket path bound into the sandbox
	ProxyTCPPort   int    // macOS Seatbelt: host 127.0.0.1 controlled proxy port
	BridgeBin      string // Linux bwrap: executable supporting NetnsBridgeSubcommand
}

// Confiner wraps commands inside an OS-level isolation boundary.
type Confiner interface {
	Backend() Backend
	Probe(spec ConfineSpec) error
	Wrap(spec ConfineSpec, argv []string) ([]string, error)
}

var (
	detectOnce sync.Once
	cached     Backend
	hostHome   = detectHostHome()
)

func detectHostHome() string {
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	return CanonicalPath(h)
}

// DetectBackend probes bubblewrap / seatbelt availability on the current host.
func DetectBackend() Backend {
	detectOnce.Do(func() {
		switch runtime.GOOS {
		case "linux":
			if probeBwrapBase() {
				cached = BackendBwrap
			} else {
				cached = BackendNone
			}
		case "darwin":
			if probeSeatbeltBase() {
				cached = BackendSeatbelt
			} else {
				cached = BackendNone
			}
		default:
			cached = BackendNone
		}
	})
	return cached
}

// ResetBackendCache is for tests.
func ResetBackendCache() {
	detectOnce = sync.Once{}
	cached = ""
}

func probeBwrapBase() bool {
	spec := ConfineSpec{Mode: ModeReadOnly, Paths: PathsWorkspace, WorkspaceRoot: os.TempDir()}
	args := append(bwrapArgs(spec), "--", "/usr/bin/env", "true")
	cmd := exec.Command("bwrap", args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run() == nil
}

func probeSeatbeltBase() bool {
	spec := ConfineSpec{Mode: ModeReadOnly, Paths: PathsWorkspace, WorkspaceRoot: CanonicalPath(os.TempDir())}
	args := append(seatbeltArgs(spec), "--", "/usr/bin/true")
	cmd := exec.Command("sandbox-exec", args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run() == nil
}

// NewConfiner selects and validates the OS isolation backend according to Fail-Closed rules.
func NewConfiner(spec ConfineSpec, allowFallback bool) (Confiner, error) {
	if spec.Mode == ModeDangerFullAccess {
		return noopConfiner{backend: BackendNone}, nil
	}
	b := DetectBackend()
	switch b {
	case BackendBwrap:
		c := bwrapConfiner{}
		if err := c.Probe(spec); err == nil {
			return c, nil
		} else if !allowFallback {
			return nil, fmt.Errorf("沙箱隔离自检失败 (bwrap): %w", err)
		}
		return noopConfiner{backend: BackendNone}, nil
	case BackendSeatbelt:
		c := seatbeltConfiner{}
		if err := c.Probe(spec); err == nil {
			return c, nil
		} else if !allowFallback {
			return nil, fmt.Errorf("沙箱隔离自检失败 (seatbelt): %w", err)
		}
		return noopConfiner{backend: BackendNone}, nil
	default:
		if allowFallback {
			return noopConfiner{backend: BackendNone}, nil
		}
		return nil, RequireConfine(spec.Mode, false)
	}
}

type noopConfiner struct {
	backend Backend
}

func (c noopConfiner) Backend() Backend          { return c.backend }
func (c noopConfiner) Probe(_ ConfineSpec) error { return nil }
func (c noopConfiner) Wrap(_ ConfineSpec, argv []string) ([]string, error) {
	return append([]string(nil), argv...), nil
}

type bwrapConfiner struct{}

func (bwrapConfiner) Backend() Backend { return BackendBwrap }

func (c bwrapConfiner) Probe(spec ConfineSpec) error {
	wrapped, err := c.Wrap(spec, []string{"/usr/bin/env", "true"})
	if err != nil {
		return err
	}
	cmd := exec.Command(wrapped[0], wrapped[1:]...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (bwrapConfiner) Wrap(spec ConfineSpec, argv []string) ([]string, error) {
	if spec.Mode == ModeDangerFullAccess {
		return append([]string(nil), argv...), nil
	}
	out := []string{"bwrap"}
	out = append(out, bwrapArgs(spec)...)
	out = append(out, "--")
	if spec.ProxyUnixSock != "" && spec.BridgeBin != "" {
		out = append(out, innerBridgeBin, NetnsBridgeSubcommand, "--unix", innerEgressSock, "--")
	}
	out = append(out, argv...)
	return out, nil
}

type seatbeltConfiner struct{}

func (seatbeltConfiner) Backend() Backend { return BackendSeatbelt }

func (c seatbeltConfiner) Probe(spec ConfineSpec) error {
	wrapped, err := c.Wrap(spec, []string{"/usr/bin/true"})
	if err != nil {
		return err
	}
	cmd := exec.Command(wrapped[0], wrapped[1:]...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (seatbeltConfiner) Wrap(spec ConfineSpec, argv []string) ([]string, error) {
	if spec.Mode == ModeDangerFullAccess {
		return append([]string(nil), argv...), nil
	}
	out := []string{"sandbox-exec"}
	out = append(out, seatbeltArgs(spec)...)
	out = append(out, "--")
	out = append(out, argv...)
	return out, nil
}

// RequireConfine returns error when isolation is required but unavailable and fallback is denied.
func RequireConfine(mode Mode, allowFallback bool) error {
	if mode == ModeDangerFullAccess {
		return nil
	}
	if DetectBackend() != BackendNone {
		return nil
	}
	if allowFallback {
		return nil
	}
	hint := "需要可用的内核隔离"
	switch runtime.GOOS {
	case "darwin":
		hint = "需要可用的 sandbox-exec"
	case "linux":
		hint = "需要可用的 bwrap（bubblewrap）；容器内运行请使用 --runtime docker 或显式指定 --allow-fallback"
	}
	return fmt.Errorf("沙箱模式 %s 在这台机器上没有内核隔离，已拒绝裸跑。%s", mode, hint)
}

// WrapArgv preserves compatibility for callers without an explicit Confiner instance.
func WrapArgv(mode Mode, workspaceRoot string, argv []string, paths Paths, allowFallback bool) ([]string, error) {
	spec := ConfineSpec{
		Mode:          mode,
		Paths:         paths,
		WorkspaceRoot: CanonicalPath(workspaceRoot),
	}
	c, err := NewConfiner(spec, allowFallback)
	if err != nil {
		return nil, err
	}
	return c.Wrap(spec, argv)
}

// ShellArgv builds bash -lc / cmd for one-shot commands.
func ShellArgv(command string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/d", "/s", "/c", command}
	}
	return []string{"/bin/bash", "-lc", command}
}

var defaultLinuxSystemMounts = []string{
	"/usr",
	"/bin",
	"/sbin",
	"/lib",
	"/lib32",
	"/lib64",
	"/libx32",
	"/etc/resolv.conf",
	"/etc/hosts",
	"/etc/nsswitch.conf",
	"/etc/localtime",
	"/etc/passwd",
	"/etc/group",
	"/etc/ssl",
	"/etc/pki",
	"/etc/ca-certificates",
	"/etc/alternatives",
	"/etc/ld.so.cache",
	"/etc/ld.so.conf",
	"/etc/ld.so.conf.d",
	"/etc/profile",
	"/etc/profile.d",
}

func bwrapArgs(spec ConfineSpec) []string {
	var args []string
	for _, p := range defaultLinuxSystemMounts {
		appendLinuxRoMount(&args, p)
	}
	for _, extra := range spec.ReadOnlyMounts {
		if extra == "" || extra == "/" || extra == spec.WorkspaceRoot {
			continue
		}
		appendLinuxRoMount(&args, extra)
	}
	args = append(args,
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
		"--unshare-net",
		"--die-with-parent",
	)
	if spec.WorkspaceRoot != "" {
		if spec.Mode == ModeWorkspaceWrite {
			args = append(args, "--bind", spec.WorkspaceRoot, spec.WorkspaceRoot)
		} else {
			args = append(args, "--ro-bind", spec.WorkspaceRoot, spec.WorkspaceRoot)
		}
	}
	if spec.ProxyUnixSock != "" && spec.BridgeBin != "" {
		args = append(args,
			"--bind", spec.ProxyUnixSock, innerEgressSock,
			"--ro-bind", spec.BridgeBin, innerBridgeBin,
		)
	}
	return args
}

func appendLinuxRoMount(args *[]string, p string) {
	fi, err := os.Lstat(p)
	if err != nil {
		return
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(p)
		if err == nil && target != "" && !filepath.IsAbs(target) {
			*args = append(*args, "--symlink", target, p)
			return
		}
		if _, statErr := os.Stat(p); statErr != nil {
			return
		}
	}
	*args = append(*args, "--ro-bind", p, p)
}

var darwinSensitiveHomeRel = []string{
	".ssh",
	".aws",
	".gnupg",
	".kube",
	".docker",
	".config/gh",
	".config/gcloud",
	".npmrc",
	".pypirc",
	".netrc",
	"Library/Keychains",
}

var darwinSensitiveAbs = []string{
	"/var/run/docker.sock",
	"/private/var/run/docker.sock",
}

func seatbeltArgs(spec ConfineSpec) []string {
	lines := []string{
		"(version 1)",
		"(allow default)",
	}
	if spec.Paths != PathsAll {
		for _, deny := range seatbeltDenyReadPaths(spec) {
			lines = append(lines, fmt.Sprintf("(deny file-read* (subpath %s))", sbpl(deny)))
		}
		for _, rawDeny := range spec.DenyReadPaths {
			deny := CanonicalPath(rawDeny)
			if deny == "" || deny == "/" || deny == spec.WorkspaceRoot {
				continue
			}
			lines = append(lines, fmt.Sprintf("(deny file-read* (subpath %s))", sbpl(deny)))
			if spec.WorkspaceRoot != "" && isInside(spec.WorkspaceRoot, deny) {
				for _, anc := range ancestorLiterals(deny, spec.WorkspaceRoot) {
					lines = append(lines, fmt.Sprintf("(allow file-read-metadata (literal %s))", sbpl(anc)))
				}
			}
		}
		if spec.WorkspaceRoot != "" {
			lines = append(lines, fmt.Sprintf("(allow file-read* (subpath %s))", sbpl(spec.WorkspaceRoot)))
		}
	}
	lines = append(lines,
		"(deny file-write*)",
		`(allow file-write* (literal "/dev/null") (literal "/dev/dtracehelper") (literal "/dev/tty"))`,
	)
	if spec.Mode == ModeWorkspaceWrite && spec.Paths == PathsAll {
		lines = append(lines, "(allow file-write*)")
	} else if spec.Mode == ModeWorkspaceWrite && spec.WorkspaceRoot != "" {
		lines = append(lines, fmt.Sprintf("(allow file-write* (subpath %s))", sbpl(spec.WorkspaceRoot)))
	}
	if spec.ProxyTCPPort > 0 {
		lines = append(lines,
			"(deny network*)",
			fmt.Sprintf(`(allow network-outbound (remote ip "localhost:%d"))`, spec.ProxyTCPPort),
		)
	}
	return []string{"-p", strings.Join(lines, " ")}
}

func seatbeltDenyReadPaths(spec ConfineSpec) []string {
	var candidates []string
	if hostHome != "" {
		for _, rel := range darwinSensitiveHomeRel {
			candidates = append(candidates, CanonicalPath(filepath.Join(hostHome, filepath.FromSlash(rel))))
		}
	}
	candidates = append(candidates, darwinSensitiveAbs...)

	seen := map[string]bool{}
	var out []string
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		if spec.WorkspaceRoot != "" && (isInside(spec.WorkspaceRoot, p) || isInside(p, spec.WorkspaceRoot)) {
			continue
		}
		exempt := false
		for _, m := range spec.ReadOnlyMounts {
			if m != "" && isInside(p, m) {
				exempt = true
				break
			}
		}
		if exempt {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func sbpl(path string) string {
	escaped := ""
	for _, r := range path {
		switch r {
		case '\\':
			escaped += `\\`
		case '"':
			escaped += `\"`
		default:
			escaped += string(r)
		}
	}
	return `"` + escaped + `"`
}

func ancestorLiterals(outerDir, innerDir string) []string {
	var out []string
	cur := filepath.Dir(innerDir)
	for cur != "" && cur != "/" && cur != "." {
		out = append(out, cur)
		if cur == outerDir {
			break
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	return out
}

// ConfineLabel reports the active isolation backend for GET /info.
func ConfineLabel(allowFallback bool, runtimeMode string) string {
	return ConfineLabelFor(DetectBackend(), allowFallback, runtimeMode)
}

// ConfineLabelFor builds the /info confineBackend label from an active backend.
func ConfineLabelFor(b Backend, allowFallback bool, runtimeMode string) string {
	if runtimeMode == "docker" {
		if b == BackendNone {
			return "docker-container"
		}
		return string(b) + "+docker"
	}
	if b == BackendNone && allowFallback {
		return "none-fallback"
	}
	return string(b)
}
