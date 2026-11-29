package sandbox

import (
	"context"
	"errors"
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
