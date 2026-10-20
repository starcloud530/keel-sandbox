package sandbox

import (
	"fmt"
	"os"
	"sync"
)

// Sandbox is one isolated room (Keel Sandbox contract, server-side).
type Sandbox struct {
	ID            string
	Mode          Mode
	Paths         Paths
	WorkspaceRoot string
	Runtime       string // local | docker
	Version       string
	AllowFallback bool

	Files    *Files
	Commands *Commands
	Shells   *Shells
	Env      *EnvStore

	mu    sync.Mutex
	alive bool
}

// Open creates a sandbox room.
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
	if err := RequireConfine(mode, opts.AllowFallback); err != nil {
		return nil, err
	}

	sb := &Sandbox{
		ID:            newShellID(),
		Mode:          mode,
		Paths:         paths,
		WorkspaceRoot: ws,
		AllowFallback: opts.AllowFallback,
		alive:         true,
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
	sb.Shells = newShells(mode, paths, ws, opts.AllowFallback, assertAlive, opts.Approve, sb.Env)
	sb.Commands = newCommands(mode, paths, ws, opts.AllowFallback, assertAlive, sb.Shells, opts.Approve, sb.Env)
	sb.Files = newFiles(mode, paths, ws, assertAlive, sb.Shells.CwdOf, opts.Approve)
	return sb, nil
}

// Info builds GET /info payload.
func (s *Sandbox) Info() Info {
	runtimes := DiscoverPythonRuntimes(s.WorkspaceRoot)
	info := Info{
		Mode:           s.Mode,
		Paths:          s.Paths,
		WorkspaceRoot:  s.WorkspaceRoot,
		PythonRuntimes: runtimes,
		DefaultPython:  DefaultPython(runtimes),
		Name:           "keel-sandbox",
		Version:        s.Version,
		Runtime:        s.Runtime,
		ConfineBackend: ConfineLabel(s.AllowFallback, s.Runtime),
		Runtimes:       DetectToolRuntimes(),
		Capabilities:   Capabilities{EnvStore: true},
		EnvKeyCount:    s.envKeyCount(),
	}
	return info
}

func (s *Sandbox) envKeyCount() int {
	if s.Env == nil {
		return 0
	}
	return s.Env.Count()
}

// Kill stops jobs and shells, then closes the room.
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
}
