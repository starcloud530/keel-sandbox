package sandbox

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RoomStatus represents the lifecycle state of a multi-tenant sandbox lease.
type RoomStatus string

const (
	RoomStatusActive     RoomStatus = "active"
	RoomStatusHibernated RoomStatus = "hibernated"
	RoomStatusExpired    RoomStatus = "expired"
	RoomStatusReleased   RoomStatus = "released"
)

const (
	DefaultMaxRooms        = 32
	DefaultRoomTTL         = 1 * time.Hour
	MaxRoomTTL             = 24 * time.Hour
	DefaultRoomIdleTimeout = 10 * time.Minute
	DefaultReapInterval    = 1 * time.Second
)

// RoomError carries an explicit HTTP status and machine-readable error code for lease operations.
type RoomError struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *RoomError) Error() string { return e.Message }

// RoomMeta is persisted at <roomsRoot>/<roomId>/meta.json (mode 0600).
// Raw lease tokens are NEVER stored on disk; only SHA-256 tokenHash is persisted.
type RoomMeta struct {
	RoomID             string     `json:"roomId"`
	TokenHash          string     `json:"tokenHash"`
	Owner              string     `json:"owner,omitempty"`
	Status             RoomStatus `json:"status"`
	Mode               Mode       `json:"mode"`
	Paths              Paths      `json:"paths"`
	EgressAllowDomains []string   `json:"egressAllowDomains,omitempty"`
	Quota              QuotaSpec  `json:"quota"`
	IdleTimeoutMs      int64      `json:"idleTimeoutMs"`
	CreatedAt          string     `json:"createdAt"`
	ExpiresAt          string     `json:"expiresAt"`
	UpdatedAt          string     `json:"updatedAt"`
}

// RoomView is the public lease representation returned by allocate/query/renew/release.
type RoomView struct {
	LeaseToken    string     `json:"leaseToken,omitempty"`
	RoomID        string     `json:"roomId"`
	Owner         string     `json:"owner,omitempty"`
	Status        RoomStatus `json:"status"`
	Mode          Mode       `json:"mode"`
	WorkspaceRoot string     `json:"workspaceRoot,omitempty"`
	Quota         QuotaSpec  `json:"quota"`
	IdleTimeoutMs int64      `json:"idleTimeoutMs"`
	CreatedAt     string     `json:"createdAt"`
	ExpiresAt     string     `json:"expiresAt"`
	RemainingMs   int64      `json:"remainingMs"`
}

// AllocateRoomOptions configures POST /rooms lease creation.
type AllocateRoomOptions struct {
	Owner              string     `json:"owner,omitempty"`
	IdempotencyKey     string     `json:"idempotencyKey,omitempty"`
	TTLMs              *int64     `json:"ttlMs,omitempty"`
	IdleTimeoutMs      *int64     `json:"idleTimeoutMs,omitempty"`
	Mode               Mode       `json:"mode,omitempty"`
	EgressAllowDomains []string   `json:"egressAllowDomains,omitempty"`
	Quota              *QuotaSpec `json:"quota,omitempty"`
}

// RoomManagerConfig configures the multi-tenant room pool.
type RoomManagerConfig struct {
	RoomsRoot          string
	MaxRooms           int
	DefaultTTL         time.Duration
	DefaultIdleTimeout time.Duration
	ReapInterval       time.Duration
	Runtime            string
	Version            string
	DefaultMode        Mode
	DefaultPaths       Paths
	ReadOnlyMounts     []string
	DenyReadPaths      []string
	EgressAllowDomains []string
	DefaultQuota       QuotaSpec
	Cgroup             *CgroupRunner
	MaxRoomFg          int
	MaxRoomBg          int
	HostGate           *ExecGate
	HostBgGate         *ExecGate
	BridgeBin          string
	AllowFallback      bool
	Approve            Approver
	EgressTLSConfig    *tls.Config
	EgressLookupIP     func(ctx context.Context, host string) ([]netip.Addr, error)
	EgressDialTCP      func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
	Now                func() time.Time
}

