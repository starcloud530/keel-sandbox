package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
	"github.com/starcloud530/keel-sandbox/internal/server"
)

const version = "0.6.0-dev"

func main() {
	sandbox.RegisterSelfAsBridgeBin()
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	switch os.Args[1] {
	case sandbox.NetnsBridgeSubcommand:
		os.Exit(sandbox.RunNetnsBridge(os.Args[2:]))
	case "serve":
		serveCmd(os.Args[2:])
	case "version", "-version", "--version":
		fmt.Println("keel-sandbox", version)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `keel-sandbox — Keel 兼容的 Agent 沙箱 HTTP 运行时（Go）

Usage:
  keel-sandbox serve [flags]
  keel-sandbox version

Flags (serve):
  --runtime              local | docker（部署形态；docker 镜像内默认 docker）
  --sandbox-mode         read-only | workspace-write | danger-full-access（默认 workspace-write）
  --paths                workspace | all（默认 workspace）
  --workspace            默认单房间工作区根目录（与 --rooms-root / --vault-dir 必须互不嵌套）
  --vault-dir            默认单房间盒外机密库目录（默认 $TMPDIR/keel-default-vault-<uid>）
  --rooms-root           多租户房间池根目录（默认 $TMPDIR/keel-rooms-<uid>；生产推荐 /var/lib/keel-sandbox/rooms）
  --max-rooms            最大活跃/休眠租约房间数（默认 32）
  --room-fg-concurrency  单房间最大前台并发命令数（默认 2）
  --max-active-exec      宿主机全局最大前台并发命令数（默认 8）
  --max-bg-per-room      单房间最大并发后台任务数（默认 3）
  --max-active-bg        宿主机全局最大并发后台任务数（默认 12）
  --room-ttl             默认房间租约有效时长（默认 1h）
  --room-idle-timeout    默认房间闲置软休眠时长（默认 10m；0 禁用休眠）
  --total-memory-max-mb  全机所有沙箱共享池 cgroup v2 总内存上限 MiB（默认 6144）
  --room-memory-max-mb   单房间共享 slice 内存上限 MiB（默认 768）
  --room-cpu-quota       单房间 Linux cgroup v2 CPU 配额百分比（默认 100）
  --room-tasks-max       单房间 Linux cgroup v2 最大进程/线程数（默认 256）
  --require-cgroup       强制要求 Linux cgroup v2 瞬态 scope 可用（Fail-Closed）
  --ro-mount             可重复；追加宿主机只读共享目录（如工具链 / miniforge）
  --egress-allow-domain  可重复；出网代理允许访问的域名（留空则放行公网并拦截本机/私网/云元数据）
  --addr                 监听地址（默认 :8787）
  --allow-fallback       无 bubblewrap/seatbelt 时允许降级（宿主机默认关闭，Fail-Closed）
  --skill-allow-prefix   可重复；/files/submit 的 URL 与 /commands/skill 旧 url 的白名单
  --auto-approve         默认 true；HTTP 无交互 TTY，自动放行审批
  --approve-webhook      可选；POST ApprovalRequest JSON，期望 {"allow":true}

Env:
  KEEL_SANDBOX_API_KEY               可选；Bearer 或 X-Api-Key
  AGENTOS_SANDBOX_API_KEY            KEEL_ 未设时回退
  KEEL_SANDBOX_MODE                  同 --runtime
  KEEL_SANDBOX_ROOMS_ROOT            同 --rooms-root
  KEEL_SANDBOX_MAX_ROOMS             同 --max-rooms
  KEEL_SANDBOX_MAX_ACTIVE_EXEC       同 --max-active-exec
  KEEL_SANDBOX_ROOM_TTL              同 --room-ttl
  KEEL_SANDBOX_ROOM_IDLE_TIMEOUT     同 --room-idle-timeout
  KEEL_SANDBOX_ROOM_MEMORY_MAX_MB    同 --room-memory-max-mb
  KEEL_SANDBOX_ROOM_CPU_QUOTA        同 --room-cpu-quota
  KEEL_SANDBOX_ROOM_TASKS_MAX        同 --room-tasks-max
  KEEL_SANDBOX_REQUIRE_CGROUP        true|false（默认 false）
  KEEL_SANDBOX_RO_MOUNTS             冒号或逗号分隔的额外宿主机只读挂载路径
  KEEL_SANDBOX_EGRESS_ALLOW_DOMAINS  逗号分隔的出网域名白名单
  KEEL_SANDBOX_SKILL_ALLOW_PREFIXES  逗号分隔白名单（与 --skill-allow-prefix 合并）
  KEEL_SANDBOX_AUTO_APPROVE          true|false（默认 true）
  KEEL_SANDBOX_APPROVE_WEBHOOK       审批回调 URL
`)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func serveCmd(args []string) {
	defaultRoomsRoot := filepath.Join(os.TempDir(), fmt.Sprintf("keel-rooms-%d", os.Getuid()))
	defaultVaultDir := filepath.Join(os.TempDir(), fmt.Sprintf("keel-default-vault-%d", os.Getuid()))

	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	runtimeMode := fs.String("runtime", envOr("KEEL_SANDBOX_MODE", "local"), "local | docker")
	sandboxMode := fs.String("sandbox-mode", "workspace-write", "read-only | workspace-write | danger-full-access")
	paths := fs.String("paths", "workspace", "workspace | all")
	workspace := fs.String("workspace", ".", "default workspace root")
	vaultDirFlag := fs.String("vault-dir", envOr("KEEL_SANDBOX_VAULT_DIR", defaultVaultDir), "host-only vault dir for default room")
	roomsRoot := fs.String("rooms-root", envOr("KEEL_SANDBOX_ROOMS_ROOT", defaultRoomsRoot), "multi-tenant rooms root")
	maxRooms := fs.Int("max-rooms", envInt("KEEL_SANDBOX_MAX_ROOMS", sandbox.DefaultMaxRooms), "max live/hibernated rooms")
	roomFgConc := fs.Int("room-fg-concurrency", envInt("KEEL_SANDBOX_ROOM_FG_CONCURRENCY", sandbox.DefaultRoomFgConcurrency), "per-room max foreground concurrent commands")
	maxActiveExec := fs.Int("max-active-exec", envInt("KEEL_SANDBOX_MAX_ACTIVE_EXEC", sandbox.DefaultMaxActiveExec), "host-wide max foreground concurrent commands")
	maxBgPerRoom := fs.Int("max-bg-per-room", envInt("KEEL_SANDBOX_MAX_BG_PER_ROOM", sandbox.DefaultMaxBgPerRoom), "per-room max concurrent background tasks")
	maxActiveBg := fs.Int("max-active-bg", envInt("KEEL_SANDBOX_MAX_ACTIVE_BG", sandbox.DefaultMaxActiveBg), "host-wide max concurrent background tasks")
	roomTTL := fs.Duration("room-ttl", envDuration("KEEL_SANDBOX_ROOM_TTL", sandbox.DefaultRoomTTL), "default room lease TTL")
	roomIdle := fs.Duration("room-idle-timeout", envDuration("KEEL_SANDBOX_ROOM_IDLE_TIMEOUT", sandbox.DefaultRoomIdleTimeout), "default room soft-idle hibernation timeout")
	totalMemMB := fs.Int64("total-memory-max-mb", int64(envInt("KEEL_SANDBOX_TOTAL_MEMORY_MAX_MB", 6144)), "pool-wide cgroup MemoryMax across all sandboxes in MiB")
	roomMemMB := fs.Int64("room-memory-max-mb", int64(envInt("KEEL_SANDBOX_ROOM_MEMORY_MAX_MB", 768)), "per-room shared slice MemoryMax in MiB")
	roomCPUQuota := fs.Int("room-cpu-quota", envInt("KEEL_SANDBOX_ROOM_CPU_QUOTA", sandbox.DefaultRoomCPUQuotaPercent), "per-room cgroup CPUQuota percent")
	roomTasksMax := fs.Int("room-tasks-max", envInt("KEEL_SANDBOX_ROOM_TASKS_MAX", sandbox.DefaultRoomTasksMax), "per-room cgroup TasksMax")
	requireCgroup := fs.Bool("require-cgroup", envBool("KEEL_SANDBOX_REQUIRE_CGROUP", false), "require Linux cgroup v2 scopes (Fail-Closed)")
	addr := fs.String("addr", ":8787", "listen address")
	allowFallback := fs.Bool("allow-fallback", false, "allow bare process when OS confinement unavailable")
	autoApprove := fs.Bool("auto-approve", envBool("KEEL_SANDBOX_AUTO_APPROVE", true), "auto-approve sandbox ops (HTTP default)")
	approveWebhook := fs.String("approve-webhook", strings.TrimSpace(os.Getenv("KEEL_SANDBOX_APPROVE_WEBHOOK")), "approval webhook URL")
	var skillPrefixes, roMounts, egressDomains multiFlag
	fs.Var(&skillPrefixes, "skill-allow-prefix", "allow prefix for skill URL fetch (repeatable)")
	fs.Var(&roMounts, "ro-mount", "additional read-only mount path inside sandbox (repeatable)")
	fs.Var(&egressDomains, "egress-allow-domain", "allowed outbound domain via egress proxy (repeatable)")
	_ = fs.Parse(args)

	if *runtimeMode == "docker" && !flagPassed(fs, "allow-fallback") && isInsideContainer() {
		*allowFallback = true
	}

	ws, err := filepath.Abs(*workspace)
	if err != nil {
		log.Fatalf("workspace: %v", err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		log.Fatalf("workspace mkdir: %v", err)
	}
	ws = sandbox.CanonicalPath(ws)

	absRoomsRoot, err := filepath.Abs(*roomsRoot)
	if err != nil {
		log.Fatalf("rooms-root: %v", err)
	}
	if err := os.MkdirAll(absRoomsRoot, 0o700); err != nil {
		log.Fatalf("rooms-root mkdir: %v", err)
	}
	absRoomsRoot = sandbox.CanonicalPath(absRoomsRoot)

	if err := validateDisjointRoots(ws, absRoomsRoot); err != nil {
		log.Fatalf("目录隔离校验失败: %v", err)
	}

	absVaultDir, err := filepath.Abs(*vaultDirFlag)
	if err != nil {
		log.Fatalf("vault-dir: %v", err)
	}
	if err := os.MkdirAll(absVaultDir, 0o700); err != nil {
		log.Fatalf("vault-dir mkdir: %v", err)
	}
	absVaultDir = sandbox.CanonicalPath(absVaultDir)
	if err := validateDisjointRoots(ws, absVaultDir); err != nil {
		log.Fatalf("目录隔离校验失败: %v", err)
	}
	if err := validateDisjointRoots(absRoomsRoot, absVaultDir); err != nil {
		log.Fatalf("目录隔离校验失败: %v", err)
	}

	mode := sandbox.Mode(strings.TrimSpace(*sandboxMode))
	switch mode {
	case sandbox.ModeReadOnly, sandbox.ModeWorkspaceWrite, sandbox.ModeDangerFullAccess:
	default:
		log.Fatalf("unsupported sandbox-mode %q", *sandboxMode)
	}
	pathPolicy := sandbox.Paths(strings.TrimSpace(*paths))
	switch pathPolicy {
	case sandbox.PathsWorkspace, sandbox.PathsAll:
	default:
		log.Fatalf("unsupported paths %q", *paths)
	}
	switch *runtimeMode {
	case "local", "docker":
	default:
		log.Fatalf("unsupported runtime %q", *runtimeMode)
	}

	approve, err := buildApprover(*autoApprove, strings.TrimSpace(*approveWebhook))
	if err != nil {
		log.Fatalf("approve: %v", err)
	}

	cgroupRunner, err := sandbox.ProbeCgroupRunner(*requireCgroup)
	if err != nil {
		log.Fatalf("cgroup probe: %v", err)
	}
	if *totalMemMB > 0 {
		cgroupRunner.ConfigurePoolSlice((*totalMemMB) * 1024 * 1024)
	}
	hostGate := sandbox.NewExecGate(*maxActiveExec)
	hostBgGate := sandbox.NewBgGate(*maxActiveBg)
	defaultQuota := sandbox.QuotaSpec{
		MemoryMaxBytes:  (*roomMemMB) * 1024 * 1024,
		CPUQuotaPercent: *roomCPUQuota,
		TasksMax:        *roomTasksMax,
	}.Normalize(sandbox.DefaultQuotaSpec())

	allRoMounts := append([]string{}, roMounts...)
	allRoMounts = append(allRoMounts, splitPathList(os.Getenv("KEEL_SANDBOX_RO_MOUNTS"))...)

	allEgressDomains := append([]string{}, egressDomains...)
	allEgressDomains = append(allEgressDomains, splitCSV(os.Getenv("KEEL_SANDBOX_EGRESS_ALLOW_DOMAINS"))...)

	sb, err := sandbox.Open(sandbox.CreateOptions{
		RoomID:             "default",
		WorkspaceRoot:      ws,
		VaultDir:           absVaultDir,
		Mode:               mode,
		Paths:              pathPolicy,
		ReadOnlyMounts:     allRoMounts,
		DenyReadPaths:      []string{absRoomsRoot, absVaultDir},
		EgressAllowDomains: allEgressDomains,
		Quota:              defaultQuota,
		Cgroup:             cgroupRunner,
		MaxRoomFg:          *roomFgConc,
		MaxRoomBg:          *maxBgPerRoom,
		HostGate:           hostGate,
		HostBgGate:         hostBgGate,
		AllowFallback:      *allowFallback,
		Approve:            approve,
	})
	if err != nil {
		log.Fatalf("open sandbox: %v", err)
	}
	sb.Runtime = *runtimeMode
	sb.Version = version
	sb.MultiRoomEnabled = true

	roomMgr, err := sandbox.NewRoomManager(sandbox.RoomManagerConfig{
		RoomsRoot:          absRoomsRoot,
		MaxRooms:           *maxRooms,
		DefaultTTL:         *roomTTL,
		DefaultIdleTimeout: *roomIdle,
		Runtime:            *runtimeMode,
		Version:            version,
		DefaultMode:        mode,
		DefaultPaths:       pathPolicy,
		ReadOnlyMounts:     allRoMounts,
		DenyReadPaths:      []string{ws, absVaultDir},
		EgressAllowDomains: allEgressDomains,
		DefaultQuota:       defaultQuota,
		Cgroup:             cgroupRunner,
		MaxRoomFg:          *roomFgConc,
		MaxRoomBg:          *maxBgPerRoom,
		HostGate:           hostGate,
		HostBgGate:         hostBgGate,
		AllowFallback:      *allowFallback,
		Approve:            approve,
	})
	if err != nil {
		sb.Kill()
		log.Fatalf("open room manager: %v", err)
	}

	apiKey := strings.TrimSpace(os.Getenv("KEEL_SANDBOX_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("AGENTOS_SANDBOX_API_KEY"))
	}

	allow := append([]string{}, skillPrefixes...)
	allow = append(allow, splitCSV(os.Getenv("KEEL_SANDBOX_SKILL_ALLOW_PREFIXES"))...)

	srv := server.New(server.Config{
		Addr:               *addr,
		APIKey:             apiKey,
		Sandbox:            sb,
		Rooms:              roomMgr,
		SkillAllowPrefixes: allow,
	})

	approveMode := "auto"
	if *approveWebhook != "" {
		approveMode = "webhook"
	} else if !*autoApprove {
		approveMode = "deny-all"
	}

	log.Printf("keel-sandbox %s listening on %s (runtime=%s sandbox-mode=%s paths=%s workspace=%s roomsRoot=%s maxRooms=%d maxActiveExec=%d cgroup=%s confine=%s roMounts=%d egressAllow=%d auth=%v approve=%s)",
		version, *addr, *runtimeMode, mode, pathPolicy, ws, absRoomsRoot, *maxRooms, *maxActiveExec,
		cgroupRunner.Mode(),
		sandbox.ConfineLabelFor(sb.ActiveBackend(), *allowFallback, *runtimeMode),
		len(sb.ReadOnlyMounts), len(sb.EgressAllowDomains), apiKey != "", approveMode)

	httpSrv := srv.NewHTTPServer()
	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()

	go func() {
		<-sigCtx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	err = httpSrv.ListenAndServe()
	roomMgr.Close()
	sb.Kill()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func validateDisjointRoots(ws, roomsRoot string) error {
	sep := string(os.PathSeparator)
	if ws == roomsRoot {
		return fmt.Errorf("--workspace 与 --rooms-root 不能为同一目录 (%s)", ws)
	}
	if strings.HasPrefix(roomsRoot, strings.TrimSuffix(ws, sep)+sep) {
		return fmt.Errorf("--rooms-root (%s) 不能位于 --workspace (%s) 内部，否则默认房间可读取多租户工作区", roomsRoot, ws)
	}
	if strings.HasPrefix(ws, strings.TrimSuffix(roomsRoot, sep)+sep) {
		return fmt.Errorf("--workspace (%s) 不能位于 --rooms-root (%s) 内部", ws, roomsRoot)
	}
	return nil
}

func isInsideContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

func splitCSV(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitPathList(raw string) []string {
	var out []string
	for _, chunk := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == filepath.ListSeparator
	}) {
		if chunk = strings.TrimSpace(chunk); chunk != "" {
			out = append(out, chunk)
		}
	}
	return out
}

func buildApprover(autoApprove bool, webhook string) (sandbox.Approver, error) {
	if webhook != "" {
		return sandbox.WebhookApprover(webhook, 30*time.Second, nil), nil
	}
	if autoApprove {
		return nil, nil
	}
	return sandbox.DenyAllApprover, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func flagPassed(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}
