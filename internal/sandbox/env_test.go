package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvStoreRoundTripAndRestart(t *testing.T) {
	dir := t.TempDir()
	vaultDir := t.TempDir()

	// Seed a legacy in-workspace .agentos/env.json and verify automatic migration + removal.
	legacyFile := filepath.Join(dir, filepath.FromSlash(EnvStoreFile))
	if err := os.MkdirAll(filepath.Dir(legacyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyFile, []byte(`{"vars":{"LEGACY":"migrated"},"secrets":["LEGACY"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	sb, err := Open(CreateOptions{WorkspaceRoot: dir, VaultDir: vaultDir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyFile); !os.IsNotExist(err) {
		t.Fatal("expected legacy in-workspace .agentos/env.json to be removed upon migration")
	}

	view, err := sb.Env.Upsert(map[string]string{"FOO": "1", "BAR": "2"}, []string{"BAR"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if view.Vars["FOO"] != "1" || view.Vars["BAR"] != EnvRedacted || view.Vars["LEGACY"] != EnvRedacted {
		t.Fatalf("redacted view: %+v", view)
	}
	if len(view.Secrets) != 2 || view.Secrets[0] != "BAR" || view.Secrets[1] != "LEGACY" {
		t.Fatalf("secrets: %+v", view.Secrets)
	}

	// Secret file lives strictly inside the out-of-sandbox vaultDir (mode 0600), NEVER inside workspace dir.
	if _, err := os.Stat(legacyFile); !os.IsNotExist(err) {
		t.Fatal("SECURITY FAILURE: env.json reappeared inside workspace")
	}
	vaultEnvFile := filepath.Join(vaultDir, "env.json")
	raw, err := os.ReadFile(vaultEnvFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"BAR": "2"`) {
		t.Fatalf("plaintext missing in host vault: %s", raw)
	}
	fi, err := os.Stat(vaultEnvFile)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", fi.Mode().Perm())
	}

	// Merge keeps FOO, adds BAZ, and can flip an existing key to secret without a new value.
	view, err = sb.Env.Upsert(map[string]string{"BAZ": "3"}, []string{"FOO"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if view.Vars["FOO"] != EnvRedacted || view.Vars["BAR"] != EnvRedacted || view.Vars["BAZ"] != "3" {
		t.Fatalf("merge: %+v", view)
	}

	got, err := sb.Env.Set("FOO", "one", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Key != "FOO" || got.Secret {
		t.Fatalf("set: %+v", got)
	}
	if err := sb.Env.Delete("BAZ"); err != nil {
		t.Fatal(err)
	}
	if err := sb.Env.Delete("BAZ"); err == nil {
		t.Fatal("expected missing key")
	} else if _, ok := err.(*EnvNotFoundError); !ok {
		t.Fatalf("want EnvNotFoundError got %T", err)
	}
	if _, err := sb.Env.Set("bad-key", "x", false); err == nil {
		t.Fatal("expected invalid key")
	}
	if _, err := sb.Env.Upsert(nil, []string{"NOPE"}, true); err == nil {
		t.Fatal("expected unknown secret key")
	}

	sb.Kill()

	sb2, err := Open(CreateOptions{WorkspaceRoot: dir, VaultDir: vaultDir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb2.Kill()
	again, err := sb2.Env.Get()
	if err != nil {
		t.Fatal(err)
	}
	if again.Vars["FOO"] != "one" || again.Vars["BAR"] != EnvRedacted {
		t.Fatalf("restart: %+v", again)
	}
	if _, ok := again.Vars["BAZ"]; ok {
		t.Fatal("deleted key survived restart")
	}
	info := sb2.Info()
	if !info.Capabilities.EnvStore || info.EnvKeyCount != 3 {
		t.Fatalf("info: %+v", info)
	}
}

func TestRoomEnvInjectAndOverride(t *testing.T) {
	dir := t.TempDir()
	sb, err := Open(CreateOptions{WorkspaceRoot: dir, AllowFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Kill()

	if _, err := sb.Env.Upsert(map[string]string{"FOO": "room", "BAR": "from-room"}, nil, false); err != nil {
		t.Fatal(err)
	}
	idle := 0
	created, err := sb.Shells.Create(context.Background(), ShellCreateOptions{
		IdleTimeoutMs: &idle,
		Export:        map[string]string{"FOO": "shell"},
		Init:          `printf 'init:%s\n' "$BAR"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(created.Logs, "init:from-room") {
		t.Fatalf("init did not see room env: %q", created.Logs)
	}

	res, err := sb.Commands.Run(context.Background(), `printf 'FOO:%s\nBAR:%s\n' "$FOO" "$BAR"`, CommandRunOptions{
		ShellID: created.ShellID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "FOO:shell\n") || !strings.Contains(res.Stdout, "BAR:from-room\n") {
		t.Fatalf("shell env: %+v", res)
	}

	if _, err := sb.Env.Set("LATER", "1", true); err != nil {
		t.Fatal(err)
	}
	res, err = sb.Commands.Run(context.Background(), `if [ -n "${LATER+x}" ]; then printf 'set:%s\n' "$LATER"; else printf 'unset\n'; fi`, CommandRunOptions{
		ShellID: created.ShellID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "unset") {
		t.Fatalf("running shell picked up room env: %q", res.Stdout)
	}

	one, err := sb.Commands.Run(context.Background(), `printf 'FOO:%s\nLATER:%s\n' "$FOO" "$LATER"`, CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if one.ExitCode != 0 || !strings.Contains(one.Stdout, "FOO:room\n") || !strings.Contains(one.Stdout, "LATER:1\n") {
		t.Fatalf("one-shot: %+v", one)
	}

	if err := sb.Env.Delete("BAR"); err != nil {
		t.Fatal(err)
	}
	gone, err := sb.Commands.Run(context.Background(), `if [ -n "${BAR+x}" ]; then printf 'set'; else printf 'unset'; fi`, CommandRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gone.Stdout, "unset") {
		t.Fatalf("deleted key still visible: %q", gone.Stdout)
	}
}
