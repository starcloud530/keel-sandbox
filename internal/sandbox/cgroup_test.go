package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRoomSliceHierarchyAndBuildSystemdRunArgs(t *testing.T) {
	slice := RoomSliceName("room-abc-123")
	if slice != "keel_sandbox-r_room_abc_123.slice" {
		t.Fatalf("unexpected RoomSliceName: %q", slice)
	}
	// systemd.slice(5): child of keel_sandbox.slice MUST contain exactly one '-' separator.
	if strings.Count(slice, "-") != 1 {
		t.Fatalf("RoomSliceName %q must contain exactly 1 dash for systemd slice hierarchy", slice)
	}

	quota := QuotaSpec{
		MemoryMaxBytes:  512 * 1024 * 1024,
		CPUQuotaPercent: 100,
		TasksMax:        128,
	}
	got := BuildSystemdRunArgs(CgroupModeSystemdUser, slice, "keel_exec_roomabc123_1", quota, []string{"/usr/bin/bwrap", "--unshare-pid", "/bin/true"})
	want := []string{
		"--user",
		"--scope",
		"--quiet",
		"--collect",
		"--slice=keel_sandbox-r_room_abc_123.slice",
		"--unit=keel_exec_roomabc123_1",
		"-p", "MemoryMax=536870912",
		"-p", "MemorySwapMax=0",
		"-p", "CPUQuota=100%",
		"-p", "TasksMax=128",
		"--",
		"/usr/bin/bwrap", "--unshare-pid", "/bin/true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildSystemdRunArgs mismatch:\ngot:  %v\nwant: %v", got, want)
	}

	runner := NewStaticCgroupRunner(CgroupModeSystemdSystem, "/usr/bin/systemd-run", "/usr/bin/systemctl")
	if !runner.Available() {
		t.Fatal("expected static runner to be available")
	}
	w1 := runner.Wrap("room-42", quota, []string{"/bin/echo", "hi"})
	w2 := runner.Wrap("room-42", quota, []string{"/bin/echo", "hi"})
	if w1[0] != "/usr/bin/systemd-run" {
		t.Fatalf("unexpected binary %q", w1[0])
	}
	if reflect.DeepEqual(w1, w2) {
		t.Fatalf("expected distinct transient scope unit names across invocations, got %v", w1)
	}
	joined := strings.Join(w1, " ")
	if strings.Contains(joined, "--user") {
		t.Fatalf("system mode should not pass --user: %s", joined)
	}
	if !strings.Contains(joined, "--slice=keel_sandbox-r_room_42.slice") {
		t.Fatalf("expected shared room slice flag in %s", joined)
	}
}