type roomEntry struct {
	mu           sync.Mutex
	meta         RoomMeta
	roomDir      string
	workspaceDir string
	expiresAt    time.Time
	idleTimeout  time.Duration
	lastActive   time.Time
	inFlight     int
	sb           *Sandbox
	roomCtx      context.Context
	cancelRoom   context.CancelFunc

	execMu   sync.Mutex
	execByID map[string]*execRecord
	execIdem map[string]string
}

type idempotentAlloc struct {
	tokenHash  string
	leaseToken string
}

// RoomManager manages isolated tenant workspaces, opaque lease tokens, hibernation, TTL expiry, and startup reconciliation.
type RoomManager struct {
	cfg    RoomManagerConfig
	mu     sync.RWMutex
	byHash map[string]*roomEntry
	idem   map[string]idempotentAlloc

	stopCh chan struct{}
	doneCh chan struct{}
}

// NewRoomManager initializes the rooms directory, reconciles leftover rooms from prior runs, and starts the lease reaper.
func NewRoomManager(cfg RoomManagerConfig) (*RoomManager, error) {
	if strings.TrimSpace(cfg.RoomsRoot) == "" {
		return nil, fmt.Errorf("roomsRoot 不能为空")
	}
	root, err := filepath.Abs(cfg.RoomsRoot)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	cfg.RoomsRoot = CanonicalPath(root)
	if cfg.MaxRooms <= 0 {
		cfg.MaxRooms = DefaultMaxRooms
	}
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = DefaultRoomTTL
	}
	if cfg.DefaultIdleTimeout < 0 {
		cfg.DefaultIdleTimeout = DefaultRoomIdleTimeout
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = DefaultReapInterval
	}
	if cfg.DefaultMode == "" {
		cfg.DefaultMode = ModeWorkspaceWrite
	}
	if cfg.DefaultPaths == "" {
		cfg.DefaultPaths = PathsWorkspace
	}
	cfg.DefaultQuota = cfg.DefaultQuota.Normalize(DefaultQuotaSpec())
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	m := &RoomManager{
		cfg:    cfg,
		byHash: make(map[string]*roomEntry),
		idem:   make(map[string]idempotentAlloc),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	if err := m.reconcileOnStartup(); err != nil {
		return nil, err
	}
	go m.reapLoop()
	return m, nil
}

// Close stops the reaper and terminates all active room processes (preserving workspace dirs on graceful shutdown so unexpired leases can hibernate/resume).
func (m *RoomManager) Close() {
	select {
	case <-m.stopCh:
		return
	default:
		close(m.stopCh)
	}
	<-m.doneCh

	m.mu.RLock()
	entries := make([]*roomEntry, 0, len(m.byHash))
	for _, e := range m.byHash {
		entries = append(entries, e)
	}
	m.mu.RUnlock()

	for _, e := range entries {
		e.mu.Lock()
		if e.cancelRoom != nil {
			e.cancelRoom()
		}
		if e.sb != nil {
			e.sb.Kill()
			e.sb = nil
		}
		e.mu.Unlock()
	}
}

