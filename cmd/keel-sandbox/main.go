package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/starcloud530/keel-sandbox/internal/local"
	"github.com/starcloud530/keel-sandbox/internal/server"
)

const version = "0.1.0"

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
	fmt.Fprintf(os.Stderr, `keel-sandbox — Keel-compatible agent sandbox HTTP server

Usage:
  keel-sandbox serve --mode local|docker --workspace DIR --addr :8787
  keel-sandbox version

Flags (serve):
  --mode       Runtime mode: local (host exec) or docker (same binary in container)
  --workspace  Workspace root directory (default: current directory)
  --addr       Listen address (default: :8787)

Env:
  KEEL_SANDBOX_API_KEY  If set, require Authorization: Bearer <key> or X-Api-Key

Examples:
  keel-sandbox serve --mode local --workspace /tmp/ws --addr :8787
  KEEL_SANDBOX_API_KEY=secret keel-sandbox serve --mode local --workspace .

Docker (recommended for Personal Agent):
  docker compose up --build
`)
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	mode := fs.String("mode", "local", "runtime mode: local | docker")
	workspace := fs.String("workspace", ".", "workspace root directory")
	addr := fs.String("addr", ":8787", "listen address")
	_ = fs.Parse(args)

	ws, err := filepath.Abs(*workspace)
	if err != nil {
		log.Fatalf("workspace: %v", err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		log.Fatalf("workspace mkdir: %v", err)
	}
	info, err := os.Stat(ws)
	if err != nil || !info.IsDir() {
		log.Fatalf("workspace must be a directory: %s", ws)
	}

	switch *mode {
	case "local", "docker":
		// docker mode uses the same binary; container isolation is via Dockerfile/compose
	default:
		log.Fatalf("unsupported mode %q (use local or docker)", *mode)
	}

	apiKey := os.Getenv("KEEL_SANDBOX_API_KEY")
	runner := local.NewRunner(ws)
	srv := server.New(server.Config{
		Mode:          *mode,
		WorkspaceRoot: ws,
		Addr:          *addr,
		APIKey:        apiKey,
		Version:       version,
		Runner:        runner,
	})

	log.Printf("keel-sandbox %s listening on %s (mode=%s workspace=%s auth=%v)",
		version, *addr, *mode, ws, apiKey != "")
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
