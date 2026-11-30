package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// roomExec bundles confinement, cgroup v2 quotas, concurrency slots, and sanitized child env for a Sandbox room.
type roomExec struct {
	roomID     string
	spec       ConfineSpec
	confiner   Confiner
	quota      QuotaSpec
	cgroup     *CgroupRunner
	roomSlot   *RoomSlot
	roomBgSlot *RoomSlot
	hostGate   *ExecGate
	hostBgGate *ExecGate
	creds      *CredentialStore
	tmpDir     string
	proxyURL   string // non-empty when host TCP proxy is used directly (Seatbelt / fallback)
}

func (r *roomExec) Wrap(argv []string) ([]string, error) {
	wrapped, err := r.confiner.Wrap(r.spec, argv)
	if err != nil {
		return nil, err
	}
	if r.cgroup != nil && r.cgroup.Available() {
		wrapped = r.cgroup.Wrap(r.roomID, r.quota, wrapped)
	}
	return wrapped, nil
}

func (r *roomExec) AcquireSlots(ctx context.Context, queueTimeout *time.Duration) (func(), error) {
	qt := time.Duration(-1)
	if queueTimeout != nil {
		qt = *queueTimeout
	}
	return AcquireRoomAndHostSlots(ctx, r.roomSlot, r.hostGate, qt)
}

func (r *roomExec) AcquireBgSlots(ctx context.Context, queueTimeout *time.Duration) (func(), error) {
	qt := time.Duration(-1)
	if queueTimeout != nil {
		qt = *queueTimeout
	}
	return AcquireRoomAndHostSlots(ctx, r.roomBgSlot, r.hostBgGate, qt)
}

// ChildEnv is the sanitized environment for the sandboxed command.
// A systemd-run --user wrapper must be started with commandLaunch so host
// bus variables stay on the outer process.
func (r *roomExec) ChildEnv(room map[string]string, pathOverride string, export map[string]string) []string {
	var credNames []string
	if r.creds != nil {
		credNames = r.creds.Names()
	}
	return BuildChildEnv(ChildEnvOptions{
		WorkspaceRoot:   r.spec.WorkspaceRoot,
		TmpDir:          r.tmpDir,
		ProxyURL:        r.proxyURL,
		CredentialNames: credNames,
		Room:            room,
		PathOverride:    pathOverride,
		Export:          export,
	})
}