func TestSystemdUserLaunchKeepsHostBusOutOfSandbox(t *testing.T) {
	const (
		hostRuntime = "/run/user/1000"
		hostBus     = "unix:path=/run/user/1000/bus"
		roomRuntime = "/tmp/room-runtime"
		roomBus     = "unix:path=/tmp/evil-bus"
		apiKey      = "host-bus-secret-should-not-leak"
	)
	t.Setenv("XDG_RUNTIME_DIR", hostRuntime)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", hostBus)
	t.Setenv("KEEL_SANDBOX_API_KEY", apiKey)

	runner := NewStaticCgroupRunner(CgroupModeSystemdUser, "/usr/bin/systemd-run", "/nonexistent/systemctl")
	quota := DefaultQuotaSpec()
	payload := []string{"/usr/bin/bwrap", "--unshare-net", "--", "/bin/bash", "-lc", "uname -a"}
	argv := runner.Wrap("default", quota, payload)

	child := []string{"PATH=/usr/bin", "LANG=C", "HOME=/workspace", "TMPDIR=/tmp", "FOO=bar"}
	sealed, outer, ok := isolateSystemdUserScope(argv, child)
	if !ok {
		t.Fatal("expected systemd-user argv to be isolated")
	}
	assertHostBusOnLauncher(t, outer, child, hostRuntime, hostBus)
	if joined := strings.Join(outer, "\n"); strings.Contains(joined, apiKey) {
		t.Fatalf("launcher env leaked host API key: %s", joined)
	}

	assignments, gotPayload := scopePayloadEnv(t, sealed)
	if !reflect.DeepEqual(assignments, child) {
		t.Fatalf("inner env = %v, want sanitized child %v", assignments, child)
	}
	if !reflect.DeepEqual(gotPayload, payload) {
		t.Fatalf("payload = %v, want %v", gotPayload, payload)
	}
	assertInnerOmitsHostBus(t, assignments, hostRuntime, hostBus)

	// A room may set the same names. Those values stay in the sandbox env.
	// The launcher still uses the host process values, so the room cannot
	// redirect systemd-run onto another bus.
	roomChild := []string{
		"PATH=/usr/bin",
		"FOO=bar",
		"XDG_RUNTIME_DIR=" + roomRuntime,
		"DBUS_SESSION_BUS_ADDRESS=" + roomBus,
	}
	sealed, outer, ok = isolateSystemdUserScope(argv, roomChild)
	if !ok {
		t.Fatal("expected room-env argv to be isolated")
	}
	assertHostBusOnLauncher(t, outer, roomChild, hostRuntime, hostBus)
	assignments, gotPayload = scopePayloadEnv(t, sealed)
	if !reflect.DeepEqual(assignments, roomChild) {
		t.Fatalf("inner env = %v, want room child %v", assignments, roomChild)
	}
	if !reflect.DeepEqual(gotPayload, payload) {
		t.Fatalf("payload = %v, want %v", gotPayload, payload)
	}
	if envValue(assignments, "XDG_RUNTIME_DIR") == hostRuntime || envValue(assignments, "DBUS_SESSION_BUS_ADDRESS") == hostBus {
		t.Fatalf("inner env received host bus values: %v", assignments)
	}
}

func TestSystemdUserLaunchOmitsEmptyHostBus(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")

	runner := NewStaticCgroupRunner(CgroupModeSystemdUser, "/usr/bin/systemd-run", "/nonexistent/systemctl")
	child := []string{"PATH=/usr/bin", "HOME=/workspace"}
	argv := runner.Wrap("room-7", DefaultQuotaSpec(), []string{"/bin/bash", "-lc", "true"})
	sealed, outer, ok := isolateSystemdUserScope(argv, child)
	if !ok {
		t.Fatal("expected isolation")
	}
	if _, ok := envMap(outer)["XDG_RUNTIME_DIR"]; ok {
		t.Fatalf("empty host XDG_RUNTIME_DIR was forwarded: %v", outer)
	}
	if _, ok := envMap(outer)["DBUS_SESSION_BUS_ADDRESS"]; ok {
		t.Fatalf("empty host DBUS_SESSION_BUS_ADDRESS was forwarded: %v", outer)
	}
	assignments, payload := scopePayloadEnv(t, sealed)
	if !reflect.DeepEqual(assignments, child) {
		t.Fatalf("inner env = %v, want %v", assignments, child)
	}
	if !reflect.DeepEqual(payload, []string{"/bin/bash", "-lc", "true"}) {
		t.Fatalf("payload = %v", payload)
	}
}

func TestSystemdSystemLaunchDoesNotInjectHostBus(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")

	ws := t.TempDir()
	rex := &roomExec{
		roomID: "room-42",
		spec: ConfineSpec{
			WorkspaceRoot: ws,
		},
		confiner: noopConfiner{},
		quota:    DefaultQuotaSpec(),
		cgroup:   NewStaticCgroupRunner(CgroupModeSystemdSystem, "/usr/bin/systemd-run", "/nonexistent/systemctl"),
		tmpDir:   filepath.Join(ws, "tmp"),
	}
	wrapped, err := rex.Wrap([]string{"/bin/bash", "-lc", "uname -a"})
	if err != nil {
		t.Fatal(err)
	}
	launch := rex.commandLaunch(wrapped, map[string]string{"FOO": "bar"}, "", nil)
	if !reflect.DeepEqual(launch.Argv, wrapped) {
		t.Fatalf("system mode argv changed:\n%v", launch.Argv)
	}
	if strings.Join(launch.Argv, " ") != strings.Join(wrapped, " ") || strings.Contains(strings.Join(launch.Argv, "\n"), "/usr/bin/env") {
		t.Fatalf("system mode should not insert env -i: %v", launch.Argv)
	}
	if _, ok := envMap(launch.Env)["XDG_RUNTIME_DIR"]; ok {
		t.Fatalf("system mode launcher gained XDG_RUNTIME_DIR: %v", launch.Env)
	}
	if _, ok := envMap(launch.Env)["DBUS_SESSION_BUS_ADDRESS"]; ok {
		t.Fatalf("system mode launcher gained DBUS_SESSION_BUS_ADDRESS: %v", launch.Env)
	}
	if envValue(launch.Env, "FOO") != "bar" {
		t.Fatalf("room env missing: %v", launch.Env)
	}
}

