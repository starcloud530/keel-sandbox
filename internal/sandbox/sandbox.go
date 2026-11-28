package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// roomExec bundles confinement and sanitized child environment settings for a Sandbox room.
type roomExec struct {
	spec     ConfineSpec
	confiner Confiner
	tmpDir   string
	proxyURL string // non-empty when host TCP proxy is used directly (Seatbelt / fallback)
}

func (r *roomExec) Wrap(argv []string) ([]string, error) {
	return r.confiner.Wrap(r.spec, argv)
}

func (r *roomExec) ChildEnv(room map[string]string, pathOverride string, export map[string]string) []string {
	return BuildChildEnv(ChildEnvOptions{
		WorkspaceRoot: r.spec.WorkspaceRoot,
		TmpDir:        r.tmpDir,
		ProxyURL:      r.proxyURL,
		Room:          room,
		PathOverride:  pathOverride,
		Export:        export,
	})
}

// Sandbox is one isolated room (Keel Sandbox contract, server-side).
type Sandbox struct {
	ID                 string
	Mode               Mode
	Paths              Paths
	WorkspaceRoot      string
	Runtime            string // local | docker
	Version            string
	AllowFallback      bool
	ReadOnlyMounts     []string
	EgressAllowDomains []string

	Files    *Files
	Commands *Commands
	Shells   *Shells
	Env      *EnvStore

	confiner Confiner
	egress   *EgressProxy

	mu    sync.Mutex
	alive bool
}

// Open creates a sandbox room, starts its controlled egress proxy, and runs Fail-Closed confinement probes.
func Open(opts CreateOptions) (*Sandbox, error) {
	mode := opts.Mode
	if mode == "" {
		mode = ModeWorkspaceWrite
	}
	paths := opts.Paths
	if paths == "" {
		paths = PathsWorkspace
	}
	ws := CanonicalPath(opts.WorkspaceRoot)
	if ws == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		ws = CanonicalPath(cwd)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return nil, err
	}

	roMounts, err := NormalizeReadOnlyMounts(opts.ReadOnlyMounts)
	if err != nil {
		return nil, err
	}
	allowDomains := normalizeDomains(opts.EgressAllowDomains)

	var roomTmp string
	if mode == ModeWorkspaceWrite {
		roomTmp = filepath.Join(ws, ".agentos", "tmp")
		if err := os.MkdirAll(roomTmp, 0o700); err != nil {
			return nil, err
		}
	}

	roomID := newShellID()
	var egress *EgressProxy
	var sockPath, sockDir string
	detected := DetectBackend()

	if mode != ModeDangerFullAccess {
		wantUnix := detected == BackendBwrap
		wantTCP := detected != BackendBwrap || opts.AllowFallback
		if wantUnix {
			sockPath, sockDir, err = NewPrivateUnixSocketPath(roomID)
			if err != nil {
				return nil, fmt.Errorf("创建出口代理通道失败: %w", err)
			}
		}
		egress, err = StartEgressProxy(EgressConfig{
			AllowDomains: allowDomains,
			ListenUnix:   sockPath,
			CleanupDir:   sockDir,
			ListenTCP:    wantTCP,
		})
		if err != nil {
			if sockDir != "" {
				_ = os.RemoveAll(sockDir)
			}
			return nil, err
		}
	}

	bridgeBin := strings.TrimSpace(opts.BridgeBin)
	if bridgeBin == "" && detected == BackendBwrap {
		if exe, exeErr := os.Executable(); exeErr == nil {
			bridgeBin = CanonicalPath(exe)
		}
	}

	spec := ConfineSpec{
		Mode:           mode,
		Paths:          paths,
		WorkspaceRoot:  ws,
		ReadOnlyMounts: roMounts,
		ProxyUnixSock:  egress.UnixSocket(),
		ProxyTCPPort:   egress.TCPPort(),
		BridgeBin:      bridgeBin,
	}

	confiner, err := NewConfiner(spec, opts.AllowFallback)
	if err != nil {
		egress.Close()
		return nil, err
	}

	proxyURL := ""
	if egress != nil && confiner.Backend() != BackendBwrap {
		proxyURL = egress.HTTPProxyURL()
	}

	execCfg := &roomExec{
		spec:     spec,
		confiner: confiner,
		tmpDir:   roomTmp,
		proxyURL: proxyURL,
	}

	sb := &Sandbox{
		ID:                 roomID,
		Mode:               mode,
		Paths:              paths,
		WorkspaceRoot:      ws,
		AllowFallback:      opts.AllowFallback,
		ReadOnlyMounts:     roMounts,
		EgressAllowDomains: allowDomains,
		confiner:           confiner,
		egress:             egress,
		alive:              true,
	}
	assertAlive := func() error {
		sb.mu.Lock()
		defer sb.mu.Unlock()
		if !sb.alive {
			return fmt.Errorf("沙箱已关闭")
		}
		return nil
	}
	sb.Env = newEnvStore(ws)
	sb.Shells = newShells(execCfg, assertAlive, opts.Approve, sb.Env)
	sb.Commands = newCommands(execCfg, assertAlive, sb.Shells, opts.Approve, sb.Env)
	sb.Files = newFiles(mode, paths, ws, assertAlive, sb.Shells.CwdOf, opts.Approve)
	return sb, nil
}

// EgressProxyURL returns the room's host-side HTTP proxy URL when active (empty if danger-full-access or Unix-only).
func (s *Sandbox) EgressProxyURL() string {
	if s == nil || s.egress == nil {
		return ""
	}
	return s.egress.HTTPProxyURL()
}

// ActiveBackend returns the verified Confiner backend in use by this room.
func (s *Sandbox) ActiveBackend() Backend {
	if s == nil || s.confiner == nil {
		return BackendNone
	}
	return s.confiner.Backend()
}

// Info builds GET /info payload.
func (s *Sandbox) Info() Info {
	runtimes := DiscoverPythonRuntimes(s.WorkspaceRoot, s.ReadOnlyMounts...)
	backend := BackendNone
	if s.confiner != nil {
		backend = s.confiner.Backend()
	}
	info := Info{
		Mode:               s.Mode,
		Paths:              s.Paths,
		WorkspaceRoot:      s.WorkspaceRoot,
		PythonRuntimes:     runtimes,
		DefaultPython:      DefaultPython(runtimes),
		Name:               "keel-sandbox",
		Version:            s.Version,
		Runtime:            s.Runtime,
		ConfineBackend:     ConfineLabelFor(backend, s.AllowFallback, s.Runtime),
		ReadOnlyMounts:     s.ReadOnlyMounts,
		EgressAllowDomains: s.EgressAllowDomains,
		Runtimes:           DetectToolRuntimes(),
		Capabilities: Capabilities{
			EnvStore:    true,
			EgressProxy: s.egress != nil,
		},
		EnvKeyCount: s.envKeyCount(),
	}
	return info
}

func (s *Sandbox) envKeyCount() int {
	if s.Env == nil {
		return 0
	}
	return s.Env.Count()
}

// Kill stops jobs, shells, and the room egress proxy, then closes the room.
func (s *Sandbox) Kill() {
	s.mu.Lock()
	if !s.alive {
		s.mu.Unlock()
		return
	}
	s.alive = false
	s.mu.Unlock()
	s.Commands.KillAll()
	s.Shells.KillAll()
	s.egress.Close()
}