func (m *RoomManager) reconcileOnStartup() error {
	dirEntries, err := os.ReadDir(m.cfg.RoomsRoot)
	if err != nil {
		return err
	}
	now := m.cfg.Now().UTC()
	for _, de := range dirEntries {
		if !de.IsDir() {
			continue
		}
		roomDir := filepath.Join(m.cfg.RoomsRoot, de.Name())
		metaPath := filepath.Join(roomDir, "meta.json")
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			// Incomplete directory without metadata: clean up orphan dir.
			_ = os.RemoveAll(roomDir)
			continue
		}
		var meta RoomMeta
		if err := json.Unmarshal(raw, &meta); err != nil || meta.RoomID == "" || meta.TokenHash == "" {
			_ = os.RemoveAll(roomDir)
			continue
		}
		// Always stop any leftover orphan systemd scopes from prior crash.
		if m.cfg.Cgroup != nil {
			m.cfg.Cgroup.KillRoomScopes(meta.RoomID)
		}
		wsDir := filepath.Join(roomDir, "workspace")
		exp, parseErr := time.Parse(time.RFC3339Nano, meta.ExpiresAt)
		if parseErr != nil {
			exp = now.Add(-time.Second)
		}

		entry := &roomEntry{
			meta:         meta,
			roomDir:      roomDir,
			workspaceDir: wsDir,
			expiresAt:    exp,
			idleTimeout:  time.Duration(meta.IdleTimeoutMs) * time.Millisecond,
			lastActive:   now,
			execByID:     make(map[string]*execRecord),
			execIdem:     make(map[string]string),
		}

		if meta.Status == RoomStatusExpired || meta.Status == RoomStatusReleased || !now.Before(exp) {
			if meta.Status != RoomStatusReleased {
				entry.meta.Status = RoomStatusExpired
			}
			entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
			_ = os.RemoveAll(wsDir)
			_ = os.RemoveAll(filepath.Join(roomDir, "vault"))
			_ = writeRoomMeta(metaPath, entry.meta)
			m.byHash[meta.TokenHash] = entry
			continue
		}

		// Unexpired room: if workspace directory still exists, hibernate it for seamless wake; otherwise mark expired (never silently recreate empty dir).
		if st, err := os.Stat(wsDir); err != nil || !st.IsDir() {
			entry.meta.Status = RoomStatusExpired
			entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
			_ = os.RemoveAll(filepath.Join(roomDir, "vault"))
			_ = writeRoomMeta(metaPath, entry.meta)
			m.byHash[meta.TokenHash] = entry
			continue
		}

		entry.meta.Status = RoomStatusHibernated
		entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
		_ = writeRoomMeta(metaPath, entry.meta)
		m.byHash[meta.TokenHash] = entry
	}
	return nil
}

// Allocate creates a new isolated tenant room and returns an opaque high-entropy leaseToken.
func (m *RoomManager) Allocate(opts AllocateRoomOptions) (RoomView, error) {
	owner := strings.TrimSpace(opts.Owner)
	idemKey := strings.TrimSpace(opts.IdempotencyKey)
	now := m.cfg.Now().UTC()

	if idemKey != "" {
		scopedKey := owner + "\x00" + idemKey
		m.mu.RLock()
		prev, ok := m.idem[scopedKey]
		var existing *roomEntry
		if ok {
			existing = m.byHash[prev.tokenHash]
		}
		m.mu.RUnlock()
		if existing != nil {
			existing.mu.Lock()
			st := existing.meta.Status
			stillValid := (st == RoomStatusActive || st == RoomStatusHibernated) && now.Before(existing.expiresAt)
			view := existing.toViewLocked(now, prev.leaseToken)
			existing.mu.Unlock()
			if stillValid {
				return view, nil
			}
		}
	}

	mode := opts.Mode
	if mode == "" {
		mode = m.cfg.DefaultMode
	}
	switch mode {
	case ModeReadOnly, ModeWorkspaceWrite, ModeDangerFullAccess:
	default:
		return RoomView{}, &RoomError{HTTPStatus: http.StatusBadRequest, Code: "invalid_mode", Message: fmt.Sprintf("不支持的沙箱模式 %q", mode)}
	}

	ttl := m.cfg.DefaultTTL
	if opts.TTLMs != nil {
		if *opts.TTLMs <= 0 {
			return RoomView{}, &RoomError{HTTPStatus: http.StatusBadRequest, Code: "invalid_ttl", Message: "ttlMs 必须大于 0"}
		}
		ttl = time.Duration(*opts.TTLMs) * time.Millisecond
		if ttl > MaxRoomTTL {
			ttl = MaxRoomTTL
		}
	}

	idle := m.cfg.DefaultIdleTimeout
	if opts.IdleTimeoutMs != nil {
		if *opts.IdleTimeoutMs < 0 {
			idle = 0
		} else {
			idle = time.Duration(*opts.IdleTimeoutMs) * time.Millisecond
		}
	}

	quota := m.cfg.DefaultQuota
	if opts.Quota != nil {
		quota = opts.Quota.Normalize(m.cfg.DefaultQuota)
	}

	egressDomains := m.cfg.EgressAllowDomains
	if len(opts.EgressAllowDomains) > 0 {
		egressDomains = normalizeDomains(opts.EgressAllowDomains)
	}

	m.mu.Lock()
	if m.liveRoomCountLocked(now) >= m.cfg.MaxRooms {
		m.mu.Unlock()
		return RoomView{}, &RoomError{
			HTTPStatus: http.StatusTooManyRequests,
			Code:       "max_rooms_exceeded",
			Message:    fmt.Sprintf("活跃房间数已达上限 %d", m.cfg.MaxRooms),
		}
	}
	roomID := newShellID()
	leaseToken := newLeaseToken()
	tokenHash := hashLeaseToken(leaseToken)
	roomDir := filepath.Join(m.cfg.RoomsRoot, roomID)
	wsDir := filepath.Join(roomDir, "workspace")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		m.mu.Unlock()
		return RoomView{}, err
	}
	wsDir = CanonicalPath(wsDir)
	exp := now.Add(ttl)

	meta := RoomMeta{
		RoomID:             roomID,
		TokenHash:          tokenHash,
		Owner:              owner,
		Status:             RoomStatusActive,
		Mode:               mode,
		Paths:              m.cfg.DefaultPaths,
		EgressAllowDomains: egressDomains,
		Quota:              quota,
		IdleTimeoutMs:      idle.Milliseconds(),
		CreatedAt:          now.Format(time.RFC3339Nano),
		ExpiresAt:          exp.Format(time.RFC3339Nano),
		UpdatedAt:          now.Format(time.RFC3339Nano),
	}
	entry := &roomEntry{
		meta:         meta,
		roomDir:      roomDir,
		workspaceDir: wsDir,
		expiresAt:    exp,
		idleTimeout:  idle,
		lastActive:   now,
		execByID:     make(map[string]*execRecord),
		execIdem:     make(map[string]string),
	}
	m.byHash[tokenHash] = entry
	if idemKey != "" {
		m.idem[owner+"\x00"+idemKey] = idempotentAlloc{tokenHash: tokenHash, leaseToken: leaseToken}
	}
	m.mu.Unlock()

	entry.mu.Lock()
	if err := m.openEntrySandboxLocked(entry); err != nil {
		entry.mu.Unlock()
		m.mu.Lock()
		delete(m.byHash, tokenHash)
		m.mu.Unlock()
		_ = os.RemoveAll(roomDir)
		return RoomView{}, err
	}
	if err := writeRoomMeta(filepath.Join(roomDir, "meta.json"), entry.meta); err != nil {
		entry.sb.Kill()
		entry.sb = nil
		entry.mu.Unlock()
		m.mu.Lock()
		delete(m.byHash, tokenHash)
		m.mu.Unlock()
		_ = os.RemoveAll(roomDir)
		return RoomView{}, err
	}
	view := entry.toViewLocked(now, leaseToken)
	entry.mu.Unlock()
	return view, nil
}