func TestCommandLaunchSystemdUserMatchesChildEnv(t *testing.T) {
	const (
		hostRuntime = "/run/user/1000"
		hostBus     = "unix:path=/run/user/1000/bus"
		apiKey      = "host-bus-secret-should-not-leak"
	)
	t.Setenv("XDG_RUNTIME_DIR", hostRuntime)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", hostBus)
	t.Setenv("KEEL_SANDBOX_API_KEY", apiKey)

	ws := t.TempDir()
	rex := &roomExec{
		roomID:   "default",
		spec:     ConfineSpec{WorkspaceRoot: ws},
		confiner: noopConfiner{},
		quota:    DefaultQuotaSpec(),
		cgroup:   NewStaticCgroupRunner(CgroupModeSystemdUser, "/usr/bin/systemd-run", "/nonexistent/systemctl"),
		tmpDir:   filepath.Join(ws, "tmp"),
	}
	base := []string{"/bin/bash", "-lc", "uname -a"}
	wrapped, err := rex.Wrap(base)
	if err != nil {
		t.Fatal(err)
	}
	room := map[string]string{"FOO": "bar"}
	child := rex.ChildEnv(room, "", nil)
	launch := rex.commandLaunch(wrapped, room, "", nil)

	assertHostBusOnLauncher(t, launch.Env, child, hostRuntime, hostBus)
	if strings.Contains(strings.Join(launch.Env, "\n"), apiKey) {
		t.Fatalf("launcher leaked API key: %v", launch.Env)
	}
	assignments, payload := scopePayloadEnv(t, launch.Argv)
	if !reflect.DeepEqual(assignments, child) {
		t.Fatalf("inner env =\n%v\nwant child\n%v", assignments, child)
	}
	if !reflect.DeepEqual(payload, base) {
		t.Fatalf("payload = %v, want %v", payload, base)
	}
	assertInnerOmitsHostBus(t, assignments, hostRuntime, hostBus)
	if envValue(assignments, "FOO") != "bar" {
		t.Fatalf("room FOO missing from inner env: %v", assignments)
	}
	if envValue(assignments, "HOME") != ws {
		t.Fatalf("HOME = %q, want %q", envValue(assignments, "HOME"), ws)
	}
}

func TestSystemdUserLaunchExecDoesNotLeakHostBus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("systemd-user launch boundary is exercised with a POSIX fake")
	}
	if _, err := os.Stat("/usr/bin/env"); err != nil {
		t.Skip("/usr/bin/env is required to prove the scope isolation boundary")
	}
	const (
		hostRuntime = "/run/user/1000"
		hostBus     = "unix:path=/run/user/1000/bus"
		apiKey      = "host-bus-secret-should-not-leak"
	)
	t.Setenv("XDG_RUNTIME_DIR", hostRuntime)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", hostBus)
	t.Setenv("KEEL_SANDBOX_API_KEY", apiKey)

	dir := t.TempDir()
	outerLog := filepath.Join(dir, "outer-env")
	fake := filepath.Join(dir, "systemd-run")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
{
  printf '%%s\n' "XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR-}"
  printf '%%s\n' "DBUS_SESSION_BUS_ADDRESS=${DBUS_SESSION_BUS_ADDRESS-}"
  printf '%%s\n' "KEEL_SANDBOX_API_KEY=${KEEL_SANDBOX_API_KEY-}"
} > %q
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift
    break
  fi
  shift
