package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenAndFiles(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	if err := sb.Files.Write("hello.txt", "hello world", ""); err != nil {
		t.Fatal(err)
	}
	got, err := sb.Files.Read("hello.txt", "")
	if err != nil || got != "hello world" {
		t.Fatalf("read: %q %v", got, err)
	}
	res, err := sb.Files.Replace("hello.txt", "world", "keel", FileReplaceOptions{})
	if err != nil || res.Matches != 1 {
		t.Fatalf("replace: %+v %v", res, err)
	}
	entries, err := sb.Files.List(".", "")
	if err != nil || len(entries) < 1 {
		t.Fatalf("list: %v %v", entries, err)
	}
}

func TestReadOnlyRejectsWrite(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		Mode:          ModeReadOnly,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	if err := sb.Files.Write("x.txt", "no", ""); err == nil {
		t.Fatal("expected write rejection")
	}
}

func TestWorkspacePathEscape(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	if _, err := sb.Files.Read("../outside", ""); err == nil {
		t.Fatal("expected path escape error")
	}
}

func TestCommandsRun(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	res, err := sb.Commands.Run(context.Background(), "echo hi && pwd", CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "hi") {
		t.Fatalf("unexpected: %+v", res)
	}
}

func TestSessionShell(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	idle := 0
	created, err := sb.Shells.Create(context.Background(), ShellCreateOptions{
		Init:          "export FOO=bar",
		IdleTimeoutMs: &idle,
		Export:        map[string]string{"HELLO": "world"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ShellID == "" || created.Status != ShellActive {
		t.Fatalf("create: %+v", created)
	}
	meta := filepath.Join(dir, ShellsMetaDir, created.ShellID+".json")
	if _, err := os.Stat(meta); err != nil {
		t.Fatalf("meta missing: %v", err)
	}

	res, err := sb.Commands.Run(context.Background(), "echo $HELLO; echo $FOO; pwd", CommandRunOptions{
		ShellID: created.ShellID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("run exit %d stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "world") {
		t.Fatalf("missing export HELLO in %q", res.Stdout)
	}
	if res.ShellID != created.ShellID {
		t.Fatalf("shellId mismatch")
	}

	// cwd persistence
	_, err = sb.Commands.Run(context.Background(), "mkdir -p sub && cd sub", CommandRunOptions{ShellID: created.ShellID})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := sb.Commands.Run(context.Background(), "pwd", CommandRunOptions{ShellID: created.ShellID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res2.Stdout, "sub") {
		t.Fatalf("cwd not persisted: %q", res2.Stdout)
	}

	list, err := sb.Shells.List()
	if err != nil || len(list) < 1 {
		t.Fatalf("list: %v %v", list, err)
	}
}

func TestInfoRuntimes(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	sb.Version = "test"
	sb.Runtime = "local"
	info := sb.Info()
	if info.Mode != ModeWorkspaceWrite || info.Paths != PathsWorkspace {
		t.Fatalf("info: %+v", info)
	}
	if info.PythonRuntimes == nil {
		t.Fatal("pythonRuntimes nil")
	}
}

func TestClip(t *testing.T) {
	s, trunc := Clip(strings.Repeat("a", 10), 5)
	if !trunc || len(s) != 5 {
		t.Fatalf("%q trunc=%v", s, trunc)
	}
}

func TestIdleTimeout(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	idle := 200
	created, err := sb.Shells.Create(context.Background(), ShellCreateOptions{IdleTimeoutMs: &idle})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := sb.Shells.List()
		for _, item := range list {
			if item.ShellID == created.ShellID && item.Status == ShellDead {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("shell did not idle-timeout")
}

func TestFilesWithShellCwd(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	idle := 0
	created, err := sb.Shells.Create(context.Background(), ShellCreateOptions{
		IdleTimeoutMs: &idle,
		Init:          "mkdir -p nested && cd nested",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Files.Write("from-shell.txt", "via-cwd", created.ShellID); err != nil {
		t.Fatal(err)
	}
	// Relative path should land under nested/
	target := filepath.Join(dir, "nested", "from-shell.txt")
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "via-cwd" {
		t.Fatalf("expected nested write: %v %q", err, b)
	}
	got, err := sb.Files.Read("from-shell.txt", created.ShellID)
	if err != nil || got != "via-cwd" {
		t.Fatalf("read via shell: %q %v", got, err)
	}
	entries, err := sb.Files.List(".", created.ShellID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Name == "from-shell.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("list missing file: %+v", entries)
	}
}

func TestApproveDeny(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: dir,
		AllowFallback: true,
		Approve:       DenyAllApprover,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()
	if err := sb.Files.Write("x.txt", "no", ""); err == nil {
		t.Fatal("expected approval denial")
	} else if _, ok := err.(*ApprovalDenied); !ok {
		t.Fatalf("want ApprovalDenied got %T %v", err, err)
	}
	if _, err := sb.Commands.Run(context.Background(), "echo hi", CommandRunOptions{}); err == nil {
		t.Fatal("expected run denial")
	}
}