// Query inspects the current state of a lease without extending TTL or waking a hibernated room.
func (m *RoomManager) Query(token string) (RoomView, error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return RoomView{}, err
	}
	now := m.cfg.Now().UTC()
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if (entry.meta.Status == RoomStatusActive || entry.meta.Status == RoomStatusHibernated) && !now.Before(entry.expiresAt) {
		m.transitionLockedToTerminal(entry, RoomStatusExpired, now)
	}
	return entry.toViewLocked(now, ""), nil
}

// Renew extends the TTL of a live (active or hibernated) room. Expired or released leases cannot be resurrected.
func (m *RoomManager) Renew(token string, ttlMs *int64, callerOwner string) (RoomView, error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return RoomView{}, err
	}
	now := m.cfg.Now().UTC()
	entry.mu.Lock()
	defer entry.mu.Unlock()

	if err := checkOwnerMatch(entry.meta.Owner, callerOwner); err != nil {
		return RoomView{}, err
	}
	if (entry.meta.Status == RoomStatusActive || entry.meta.Status == RoomStatusHibernated) && !now.Before(entry.expiresAt) {
		m.transitionLockedToTerminal(entry, RoomStatusExpired, now)
	}
	switch entry.meta.Status {
	case RoomStatusExpired:
		return RoomView{}, &RoomError{HTTPStatus: http.StatusGone, Code: "expired", Message: "房间租约已到期销毁，禁止续租复活"}
	case RoomStatusReleased:
		return RoomView{}, &RoomError{HTTPStatus: http.StatusGone, Code: "released", Message: "房间租约已主动释放"}
	}

	ttl := m.cfg.DefaultTTL
	if ttlMs != nil {
		if *ttlMs <= 0 {
			return RoomView{}, &RoomError{HTTPStatus: http.StatusBadRequest, Code: "invalid_ttl", Message: "ttlMs 必须大于 0"}
		}
		ttl = time.Duration(*ttlMs) * time.Millisecond
		if ttl > MaxRoomTTL {
			ttl = MaxRoomTTL
		}
	}
	entry.expiresAt = now.Add(ttl)
	entry.lastActive = now
	entry.meta.ExpiresAt = entry.expiresAt.Format(time.RFC3339Nano)
	entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
	_ = writeRoomMeta(filepath.Join(entry.roomDir, "meta.json"), entry.meta)
	return entry.toViewLocked(now, ""), nil
}

