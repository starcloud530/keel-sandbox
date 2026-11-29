package sandbox

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newTestRoomManager(t *testing.T, root string, clock *fakeClock, maxRooms int) *RoomManager {
	t.Helper()
	mgr, err := NewRoomManager(RoomManagerConfig{
		RoomsRoot:          root,
		MaxRooms:           maxRooms,
		DefaultTTL:         10 * time.Minute,
		DefaultIdleTimeout: 2 * time.Minute,
		ReapInterval:       1 * time.Hour, // manual ReapOnce in deterministic unit tests
		Runtime:            "local",
		Version:            "test",
		DefaultMode:        ModeWorkspaceWrite,
		DefaultPaths:       PathsWorkspace,
		HostGate:           NewExecGate(4),
		AllowFallback:      false,
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRoomManager: %v", err)
	}
	t.Cleanup(mgr.Close)
	return mgr
}

func TestRoomManagerTokenHashOnlyOnDiskAndTenantIsolation(t *testing.T) {
	clock := newFakeClock()
	root := t.TempDir()
	mgr := newTestRoomManager(t, root, clock, 8)

	roomA, err := mgr.Allocate(AllocateRoomOptions{Owner: "agent-a", IdempotencyKey: "req-1"})
	if err != nil {
		t.Fatalf("Allocate A: %v", err)
	}
	roomB, err := mgr.Allocate(AllocateRoomOptions{Owner: "agent-b", IdempotencyKey: "req-1"})
	if err != nil {
		t.Fatalf("Allocate B: %v", err)
	}
	if roomA.LeaseToken == "" || roomB.LeaseToken == "" || roomA.LeaseToken == roomB.LeaseToken {
		t.Fatalf("expected distinct opaque lease tokens, got A=%q B=%q", roomA.LeaseToken, roomB.LeaseToken)
	}
	if roomA.RoomID == roomB.RoomID {
		t.Fatal("expected distinct roomIds when different owners pass same idempotencyKey")
	}

	// Same owner + same idempotencyKey returns identical lease.
	roomA2, err := mgr.Allocate(AllocateRoomOptions{Owner: "agent-a", IdempotencyKey: "req-1"})
	if err != nil {
		t.Fatalf("idempotent Allocate A: %v", err)
	}
	if roomA2.LeaseToken != roomA.LeaseToken || roomA2.RoomID != roomA.RoomID {
		t.Fatalf("idempotent mismatch: got %+v, want %+v", roomA2, roomA)
	}

	// Verify meta.json on disk NEVER contains raw leaseToken.
	metaBytes, err := os.ReadFile(filepath.Join(root, roomA.RoomID, "meta.json"))
	if err != nil {
		t.Fatalf("read meta.json: %v", err)
	}
	if strings.Contains(string(metaBytes), roomA.LeaseToken) {
		t.Fatal("SECURITY FAILURE: raw leaseToken was persisted to disk in meta.json")
	}

	// Verify file & env isolation across Room A and Room B.
	sbA, _, relA, err := mgr.AcquireSandbox(context.Background(), roomA.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire A: %v", err)
	}
	if err := sbA.Files.Write("secret.txt", "only-for-agent-a", ""); err != nil {
		t.Fatalf("Write A: %v", err)
	}
	if _, err := sbA.Env.Set("TENANT_TAG", "alpha", true); err != nil {
		t.Fatalf("Env A: %v", err)
	}
	relA()

	sbB, ctxB, relB, err := mgr.AcquireSandbox(context.Background(), roomB.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire B: %v", err)
	}
	defer relB()
	if _, err := sbB.Files.Read("secret.txt", ""); err == nil {
		t.Fatal("Room B should not see Room A's secret.txt")
	}
	res, err := sbB.Commands.Run(ctxB, "cat "+shellQuote(filepath.Join(sbA.WorkspaceRoot, "secret.txt")), CommandRunOptions{})
	if err == nil && res.ExitCode == 0 && strings.Contains(res.Stdout, "only-for-agent-a") {
		t.Fatalf("CONFINEMENT ESCAPE: Room B read Room A's workspace file via shell: %+v", res)
	}
}

func TestRoomManagerSoftHibernationWaitsInFlightAndWakesSeamlessly(t *testing.T) {
	clock := newFakeClock()
	root := t.TempDir()
	mgr := newTestRoomManager(t, root, clock, 8)

	room, err := mgr.Allocate(AllocateRoomOptions{Owner: "agent-sleep"})
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}

	sb, _, rel, err := mgr.AcquireSandbox(context.Background(), room.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := sb.Files.Write("memo.txt", "survives-hibernation", ""); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := sb.Env.Set("KEEP_VAR", "42", false); err != nil {
		t.Fatalf("Env.Set: %v", err)
	}

	// While pinned in-flight, advancing past idleTimeout MUST NOT hibernate the room.
	clock.Advance(3 * time.Minute)
	mgr.ReapOnce()
	q1, err := mgr.Query(room.LeaseToken)
	if err != nil || q1.Status != RoomStatusActive {
		t.Fatalf("expected in-flight room to remain active, got %+v err=%v", q1, err)
	}

	// Release in-flight pin, then advance past idleTimeout -> room must hibernate.
	rel()
	clock.Advance(3 * time.Minute)
	mgr.ReapOnce()

	q2, err := mgr.Query(room.LeaseToken)
	if err != nil || q2.Status != RoomStatusHibernated {
		t.Fatalf("expected idle room to transition to hibernated, got %+v err=%v", q2, err)
	}

	// Accessing again must seamlessly wake the room with files and env intact.
	sbWake, ctxWake, relWake, err := mgr.AcquireSandbox(context.Background(), room.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire wake: %v", err)
	}
	defer relWake()

	got, err := sbWake.Files.Read("memo.txt", "")
	if err != nil || got != "survives-hibernation" {
		t.Fatalf("file lost across hibernation: got=%q err=%v", got, err)
	}
	cmdRes, err := sbWake.Commands.Run(ctxWake, "printf '%s' \"$KEEP_VAR\"", CommandRunOptions{})
	if err != nil || cmdRes.Stdout != "42" {
		t.Fatalf("env lost across hibernation: res=%+v err=%v", cmdRes, err)
	}
}

func TestRoomManagerHardExpiryKillsTreeAndNeverSilentlyRecreates(t *testing.T) {
	clock := newFakeClock()
	root := t.TempDir()
	mgr := newTestRoomManager(t, root, clock, 8)

	ttlMs := int64(5_000)
	room, err := mgr.Allocate(AllocateRoomOptions{TTLMs: &ttlMs})
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}

	// Start an async long-running command inside the room.
	snapStart, err := mgr.Exec(context.Background(), room.LeaseToken, RoomExecRequest{
		Command: "sleep 30",
		Async:   true,
	})
	if err != nil {
		t.Fatalf("Exec async: %v", err)
	}

	// Advance past hard TTL and trigger reaper while command is still running.
	time.Sleep(80 * time.Millisecond)
	clock.Advance(10 * time.Second)
	mgr.ReapOnce()

	// Wait briefly for killed process group to settle and verify status is "expired".
	deadline := time.Now().Add(3 * time.Second)
	var finalSnap ExecSnapshot
	for time.Now().Before(deadline) {
		s, gErr := mgr.GetExec(room.LeaseToken, snapStart.ExecID)
		if gErr != nil {
			t.Fatalf("GetExec: %v", gErr)
		}
		finalSnap = s
		if s.Status != ExecStatusRunning {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if finalSnap.Status != ExecStatusExpired {
		t.Fatalf("expected hard-expired in-flight exec status=expired, got %+v", finalSnap)
	}

	// Workspace directory must be deleted and subsequent calls must fail with 410 expired without recreating dir.
	wsPath := filepath.Join(root, room.RoomID, "workspace")
	if _, err := os.Stat(wsPath); !os.IsNotExist(err) {
		t.Fatalf("expected workspace directory %s to be removed on expiry, stat err=%v", wsPath, err)
	}
	if _, _, _, err := mgr.AcquireSandbox(context.Background(), room.LeaseToken); err == nil {
		t.Fatal("expected AcquireSandbox on expired lease to fail")
	} else {
		var re *RoomError
		if !errors.As(err, &re) || re.HTTPStatus != http.StatusGone || re.Code != "expired" {
			t.Fatalf("expected 410 expired, got %#v", err)
		}
	}
	if _, err := os.Stat(wsPath); !os.IsNotExist(err) {
		t.Fatal("CRITICAL: AcquireSandbox silently recreated workspace directory after expiry")
	}
	if _, err := mgr.Renew(room.LeaseToken, nil, ""); err == nil {
		t.Fatal("expected Renew on expired lease to be rejected")
	}
}

func TestRoomManagerReleaseOwnerAuthAndStartupReconciliation(t *testing.T) {
	clock := newFakeClock()
	root := t.TempDir()

	mgr1, err := NewRoomManager(RoomManagerConfig{
		RoomsRoot:          root,
		MaxRooms:           4,
		DefaultTTL:         10 * time.Minute,
		DefaultIdleTimeout: 2 * time.Minute,
		ReapInterval:       1 * time.Hour,
		Runtime:            "local",
		Version:            "test",
		Now:                clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRoomManager 1: %v", err)
	}

	rKeep, err := mgr1.Allocate(AllocateRoomOptions{Owner: "owner-1"})
	if err != nil {
		t.Fatalf("Allocate rKeep: %v", err)
	}
	shortTTL := int64(2_000)
	rExpire, err := mgr1.Allocate(AllocateRoomOptions{Owner: "owner-2", TTLMs: &shortTTL})
	if err != nil {
		t.Fatalf("Allocate rExpire: %v", err)
	}

	// Cross-owner release MUST fail with 403 forbidden.
	if _, err := mgr1.Release(rKeep.LeaseToken, "attacker-owner"); err == nil {
		t.Fatal("expected cross-owner Release to fail")
	} else {
		var re *RoomError
		if !errors.As(err, &re) || re.HTTPStatus != http.StatusForbidden || re.Code != "forbidden" {
			t.Fatalf("expected 403 forbidden, got %#v", err)
		}
	}

	// Write a file into rKeep, then advance clock so rExpire is past TTL while rKeep is still valid.
	sbKeep, _, relKeep, err := mgr1.AcquireSandbox(context.Background(), rKeep.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire rKeep: %v", err)
	}
	if err := sbKeep.Files.Write("state.json", `{"step":3}`, ""); err != nil {
		t.Fatalf("Write state.json: %v", err)
	}
	relKeep()

	clock.Advance(5 * time.Second)
	mgr1.Close() // simulate process restart before reaper ran

	// Restart a fresh RoomManager over the same roomsRoot.
	mgr2 := newTestRoomManager(t, root, clock, 4)

	// rExpire must have been reconciled to expired and its workspace cleaned.
	qExp, err := mgr2.Query(rExpire.LeaseToken)
	if err != nil || qExp.Status != RoomStatusExpired {
		t.Fatalf("expected rExpire status=expired after startup reconcile, got %+v err=%v", qExp, err)
	}
	if _, err := os.Stat(filepath.Join(root, rExpire.RoomID, "workspace")); !os.IsNotExist(err) {
		t.Fatal("expected expired room workspace to be deleted during startup reconciliation")
	}

	// rKeep must start in hibernated state and wake seamlessly using the original leaseToken!
	qKeep, err := mgr2.Query(rKeep.LeaseToken)
	if err != nil || qKeep.Status != RoomStatusHibernated {
		t.Fatalf("expected unexpired room to reconcile to hibernated, got %+v err=%v", qKeep, err)
	}
	sbResumed, _, relResumed, err := mgr2.AcquireSandbox(context.Background(), rKeep.LeaseToken)
	if err != nil {
		t.Fatalf("Acquire rKeep after restart: %v", err)
	}
	content, err := sbResumed.Files.Read("state.json", "")
	relResumed()
	if err != nil || content != `{"step":3}` {
		t.Fatalf("expected state.json preserved across restart, got %q err=%v", content, err)
	}

	// Owner-matched release is idempotent; cross-owner still rejected even after release!
	relView1, err := mgr2.Release(rKeep.LeaseToken, "owner-1")
	if err != nil || relView1.Status != RoomStatusReleased {
		t.Fatalf("Release 1: %+v err=%v", relView1, err)
	}
	relView2, err := mgr2.Release(rKeep.LeaseToken, "owner-1")
	if err != nil || relView2.Status != RoomStatusReleased {
		t.Fatalf("idempotent Release 2: %+v err=%v", relView2, err)
	}
	if _, err := mgr2.Release(rKeep.LeaseToken, "attacker-owner"); err == nil {
		t.Fatal("idempotent release must NOT bypass owner authorization")
	}
}
