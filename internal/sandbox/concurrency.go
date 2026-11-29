package sandbox

import (
	"context"
	"fmt"
	"time"
)

const (
	// DefaultMaxActiveExec bounds simultaneous heavy command executions on a 2-core host.
	DefaultMaxActiveExec = 4
	// DefaultQueueTimeout is the default max wait time when waiting on room or host execution slots.
	DefaultQueueTimeout = 30 * time.Second
)

// BusyError signals that either the room execution slot or the global execution gate timed out waiting.
type BusyError struct {
	Code    string // "busy" | "room_busy"
	Message string
}

func (e *BusyError) Error() string { return e.Message }

// ExecGate is a host-wide bounded semaphore limiting concurrent active command executions across all rooms.
type ExecGate struct {
	sem chan struct{}
}

// NewExecGate creates a host-wide execution gate. maxActive <= 0 disables the limit.
func NewExecGate(maxActive int) *ExecGate {
	if maxActive <= 0 {
		return nil
	}
	return &ExecGate{sem: make(chan struct{}, maxActive)}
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

// Acquire waits for a host execution slot up to queueTimeout (if >= 0) or ctx cancellation.
// Passing queueTimeout == 0 performs a non-blocking try-acquire; queueTimeout < 0 uses DefaultQueueTimeout.
func (g *ExecGate) Acquire(ctx context.Context, queueTimeout time.Duration) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	return acquireChanSlot(ctx, g.sem, queueTimeout, "busy", fmt.Sprintf("沙箱全局执行并发已满（上限 %d）", cap(g.sem)))
}

// RoomSlot enforces at most one active foreground execution per room to protect workspace consistency (#6).
type RoomSlot struct {
	sem chan struct{}
}

// NewRoomSlot creates a per-room single-concurrency execution slot.
func NewRoomSlot() *RoomSlot {
	return &RoomSlot{sem: make(chan struct{}, 1)}
}

// Acquire waits for the per-room slot. Always acquire RoomSlot BEFORE ExecGate to prevent deadlocks.
func (s *RoomSlot) Acquire(ctx context.Context, queueTimeout time.Duration) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	return acquireChanSlot(ctx, s.sem, queueTimeout, "room_busy", "当前房间已有活动执行在进行中")
}

func acquireChanSlot(ctx context.Context, sem chan struct{}, queueTimeout time.Duration, code, busyMsg string) (func(), error) {
	// Fast path: non-blocking acquire if immediately free and ctx not already cancelled.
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

	if queueTimeout == 0 {
		return nil, &BusyError{Code: code, Message: busyMsg}
	}
	if queueTimeout < 0 {
		queueTimeout = DefaultQueueTimeout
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

// AcquireRoomAndHostSlots acquires the per-room slot first and then the host-wide ExecGate.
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
