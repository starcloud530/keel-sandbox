package sandbox

import (
	"context"
	"fmt"
	"time"
)

const (
	// DefaultRoomFgConcurrency allows a primary foreground command plus a quick inspection/status command in the same room.
	DefaultRoomFgConcurrency = 2
	// DefaultMaxActiveExec bounds simultaneous foreground command executions across all rooms on the host.
	DefaultMaxActiveExec = 8
	// DefaultMaxBgPerRoom bounds concurrent long-running background tasks within a single tenant room.
	DefaultMaxBgPerRoom = 3
	// DefaultMaxActiveBg bounds total concurrent background tasks across all tenant rooms on the host.
	DefaultMaxActiveBg = 12
	// DefaultQueueTimeout is the default max wait time when waiting on foreground execution slots.
	DefaultQueueTimeout = 30 * time.Second
)

// BusyError signals that either a room slot or a host-wide execution gate rejected or timed out waiting.
type BusyError struct {
	Code    string // "busy" | "room_busy" | "bg_busy" | "room_bg_busy"
	Message string
}

func (e *BusyError) Error() string { return e.Message }

// ExecGate is a bounded semaphore limiting concurrent executions across rooms.
type ExecGate struct {
	sem     chan struct{}
	code    string
	label   string
	defWait time.Duration
}

// NewExecGate creates a host-wide foreground execution gate. maxActive <= 0 disables the limit.
func NewExecGate(maxActive int) *ExecGate {
	if maxActive <= 0 {
		return nil
	}
	return &ExecGate{
		sem:     make(chan struct{}, maxActive),
		code:    "busy",
		label:   "沙箱全局前台执行并发已满",
		defWait: DefaultQueueTimeout,
	}
}

// NewBgGate creates a host-wide background task gate. maxBg <= 0 disables the limit.
func NewBgGate(maxBg int) *ExecGate {
	if maxBg <= 0 {
		return nil
	}
	return &ExecGate{
		sem:     make(chan struct{}, maxBg),
		code:    "bg_busy",
		label:   "宿主机全局后台任务槽位已满",
		defWait: 0, // fail-fast by default when background pool is full
	}
}

// MaxActive returns configured capacity (0 means unlimited).
func (g *ExecGate) MaxActive() int {
	if g == nil {
		return 0
	}
	return cap(g.sem)
}

// ActiveCount returns the current number of active executions holding the gate.
func (g *ExecGate) ActiveCount() int {
	if g == nil {
		return 0
	}
	return len(g.sem)
}

// Acquire waits for a gate slot up to queueTimeout (if >= 0) or g.defWait (if < 0).
func (g *ExecGate) Acquire(ctx context.Context, queueTimeout time.Duration) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	wait := queueTimeout
	if wait < 0 {
		wait = g.defWait
	}
	msg := fmt.Sprintf("%s（上限 %d）", g.label, cap(g.sem))
	return acquireChanSlot(ctx, g.sem, wait, g.code, msg)
}

// RoomSlot enforces per-room foreground or background concurrency limits.
type RoomSlot struct {
	sem     chan struct{}
	code    string
	msg     string
	defWait time.Duration
}

// NewRoomSlot creates a per-room foreground slot with DefaultRoomFgConcurrency (2).
func NewRoomSlot() *RoomSlot {
	return NewRoomSlotCap(DefaultRoomFgConcurrency)
}

// NewRoomSlotCap creates a per-room foreground slot with explicit capacity.
func NewRoomSlotCap(maxFg int) *RoomSlot {
	if maxFg <= 0 {
		maxFg = DefaultRoomFgConcurrency
	}
	return &RoomSlot{
		sem:     make(chan struct{}, maxFg),
		code:    "room_busy",
		msg:     fmt.Sprintf("当前房间前台并发已满（上限 %d）", maxFg),
		defWait: DefaultQueueTimeout,
	}
}

// NewRoomBgSlot creates a per-room background task slot (default fail-fast when full).
func NewRoomBgSlot(maxBg int) *RoomSlot {
	if maxBg <= 0 {
		maxBg = DefaultMaxBgPerRoom
	}
	return &RoomSlot{
		sem:     make(chan struct{}, maxBg),
		code:    "room_bg_busy",
		msg:     fmt.Sprintf("当前房间后台任务数已达上限 %d", maxBg),
		defWait: 0,
	}
}

// Acquire waits for the per-room slot. Always acquire RoomSlot BEFORE host ExecGate to prevent deadlocks.
func (s *RoomSlot) Acquire(ctx context.Context, queueTimeout time.Duration) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	wait := queueTimeout
	if wait < 0 {
		wait = s.defWait
	}
	return acquireChanSlot(ctx, s.sem, wait, s.code, s.msg)
}

func acquireChanSlot(ctx context.Context, sem chan struct{}, queueTimeout time.Duration, code, busyMsg string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case sem <- struct{}{}:
		released := false
		return func() {
			if !released {
				released = true
				<-sem
			}
		}, nil
	default:
	}

	if queueTimeout <= 0 {
		return nil, &BusyError{Code: code, Message: busyMsg}
	}

	timer := time.NewTimer(queueTimeout)
	defer timer.Stop()

	select {
	case sem <- struct{}{}:
		released := false
		return func() {
			if !released {
				released = true
				<-sem
			}
		}, nil
	case <-timer.C:
		return nil, &BusyError{Code: code, Message: busyMsg}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AcquireRoomAndHostSlots acquires a per-room slot first and then a host-wide gate in strict lock order.
func AcquireRoomAndHostSlots(ctx context.Context, roomSlot *RoomSlot, hostGate *ExecGate, queueTimeout time.Duration) (func(), error) {
	relRoom, err := roomSlot.Acquire(ctx, queueTimeout)
	if err != nil {
		return nil, err
	}
	relHost, err := hostGate.Acquire(ctx, queueTimeout)
	if err != nil {
		relRoom()
		return nil, err
	}
	return func() {
		relHost()
		relRoom()
	}, nil
}
