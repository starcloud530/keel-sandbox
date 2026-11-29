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

func TestBuildSystemdRunArgsAndWrap(t *testing.T) {
	quota := QuotaSpec{
		MemoryMaxBytes:  512 * 1024 * 1024,
		CPUQuotaPercent: 100,
		TasksMax:        128,
	}
	got := BuildSystemdRunArgs(CgroupModeSystemdUser, "keel-room-abc-1", quota, []string{"/usr/bin/bwrap", "--unshare-pid", "/bin/true"})
	want := []string{
		"--user",
		"--scope",
		"--quiet",
		"--collect",
		"--unit=keel-room-abc-1",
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

func TestRoomSlotSerializesSameRoom(t *testing.T) {
	slot := NewRoomSlot()
	rel, err := slot.Acquire(context.Background(), 0)
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	if _, err := slot.Acquire(context.Background(), 0); err == nil {
		t.Fatal("expected second immediate Acquire on same RoomSlot to fail")
	} else {
		var be *BusyError
		if !errors.As(err, &be) || be.Code != "room_busy" {
			t.Fatalf("expected room_busy, got %#v", err)
		}
	}
	rel()
	rel2, err := slot.Acquire(context.Background(), 0)
	if err != nil {
		t.Fatalf("Acquire after release failed: %v", err)
	}
	rel2()
}
