package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NormalizeReadOnlyMounts validates and canonicalizes operator-declared shared read-only directories.
func NormalizeReadOnlyMounts(raw []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !filepath.IsAbs(item) {
			return nil, fmt.Errorf("只读挂载路径必须为绝对路径: %s", item)
		}
		clean := CanonicalPath(item)
		if clean == "/" {
			return nil, fmt.Errorf("禁止将根目录 / 声明为无差别只读挂载")
		}
		info, err := os.Stat(clean)
		if err != nil {
			return nil, fmt.Errorf("只读挂载路径不可访问 %s: %w", item, err)
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("只读挂载路径必须是目录或普通文件: %s", item)
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out, nil
}

var safeHostEnvKeys = []string{
	"PATH",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
	"TERM",
	"TZ",
	"USER",
	"LOGNAME",
	"SYSTEMROOT",
}

// ChildEnvOptions controls clean environment construction for sandboxed processes.
type ChildEnvOptions struct {
	WorkspaceRoot   string
	TmpDir          string
	ProxyURL        string
	CredentialNames []string
	Room            map[string]string
	PathOverride    string
	Export          map[string]string
}

// BuildChildEnv constructs a sanitized child process environment without leaking host secrets
// (such as KEEL_SANDBOX_API_KEY or ambient cloud credentials).
func BuildChildEnv(opts ChildEnvOptions) []string {
	var env []string
	for _, k := range safeHostEnvKeys {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			env = setEnv(env, k, v)
		}
	}
	if _, ok := os.LookupEnv("PATH"); !ok {
		env = setEnv(env, "PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	if opts.WorkspaceRoot != "" {
		env = setEnv(env, "HOME", opts.WorkspaceRoot)
	}
	if opts.TmpDir != "" {
		env = setEnv(env, "TMPDIR", opts.TmpDir)
	}
	if len(opts.CredentialNames) > 0 {
		env = setEnv(env, "KEEL_EGRESS_CREDENTIAL_NAMES", strings.Join(opts.CredentialNames, ","))
	}
	if opts.ProxyURL != "" {
		env = WithProxyEnv(env, opts.ProxyURL)
	}
	for k, v := range opts.Room {
		env = setEnv(env, k, v)
	}
	if opts.PathOverride != "" {
		env = setEnv(env, "PATH", opts.PathOverride)
	}
	for k, v := range opts.Export {
		env = setEnv(env, k, v)
	}
	return env
}

// WithProxyEnv sets standard HTTP(S) proxy environment variables on env, clears NO_PROXY,
// and materializes non-secret KEEL_EGRESS_<NAME>_URL local gateway endpoints for registered credentials.
func WithProxyEnv(env []string, proxyURL string) []string {
	if proxyURL == "" {
		return env
	}
	trimmed := strings.TrimRight(proxyURL, "/")
	env = setEnv(env, "HTTP_PROXY", proxyURL)
	env = setEnv(env, "HTTPS_PROXY", proxyURL)
	env = setEnv(env, "http_proxy", proxyURL)
	env = setEnv(env, "https_proxy", proxyURL)
	env = setEnv(env, "NO_PROXY", "")
	env = setEnv(env, "no_proxy", "")
	env = setEnv(env, "KEEL_EGRESS_GATEWAY_URL", trimmed+strings.TrimSuffix(EgressGatewayPrefix, "/"))
	if rawNames := lookupEnvSlice(env, "KEEL_EGRESS_CREDENTIAL_NAMES"); rawNames != "" {
		for _, name := range strings.Split(rawNames, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			env = setEnv(env, CredentialEnvVarName(name), trimmed+EgressGatewayPrefix+name)
		}
	}
	return env
}

func lookupEnvSlice(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return entry[len(prefix):]
		}
	}
	return ""
}

// MergeEnv layers sanitized base environ, then room env, then optional PATH override, then shell export.
func MergeEnv(room map[string]string, pathOverride string, export map[string]string) []string {
	return BuildChildEnv(ChildEnvOptions{
		Room:         room,
		PathOverride: pathOverride,
		Export:       export,
	})
}

// EnvWithPath builds sanitized env with optional PATH override and exports.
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