// Release destroys a room's process tree, cgroup scopes, and workspace directory.
// Idempotent ONLY for matching owner; unknown tokens or cross-owner calls are rejected (#6).
func (m *RoomManager) Release(token string, callerOwner string) (RoomView, error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return RoomView{}, err
	}
	now := m.cfg.Now().UTC()
	entry.mu.Lock()
	defer entry.mu.Unlock()

	if err := checkOwnerMatch(entry.meta.Owner, callerOwner); err != nil {
		return RoomView{}, err
	}
	if entry.meta.Status == RoomStatusReleased || entry.meta.Status == RoomStatusExpired {
		return entry.toViewLocked(now, ""), nil
	}
	m.transitionLockedToTerminal(entry, RoomStatusReleased, now)
	return entry.toViewLocked(now, ""), nil
}

// AcquireSandbox resolves a leaseToken, wakes a hibernated room if needed, and pins it against idle hibernation until releaseFn is called.
func (m *RoomManager) AcquireSandbox(reqCtx context.Context, token string) (*Sandbox, context.Context, func(), error) {
	entry, err := m.lookupEntry(token)
	if err != nil {
		return nil, nil, nil, err
	}
	now := m.cfg.Now().UTC()
	entry.mu.Lock()
	if (entry.meta.Status == RoomStatusActive || entry.meta.Status == RoomStatusHibernated) && !now.Before(entry.expiresAt) {
		m.transitionLockedToTerminal(entry, RoomStatusExpired, now)
	}
	switch entry.meta.Status {
	case RoomStatusExpired:
		entry.mu.Unlock()
		return nil, nil, nil, &RoomError{HTTPStatus: http.StatusGone, Code: "expired", Message: "房间租约已到期销毁"}
	case RoomStatusReleased:
		entry.mu.Unlock()
		return nil, nil, nil, &RoomError{HTTPStatus: http.StatusGone, Code: "released", Message: "房间租约已释放"}
	}

	if entry.meta.Status == RoomStatusHibernated || entry.sb == nil {
		// Never silently recreate a missing workspace directory (#6).
		if st, statErr := os.Stat(entry.workspaceDir); statErr != nil || !st.IsDir() {
			m.transitionLockedToTerminal(entry, RoomStatusExpired, now)
			entry.mu.Unlock()
			return nil, nil, nil, &RoomError{HTTPStatus: http.StatusGone, Code: "expired", Message: "房间工作区已不存在，拒绝静默重建空目录"}
		}
		if wakeErr := m.openEntrySandboxLocked(entry); wakeErr != nil {
			entry.mu.Unlock()
			return nil, nil, nil, wakeErr
		}
		entry.meta.Status = RoomStatusActive
		entry.meta.UpdatedAt = now.Format(time.RFC3339Nano)
		_ = writeRoomMeta(filepath.Join(entry.roomDir, "meta.json"), entry.meta)
	}

	entry.inFlight++
	entry.lastActive = now
	sb := entry.sb
	roomCtx := entry.roomCtx
	entry.mu.Unlock()

	mergedCtx, cancelMerged := mergeContexts(reqCtx, roomCtx)
	var once sync.Once
	release := func() {
		once.Do(func() {
			cancelMerged()
			entry.mu.Lock()
			if entry.inFlight > 0 {
				entry.inFlight--
			}
			entry.lastActive = m.cfg.Now().UTC()
			entry.mu.Unlock()
		})
	}
	return sb, mergedCtx, release, nil
}