done
exec "$@"
`, outerLog)
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ws := filepath.Join(dir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	rex := &roomExec{
		roomID:   "default",
		spec:     ConfineSpec{WorkspaceRoot: ws},
		confiner: noopConfiner{},
		quota:    DefaultQuotaSpec(),
		cgroup:   NewStaticCgroupRunner(CgroupModeSystemdUser, fake, filepath.Join(dir, "missing-systemctl")),
		tmpDir:   filepath.Join(ws, "tmp"),
	}
	wrapped, err := rex.Wrap([]string{"/usr/bin/env"})
	if err != nil {
		t.Fatal(err)
	}
	launch := rex.commandLaunch(wrapped, map[string]string{"FOO": "from-room"}, "", nil)
	cmd := exec.Command(launch.Argv[0], launch.Argv[1:]...)
	cmd.Env = launch.Env
	cmd.Dir = ws
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fake systemd-run failed: %v\n%s", err, out)
	}
	outerRaw, err := os.ReadFile(outerLog)
	if err != nil {
		t.Fatal(err)
	}
	outer := envMap(strings.Split(strings.TrimSpace(string(outerRaw)), "\n"))
	if outer["XDG_RUNTIME_DIR"] != hostRuntime || outer["DBUS_SESSION_BUS_ADDRESS"] != hostBus {
		t.Fatalf("outer systemd-run env = %#v", outer)
	}
	if outer["KEEL_SANDBOX_API_KEY"] != "" {
		t.Fatalf("outer systemd-run saw host API key: %#v", outer)
	}
	inner := envMap(strings.Split(string(out), "\n"))
	if inner["FOO"] != "from-room" {
		t.Fatalf("inner sandbox env missing room FOO: %s", out)
	}
	if _, ok := inner["XDG_RUNTIME_DIR"]; ok {
		t.Fatalf("inner command leaked XDG_RUNTIME_DIR: %s", out)
	}
	if _, ok := inner["DBUS_SESSION_BUS_ADDRESS"]; ok {
		t.Fatalf("inner command leaked DBUS_SESSION_BUS_ADDRESS: %s", out)
	}
	if strings.Contains(string(out), apiKey) {
		t.Fatalf("inner command leaked host API key:\n%s", out)
	}
}

func assertHostBusOnLauncher(t *testing.T, outer, child []string, hostRuntime, hostBus string) {
	t.Helper()
	got := envMap(outer)
	if got["XDG_RUNTIME_DIR"] != hostRuntime {
		t.Fatalf("launcher XDG_RUNTIME_DIR = %q, want %q (%v)", got["XDG_RUNTIME_DIR"], hostRuntime, outer)
	}
	if got["DBUS_SESSION_BUS_ADDRESS"] != hostBus {
		t.Fatalf("launcher DBUS_SESSION_BUS_ADDRESS = %q, want %q", got["DBUS_SESSION_BUS_ADDRESS"], hostBus)
	}
	for _, entry := range child {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("bad child entry %q", entry)
		}
		if key == "XDG_RUNTIME_DIR" || key == "DBUS_SESSION_BUS_ADDRESS" {
			continue
		}
		if got[key] != value {
			t.Fatalf("launcher lost sandbox %s=%q (have %q)", key, value, got[key])
		}
	}
}

func assertInnerOmitsHostBus(t *testing.T, assignments []string, hostRuntime, hostBus string) {
	t.Helper()
	for _, entry := range assignments {
		if entry == "XDG_RUNTIME_DIR="+hostRuntime || entry == "DBUS_SESSION_BUS_ADDRESS="+hostBus {
			t.Fatalf("inner command env leaked host bus entry %q in %v", entry, assignments)
		}
	}
}

func scopePayloadEnv(t *testing.T, argv []string) (assignments, payload []string) {
	t.Helper()
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == scopeEnvBin && argv[i+1] == "-i" {
			rest := argv[i+2:]
			j := 0
			for j < len(rest) && strings.Contains(rest[j], "=") {
				j++
			}
			return rest[:j], rest[j:]
		}
	}
	t.Fatalf("systemd-run payload missing %s -i: %v", scopeEnvBin, argv)
	return nil, nil
}

func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		out[key] = value
	}
	return out
}

func envValue(env []string, key string) string {
	return envMap(env)[key]
}

func TestProbeCgroupRunnerFallbackAndFailClosed(t *testing.T) {
	runner, err := ProbeCgroupRunner(false)
	if err != nil {
		t.Fatalf("ProbeCgroupRunner(false) should never fail, got: %v", err)
	}
	if runner == nil {
		t.Fatal("expected non-nil CgroupRunner")
	}
	if runtime.GOOS != "linux" {
		if runner.Available() {
			t.Fatal("expected non-linux runner to report Available() == false")
		}
		if _, err := ProbeCgroupRunner(true); err == nil {
			t.Fatal("expected ProbeCgroupRunner(true) to Fail-Closed on non-linux")
		}
	}
}

func TestExecGateBoundsConcurrencyAndRejectsOnTimeout(t *testing.T) {
	gate := NewExecGate(3)
	if gate.MaxActive() != 3 {
		t.Fatalf("MaxActive = %d, want 3", gate.MaxActive())
	}

	var active atomic.Int32
	var peak atomic.Int32
	var wg sync.WaitGroup

	for i := 0; i < 18; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := gate.Acquire(context.Background(), 5*time.Second)
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			cur := active.Add(1)
			for {
				old := peak.Load()
				if cur <= old || peak.CompareAndSwap(old, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			active.Add(-1)
			rel()
		}()
	}
	wg.Wait()

	if p := peak.Load(); p > 3 || p < 2 {
		t.Fatalf("peak concurrency = %d, want <= 3 and >= 2", p)
	}
	if gate.ActiveCount() != 0 {
		t.Fatalf("leaked slots: ActiveCount = %d", gate.ActiveCount())
	}

	// Fill all 3 slots and verify immediate BusyError on queueTimeout == 0 and short timeout.
	r1, _ := gate.Acquire(context.Background(), 0)
	r2, _ := gate.Acquire(context.Background(), 0)
	r3, _ := gate.Acquire(context.Background(), 0)
	defer func() { r1(); r2(); r3() }()

	if _, err := gate.Acquire(context.Background(), 0); err == nil {
		t.Fatal("expected immediate BusyError when all host slots are held")
	} else {
		var be *BusyError
		if !errors.As(err, &be) || be.Code != "busy" {
			t.Fatalf("expected BusyError{Code: busy}, got %#v", err)
		}
	}

	if _, err := gate.Acquire(context.Background(), 20*time.Millisecond); err == nil {
		t.Fatal("expected queued Acquire to time out with BusyError")
	}
}

func TestRoomFgAndBgSlotsDecoupled(t *testing.T) {
	fgSlot := NewRoomSlot() // DefaultRoomFgConcurrency = 2
	r1, err := fgSlot.Acquire(context.Background(), 0)
	if err != nil {
		t.Fatalf("first fg Acquire failed: %v", err)
	}
	r2, err := fgSlot.Acquire(context.Background(), 0)
	if err != nil {
		t.Fatalf("second fg Acquire failed (cap=2): %v", err)
	}
	if _, err := fgSlot.Acquire(context.Background(), 0); err == nil {
		t.Fatal("expected third immediate fg Acquire on cap=2 RoomSlot to fail")
	} else {
		var be *BusyError
		if !errors.As(err, &be) || be.Code != "room_busy" {
			t.Fatalf("expected room_busy, got %#v", err)
		}
	}
	r1()
	r2()

	// Background slots fail-fast by default (-1 -> defWait=0) with distinct error codes.
	bgRoom := NewRoomBgSlot(2)
	bgHost := NewBgGate(2)
	b1, err := AcquireRoomAndHostSlots(context.Background(), bgRoom, bgHost, -1)
	if err != nil {
		t.Fatalf("bg 1 failed: %v", err)
	}
	b2, err := AcquireRoomAndHostSlots(context.Background(), bgRoom, bgHost, -1)
	if err != nil {
		t.Fatalf("bg 2 failed: %v", err)
	}
	if _, err := AcquireRoomAndHostSlots(context.Background(), bgRoom, bgHost, -1); err == nil {
		t.Fatal("expected 3rd bg slot to fail fast")
	} else {
		var be *BusyError
		if !errors.As(err, &be) || be.Code != "room_bg_busy" {
			t.Fatalf("expected room_bg_busy, got %#v", err)
		}
	}
	b1()
	b2()
}
