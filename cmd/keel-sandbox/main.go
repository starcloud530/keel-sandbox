package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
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
  --workspace            工作区根目录（默认当前目录；Docker 内为 /workspace）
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
  KEEL_SANDBOX_RO_MOUNTS             冒号或逗号分隔的额外宿主机只读挂载路径
  KEEL_SANDBOX_EGRESS_ALLOW_DOMAINS  逗号分隔的出网域名白名单
  KEEL_SANDBOX_SKILL_ALLOW_PREFIXES  逗号分隔白名单（与 --skill-allow-prefix 合并）
  KEEL_SANDBOX_AUTO_APPROVE          true|false（默认 true）
  KEEL_SANDBOX_APPROVE_WEBHOOK       审批回调 URL

Examples:
  keel-sandbox serve --runtime local --workspace /var/lib/keel-sandbox/default --ro-mount /home/opc/miniforge3
  keel-sandbox serve --skill-allow-prefix /opt/skills --egress-allow-domain github.com
  docker compose up --build

说明：TypeScript Keel 仍保留 HTTP 客户端与工具导出；本仓库是运行时服务。
`)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	runtimeMode := fs.String("runtime", envOr("KEEL_SANDBOX_MODE", "local"), "local | docker")
	sandboxMode := fs.String("sandbox-mode", "workspace-write", "read-only | workspace-write | danger-full-access")
	paths := fs.String("paths", "workspace", "workspace | all")
	workspace := fs.String("workspace", ".", "workspace root")
	addr := fs.String("addr", ":8787", "listen address")
	allowFallback := fs.Bool("allow-fallback", false, "allow bare process when OS confinement unavailable")
	autoApprove := fs.Bool("auto-approve", envBool("KEEL_SANDBOX_AUTO_APPROVE", true), "auto-approve sandbox ops (HTTP default)")
	approveWebhook := fs.String("approve-webhook", strings.TrimSpace(os.Getenv("KEEL_SANDBOX_APPROVE_WEBHOOK")), "approval webhook URL")
	var skillPrefixes multiFlag
	var roMounts multiFlag
	var egressDomains multiFlag
	fs.Var(&skillPrefixes, "skill-allow-prefix", "allow prefix for skill URL fetch (repeatable)")
	fs.Var(&roMounts, "ro-mount", "additional read-only mount path inside sandbox (repeatable)")
	fs.Var(&egressDomains, "egress-allow-domain", "allowed outbound domain via egress proxy (repeatable)")
	_ = fs.Parse(args)

	// Fail-Closed: only auto-enable fallback for --runtime docker when genuinely running inside a container.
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

	allRoMounts := append([]string{}, roMounts...)
	allRoMounts = append(allRoMounts, splitPathList(os.Getenv("KEEL_SANDBOX_RO_MOUNTS"))...)

	allEgressDomains := append([]string{}, egressDomains...)
	allEgressDomains = append(allEgressDomains, splitCSV(os.Getenv("KEEL_SANDBOX_EGRESS_ALLOW_DOMAINS"))...)

	sb, err := sandbox.Open(sandbox.CreateOptions{
		WorkspaceRoot:      ws,
		Mode:               mode,
		Paths:              pathPolicy,
		ReadOnlyMounts:     allRoMounts,
		EgressAllowDomains: allEgressDomains,
		AllowFallback:      *allowFallback,
		Approve:            approve,
	})
	if err != nil {
		log.Fatalf("open sandbox: %v", err)
	}
	sb.Runtime = *runtimeMode
	sb.Version = version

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
		SkillAllowPrefixes: allow,
	})

	approveMode := "auto"
	if *approveWebhook != "" {
		approveMode = "webhook"
	} else if !*autoApprove {
		approveMode = "deny-all"
	}

	log.Printf("keel-sandbox %s listening on %s (runtime=%s sandbox-mode=%s paths=%s workspace=%s confine=%s roMounts=%d egressAllow=%d auth=%v approve=%s skillPrefixes=%d)",
		version, *addr, *runtimeMode, mode, pathPolicy, ws,
		sandbox.ConfineLabelFor(sb.ActiveBackend(), *allowFallback, *runtimeMode),
		len(sb.ReadOnlyMounts), len(sb.EgressAllowDomains), apiKey != "", approveMode, len(allow))
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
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
		return nil, nil // nil Approver = auto-approve
	}
	return sandbox.DenyAllApprover, nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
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