// Sandbox is one isolated room (Keel Sandbox contract, server-side).
type Sandbox struct {
	ID                 string
	Mode               Mode
	Paths              Paths
	WorkspaceRoot      string
	VaultDir           string
	Runtime            string // local | docker
	Version            string
	AllowFallback      bool
	ReadOnlyMounts     []string
	EgressAllowDomains []string
	Quota              QuotaSpec
	MultiRoomEnabled   bool

	Files       *Files
	Commands    *Commands
	Shells      *Shells
	Env         *EnvStore
	Credentials *CredentialStore

	confiner     Confiner
	cgroup       *CgroupRunner
	egress       *EgressProxy
	execCfg      *roomExec
	tempVaultDir string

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

	roomID := strings.TrimSpace(opts.RoomID)
	if roomID == "" {
		roomID = newShellID()
	}

	var vaultDir, tempVaultDir string
	if strings.TrimSpace(opts.VaultDir) != "" {
		if err := os.MkdirAll(opts.VaultDir, 0o700); err != nil {
			return nil, fmt.Errorf("创建盒外机密库目录失败: %w", err)
		}
		vaultDir = CanonicalPath(opts.VaultDir)
		if isInside(vaultDir, ws) || isInside(ws, vaultDir) {
			return nil, fmt.Errorf("盒外机密库目录 (%s) 严禁与工作区 (%s) 重叠或嵌套", vaultDir, ws)
		}
	} else {
		tv, err := os.MkdirTemp(os.TempDir(), "keel-vault-"+shortToken(roomID)+"-")
		if err != nil {
			return nil, fmt.Errorf("创建临时盒外机密库失败: %w", err)
		}
		if err := os.Chmod(tv, 0o700); err != nil {
			_ = os.RemoveAll(tv)
			return nil, err
		}
		tempVaultDir = CanonicalPath(tv)
		vaultDir = tempVaultDir
	}
	cleanupTempVault := func() {
		if tempVaultDir != "" {
			_ = os.RemoveAll(tempVaultDir)
		}
	}

	credStore := newCredentialStore(vaultDir)
	quota := opts.Quota.Normalize(DefaultQuotaSpec())
	var egress *EgressProxy
	var sockPath, sockDir string
	detected := DetectBackend()

	if mode != ModeDangerFullAccess {
		wantUnix := detected == BackendBwrap
		wantTCP := detected != BackendBwrap || opts.AllowFallback
		if wantUnix {
			sockPath, sockDir, err = NewPrivateUnixSocketPath(roomID)
			if err != nil {
				cleanupTempVault()
				return nil, fmt.Errorf("创建出口代理通道失败: %w", err)
			}
		}
		egress, err = StartEgressProxy(EgressConfig{
			AllowDomains:    allowDomains,
			ListenUnix:      sockPath,
			CleanupDir:      sockDir,
			ListenTCP:       wantTCP,
			Credentials:     credStore,
			TLSClientConfig: opts.EgressTLSConfig,
			LookupIP:        opts.EgressLookupIP,
			DialTCP:         opts.EgressDialTCP,
		})
		if err != nil {
			if sockDir != "" {
				_ = os.RemoveAll(sockDir)
			}
			cleanupTempVault()
			return nil, err
		}
	}

	bridgeBin := strings.TrimSpace(opts.BridgeBin)
	if bridgeBin == "" && detected == BackendBwrap {
		bridgeBin = registeredBridgeBin
	}

	denyReads := make([]string, 0, len(opts.DenyReadPaths)+1)
	denyReads = append(denyReads, opts.DenyReadPaths...)
	denyReads = append(denyReads, vaultDir)

	spec := ConfineSpec{
		Mode:           mode,
		Paths:          paths,
		WorkspaceRoot:  ws,
		ReadOnlyMounts: roMounts,
		DenyReadPaths:  denyReads,
		ProxyUnixSock:  egress.UnixSocket(),
		ProxyTCPPort:   egress.TCPPort(),
		BridgeBin:      bridgeBin,
	}

	confiner, err := NewConfiner(spec, opts.AllowFallback)
	if err != nil {
		egress.Close()
		cleanupTempVault()
		return nil, err
	}

	proxyURL := ""
	if egress != nil && confiner.Backend() != BackendBwrap {
		proxyURL = egress.HTTPProxyURL()
	}

	execCfg := &roomExec{
		roomID:     roomID,
		spec:       spec,
		confiner:   confiner,
		quota:      quota,
		cgroup:     opts.Cgroup,
		roomSlot:   NewRoomSlotCap(opts.MaxRoomFg),
		roomBgSlot: NewRoomBgSlot(opts.MaxRoomBg),
		hostGate:   opts.HostGate,
		hostBgGate: opts.HostBgGate,
		creds:      credStore,
		tmpDir:     roomTmp,
		proxyURL:   proxyURL,
	}

	sb := &Sandbox{
		ID:                 roomID,
		Mode:               mode,
		Paths:              paths,
		WorkspaceRoot:      ws,
		VaultDir:           vaultDir,
		AllowFallback:      opts.AllowFallback,
		ReadOnlyMounts:     roMounts,
		EgressAllowDomains: allowDomains,
		Quota:              quota,
		confiner:           confiner,
		cgroup:             opts.Cgroup,
		egress:             egress,
		execCfg:            execCfg,
		tempVaultDir:       tempVaultDir,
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
	sb.Env = newEnvStoreWithVault(vaultDir, ws)
	sb.Credentials = credStore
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

// AcquireBgSlots acquires per-room and host-wide background execution slots without blocking foreground commands.
func (s *Sandbox) AcquireBgSlots(ctx context.Context, queueTimeout *time.Duration) (func(), error) {
	if s == nil || s.execCfg == nil {
		return func() {}, nil
	}
	return s.execCfg.AcquireBgSlots(ctx, queueTimeout)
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
	cgroupAvail := s.cgroup != nil && s.cgroup.Available()
	var cgroupMode string
	var quotaPtr *QuotaSpec
	if cgroupAvail {
		cgroupMode = string(s.cgroup.Mode())
		q := s.Quota
		quotaPtr = &q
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
		CgroupMode:         cgroupMode,
		Quota:              quotaPtr,
		ReadOnlyMounts:     s.ReadOnlyMounts,
		EgressAllowDomains: s.EgressAllowDomains,
		Runtimes:           DetectToolRuntimes(),
		Capabilities: Capabilities{
			EnvStore:         true,
			EgressProxy:      s.egress != nil,
			CredentialBroker: s.egress != nil && s.Credentials != nil,
			CgroupV2:         cgroupAvail,
			MultiRoom:        s.MultiRoomEnabled,
		},
		EnvKeyCount:     s.envKeyCount(),
		CredentialCount: s.credentialCount(),
	}
	return info
}

func (s *Sandbox) envKeyCount() int {
	if s.Env == nil {
		return 0
	}
	return s.Env.Count()
}

func (s *Sandbox) credentialCount() int {
	if s.Credentials == nil {
		return 0
	}
	return s.Credentials.Count()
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
	if s.cgroup != nil {
		s.cgroup.KillRoomScopes(s.ID)
	}
	s.egress.Close()
	if s.tempVaultDir != "" {
		_ = os.RemoveAll(s.tempVaultDir)
	}
}
