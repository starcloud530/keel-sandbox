package sandbox

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == NetnsBridgeSubcommand {
		os.Exit(RunNetnsBridge(os.Args[2:]))
	}
	RegisterSelfAsBridgeBin()
	os.Exit(m.Run())
}

func TestHostSecretEnvNotLeakedIntoChild(t *testing.T) {
	t.Setenv("KEEL_SANDBOX_API_KEY", "master-keel-secret-do-not-leak")
	t.Setenv("AGENTOS_SANDBOX_API_KEY", "master-agentos-secret-do-not-leak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-ambient-secret-do-not-leak")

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

	assertClean := func(label, out string) {
		t.Helper()
		for _, secret := range []string{
			"master-keel-secret-do-not-leak",
			"master-agentos-secret-do-not-leak",
			"aws-ambient-secret-do-not-leak",
			"KEEL_SANDBOX_API_KEY=",
			"AGENTOS_SANDBOX_API_KEY=",
			"AWS_SECRET_ACCESS_KEY=",
		} {
			if strings.Contains(out, secret) {
				t.Fatalf("%s leaked host secret %q in env output:\n%s", label, secret, out)
			}
		}
	}

	// 1. One-shot command
	shot, err := sb.Commands.Run(context.Background(), "env", CommandRunOptions{})
	if err != nil || shot.ExitCode != 0 {
		t.Fatalf("one-shot env failed: %+v %v", shot, err)
	}
	assertClean("one-shot", shot.Stdout)
	if !strings.Contains(shot.Stdout, "HOME="+sb.WorkspaceRoot) {
		t.Fatalf("expected HOME=%s in child env, got:\n%s", sb.WorkspaceRoot, shot.Stdout)
	}

	// 2. Persistent shell
	idle := 0
	sh, err := sb.Shells.Create(context.Background(), ShellCreateOptions{IdleTimeoutMs: &idle})
	if err != nil {
		t.Fatal(err)
	}
	inShell, err := sb.Commands.Run(context.Background(), "env", CommandRunOptions{ShellID: sh.ShellID})
	if err != nil || inShell.ExitCode != 0 {
		t.Fatalf("shell env failed: %+v %v", inShell, err)
	}
	assertClean("shell", inShell.Stdout)

	// 3. Background job
	job, err := sb.Commands.Start(context.Background(), "env", CommandStartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	<-job.waitDone()
	assertClean("job", job.ReadOutput())
}

func TestFailClosedWhenBackendUnavailable(t *testing.T) {
	detectOnce.Do(func() {})
	prev := cached
	cached = BackendNone
	defer func() { cached = prev }()

	if err := RequireConfine(ModeWorkspaceWrite, false); err == nil {
		t.Fatal("expected RequireConfine to fail-closed when backend is none and allowFallback=false")
	}
	_, err := NewConfiner(ConfineSpec{
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		WorkspaceRoot: t.TempDir(),
	}, false)
	if err == nil {
		t.Fatal("expected NewConfiner to fail-closed when backend is none and allowFallback=false")
	}
}

func TestBwrapWhitelistArgsAndReadOnlyMounts(t *testing.T) {
	ws := CanonicalPath(t.TempDir())
	extraToolDir := CanonicalPath(t.TempDir())

	// Create a fake conda env under extraToolDir to verify DiscoverPythonRuntimes integration.
	fakePy := filepath.Join(extraToolDir, "envs", "quant", "bin", "python")
	if err := os.MkdirAll(filepath.Dir(fakePy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakePy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	basePy := filepath.Join(extraToolDir, "bin", "python")
	if err := os.MkdirAll(filepath.Dir(basePy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(basePy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := NormalizeReadOnlyMounts([]string{"/"}); err == nil {
		t.Fatal("expected root / read-only mount to be rejected")
	}
	if _, err := NormalizeReadOnlyMounts([]string{"relative/path"}); err == nil {
		t.Fatal("expected relative read-only mount to be rejected")
	}
	mounts, err := NormalizeReadOnlyMounts([]string{extraToolDir, extraToolDir})
	if err != nil || len(mounts) != 1 || mounts[0] != extraToolDir {
		t.Fatalf("NormalizeReadOnlyMounts: %v %v", mounts, err)
	}

	spec := ConfineSpec{
		Mode:           ModeWorkspaceWrite,
		Paths:          PathsWorkspace,
		WorkspaceRoot:  ws,
		ReadOnlyMounts: mounts,
		ProxyUnixSock:  "/tmp/fake-egress.sock",
		BridgeBin:      "/usr/local/bin/keel-sandbox",
	}
	args := bwrapArgs(spec)

	// Must NEVER contain "--ro-bind / /" or "--bind / /".
	for i := 0; i+2 < len(args); i++ {
		if (args[i] == "--ro-bind" || args[i] == "--bind") && args[i+1] == "/" && args[i+2] == "/" {
			t.Fatalf("bwrapArgs still exposes whole root filesystem: %v", args)
		}
	}

	joined := strings.Join(args, " ")
	for _, must := range []string{
		"--unshare-pid",
		"--unshare-net",
		"--die-with-parent",
		"--ro-bind " + extraToolDir + " " + extraToolDir,
		"--bind " + ws + " " + ws,
		"--bind /tmp/fake-egress.sock " + innerEgressSock,
	} {
		if !strings.Contains(joined, must) {
			t.Fatalf("bwrapArgs missing %q in:\n%s", must, joined)
		}
	}

	runtimes := DiscoverPythonRuntimes(ws, mounts...)
	if DefaultPython(runtimes) != fakePy {
		t.Fatalf("expected DefaultPython=%s from ReadOnlyMounts, got %q (all=%+v)", fakePy, DefaultPython(runtimes), runtimes)
	}
}

func TestRealConfinementBlocksOutsideWriteAndDirectNetwork(t *testing.T) {
	fakeHostHome := CanonicalPath(t.TempDir())
	fakeSSHKey := filepath.Join(fakeHostHome, ".ssh", "id_rsa")
	if err := os.MkdirAll(filepath.Dir(fakeSSHKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeSSHKey, []byte("PRIVATE_SSH_KEY_MATERIAL"), 0o600); err != nil {
		t.Fatal(err)
	}
	prevHome := hostHome
	hostHome = fakeHostHome
	defer func() { hostHome = prevHome }()

	outsideDir := CanonicalPath(t.TempDir())
	outsideTarget := filepath.Join(outsideDir, "should_not_exist.txt")

	var secretHits atomic.Int32
	secretHostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secretHits.Add(1)
		_, _ = w.Write([]byte("HOST_INTERNAL_SERVICE"))
	}))
	defer secretHostSrv.Close()

	ws := t.TempDir()
	sb, err := Open(CreateOptions{
		WorkspaceRoot: ws,
		Mode:          ModeWorkspaceWrite,
		Paths:         PathsWorkspace,
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	if sb.ActiveBackend() == BackendNone {
		t.Skip("OS confinement backend (bwrap/seatbelt) not available on this runner; skipping live kernel enforcement check")
	}

	// 1. Attempt to read host sensitive ~/.ssh/id_rsa must be blocked by OS confinement.
	resReadSSH, err := sb.Commands.Run(context.Background(), "cat "+shellQuote(fakeSSHKey), CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resReadSSH.ExitCode == 0 || strings.Contains(resReadSSH.Stdout, "PRIVATE_SSH_KEY_MATERIAL") {
		t.Fatalf("expected ~/.ssh/id_rsa read to be blocked under %s, got exit=%d out=%q",
			sb.ActiveBackend(), resReadSSH.ExitCode, resReadSSH.Stdout)
	}

	// 2. Attempt to write outside workspace must be blocked by OS confinement.
	res, err := sb.Commands.Run(context.Background(), "echo pwn > "+shellQuote(outsideTarget), CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("expected outside write to fail under %s, but exitCode=0", sb.ActiveBackend())
	}
	if _, statErr := os.Stat(outsideTarget); !os.IsNotExist(statErr) {
		t.Fatalf("outside file was created despite %s confinement!", sb.ActiveBackend())
	}

	// 2. Attempt to bypass HTTP_PROXY and connect directly to host loopback service must fail in kernel.
	directCmd := "python3 -c 'import urllib.request; opener = urllib.request.build_opener(urllib.request.ProxyHandler({})); print(opener.open(\"" + secretHostSrv.URL + "\", timeout=2).read())'"
	resDirect, err := sb.Commands.Run(context.Background(), directCmd, CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resDirect.ExitCode == 0 || secretHits.Load() > 0 {
		t.Fatalf("direct loopback bypass succeeded under %s! hits=%d out=%s err=%s",
			sb.ActiveBackend(), secretHits.Load(), resDirect.Stdout, resDirect.Stderr)
	}

	// 3. Attempt via default HTTP_PROXY to hit host loopback service must also be blocked (403 Forbidden).
	viaProxyCmd := "python3 -c 'import urllib.request; print(urllib.request.urlopen(\"" + secretHostSrv.URL + "\", timeout=2).read())'"
	resProxy, err := sb.Commands.Run(context.Background(), viaProxyCmd, CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if resProxy.ExitCode == 0 || secretHits.Load() > 0 {
		t.Fatalf("proxy loopback SSRF succeeded! hits=%d out=%s err=%s",
			secretHits.Load(), resProxy.Stdout, resProxy.Stderr)
	}
}

func TestTimeoutKillsGrandchildHoldingStdout(t *testing.T) {
	sb, err := Open(CreateOptions{
		WorkspaceRoot: t.TempDir(),
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	timeoutMs := 250
	start := time.Now()
	res, err := sb.Commands.Run(context.Background(), "(sleep 30) & echo started; wait", CommandRunOptions{
		TimeoutMs: &timeoutMs,
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if res.Signal != "timeout" {
		t.Fatalf("expected timeout signal, got %+v", res)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("timeout hung waiting for grandchild stdout pipe: %v", elapsed)
	}
}

func TestSoftIdleWaitsForActiveShellCommand(t *testing.T) {
	sb, err := Open(CreateOptions{
		WorkspaceRoot: t.TempDir(),
		AllowFallback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	idleMs := 150
	created, err := sb.Shells.Create(context.Background(), ShellCreateOptions{
		IdleTimeoutMs: &idleMs,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Command runs longer (350ms) than idleTimeoutMs (150ms); soft idle must wait until completion.
	res, err := sb.Commands.Run(context.Background(), "sleep 0.35 && echo completed-ok", CommandRunOptions{
		ShellID: created.ShellID,
	})
	if err != nil {
		t.Fatalf("active shell command was killed by idle timer: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "completed-ok") {
		t.Fatalf("unexpected active command result: %+v", res)
	}

	// After command finishes, shell should softly expire once idle window elapses.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := sb.Shells.List()
		for _, item := range list {
			if item.ShellID == created.ShellID && item.Status == ShellDead {
				return
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatal("shell did not idle-expire after active command completed")
}
