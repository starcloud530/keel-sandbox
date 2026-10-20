package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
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

var (
	detectOnce sync.Once
	cached     Backend
)

// DetectBackend probes bubblewrap / seatbelt availability.
func DetectBackend() Backend {
	detectOnce.Do(func() {
		switch runtime.GOOS {
		case "linux":
			if probeBwrap() {
				cached = BackendBwrap
			} else {
				cached = BackendNone
			}
		case "darwin":
			if probeSeatbelt() {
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

func probeBwrap() bool {
	args := append(bwrapArgs(ModeReadOnly, "/", PathsWorkspace), "--", "true")
	cmd := exec.Command("bwrap", args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run() == nil
}

func probeSeatbelt() bool {
	args := append(seatbeltArgs(ModeReadOnly, "/", PathsWorkspace), "--", "true")
	cmd := exec.Command("sandbox-exec", args...)
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run() == nil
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
		hint = "需要可用的 bwrap（bubblewrap）；Docker 部署可用 --allow-fallback 或 danger-full-access"
	}
	return fmt.Errorf("沙箱模式 %s 在这台机器上没有内核隔离，已拒绝裸跑。%s", mode, hint)
}

// WrapArgv prefixes argv with bwrap/seatbelt when mode requires it.
// When backend is none and allowFallback, returns argv unchanged.
func WrapArgv(mode Mode, workspaceRoot string, argv []string, paths Paths, allowFallback bool) ([]string, error) {
	if mode == ModeDangerFullAccess {
		return append([]string(nil), argv...), nil
	}
	backend := DetectBackend()
	if backend == BackendNone {
		if allowFallback {
			return append([]string(nil), argv...), nil
		}
		return nil, RequireConfine(mode, false)
	}
	if backend == BackendSeatbelt {
		out := []string{"sandbox-exec"}
		out = append(out, seatbeltArgs(mode, workspaceRoot, paths)...)
		out = append(out, "--")
		out = append(out, argv...)
		return out, nil
	}
	out := []string{"bwrap"}
	out = append(out, bwrapArgs(mode, workspaceRoot, paths)...)
	out = append(out, "--")
	out = append(out, argv...)
	return out, nil
}

// ShellArgv builds bash -lc / cmd for one-shot commands.
func ShellArgv(command string) []string {
	if runtime.GOOS == "windows" {
		return []string{"cmd.exe", "/d", "/s", "/c", command}
	}
	return []string{"/bin/bash", "-lc", command}
}

func seatbeltArgs(mode Mode, workspaceRoot string, paths Paths) []string {
	lines := []string{
		"(version 1)",
		"(allow default)",
		"(deny file-write*)",
		`(allow file-write* (literal "/dev/null"))`,
	}
	if mode == ModeWorkspaceWrite && paths == PathsAll {
		lines = append(lines, "(allow file-write*)")
	}
	if mode == ModeWorkspaceWrite && paths == PathsWorkspace {
		lines = append(lines, fmt.Sprintf(`(allow file-write* (subpath %s))`, sbpl(workspaceRoot)))
	}
	joined := ""
	for i, l := range lines {
		if i > 0 {
			joined += " "
		}
		joined += l
	}
	return []string{"-p", joined}
}

func bwrapArgs(mode Mode, workspaceRoot string, paths Paths) []string {
	if mode == ModeWorkspaceWrite && paths == PathsAll {
		return []string{"--bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--die-with-parent"}
	}
	args := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--die-with-parent"}
	if mode == ModeWorkspaceWrite {
		args = append(args, "--bind", workspaceRoot, workspaceRoot)
	}
	return args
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

// ConfineLabel for /info.
func ConfineLabel(allowFallback bool, runtimeMode string) string {
	if runtimeMode == "docker" {
		b := DetectBackend()
		if b == BackendNone {
			return "docker-container"
		}
		return string(b) + "+docker"
	}
	b := DetectBackend()
	if b == BackendNone && allowFallback {
		return "none-fallback"
	}
	return string(b)
}

// MergeEnv layers process environ, then room env, then an optional PATH override,
// then shell export. Later layers win on the same key.
func MergeEnv(room map[string]string, pathOverride string, export map[string]string) []string {
	env := os.Environ()
	for k, v := range room {
		env = setEnv(env, k, v)
	}
	if pathOverride != "" {
		env = setEnv(env, "PATH", pathOverride)
	}
	for k, v := range export {
		env = setEnv(env, k, v)
	}
	return env
}

// EnvWithPath builds env from os.Environ with optional PATH override and exports.
func EnvWithPath(pathOverride string, export map[string]string) []string {
	return MergeEnv(nil, pathOverride, export)
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if len(e) >= len(prefix) && e[:len(prefix)] == prefix {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}
