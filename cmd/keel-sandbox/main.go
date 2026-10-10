package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/starcloud530/keel-sandbox/internal/sandbox"
	"github.com/starcloud530/keel-sandbox/internal/server"
)

const version = "0.2.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	switch os.Args[1] {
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
  --runtime          local | docker（部署形态；docker 镜像内默认 docker）
  --sandbox-mode     read-only | workspace-write | danger-full-access（默认 workspace-write）
  --paths            workspace | all（默认 workspace）
  --workspace        工作区根目录（默认当前目录；Docker 内为 /workspace）
  --addr             监听地址（默认 :8787）
  --allow-fallback   无 bubblewrap/seatbelt 时允许裸跑（Docker 推荐开启）

Env:
  KEEL_SANDBOX_API_KEY   可选；设置后所有路由（含 /info）需 Bearer 或 X-Api-Key
  KEEL_SANDBOX_MODE      同 --runtime（兼容旧环境变量）
  AGENTOS_SANDBOX_API_KEY  若 KEEL_ 未设则回退读此变量（与 TS Keel 对齐）

Examples:
  keel-sandbox serve --runtime local --workspace /tmp/ws --allow-fallback
  docker compose up --build

说明：TypeScript Keel 仓库仍保留 HTTP 客户端与工具导出；本仓库是运行时服务。
`)
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	runtimeMode := fs.String("runtime", envOr("KEEL_SANDBOX_MODE", "local"), "local | docker")
	sandboxMode := fs.String("sandbox-mode", "workspace-write", "read-only | workspace-write | danger-full-access")
	paths := fs.String("paths", "workspace", "workspace | all")
	workspace := fs.String("workspace", ".", "workspace root")
	addr := fs.String("addr", ":8787", "listen address")
	allowFallback := fs.Bool("allow-fallback", false, "allow bare process when bwrap unavailable")
	_ = fs.Parse(args)

	// Docker image sets KEEL_SANDBOX_MODE=docker and typically wants fallback.
	if *runtimeMode == "docker" && !flagPassed(fs, "allow-fallback") {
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

	sb, err := sandbox.Open(sandbox.CreateOptions{
		WorkspaceRoot: ws,
		Mode:          mode,
		Paths:         pathPolicy,
		AllowFallback: *allowFallback,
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

	srv := server.New(server.Config{
		Addr:    *addr,
		APIKey:  apiKey,
		Sandbox: sb,
	})

	log.Printf("keel-sandbox %s listening on %s (runtime=%s sandbox-mode=%s paths=%s workspace=%s confine=%s auth=%v)",
		version, *addr, *runtimeMode, mode, pathPolicy, ws, sandbox.ConfineLabel(*allowFallback, *runtimeMode), apiKey != "")
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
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
