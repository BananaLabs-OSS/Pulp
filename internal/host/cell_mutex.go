package host

import (
	"context"
	"sync"
)

// cellMutex serializes a cell's non-concurrent guest handles. The lock and
// queue are private to one cell; the zero value is ready for use. Ownership is
// handed directly to the oldest live waiter, so TryLock cannot bypass a queue.
// There is no polling, timer, pooled node or goroutine per waiter.
type cellMutex struct {
	guard      sync.Mutex
	held       bool
	head, tail *cellMutexWaiter
}
type cellMutexWaiter struct {
	prev, next *cellMutexWaiter
	ready      chan struct{}
	granted    bool // protected by guard, including the cancellation/grant race
}

func (m *cellMutex) TryLock() bool {
	if !m.guard.TryLock() {
		return false
	}
	defer m.guard.Unlock()
	if m.held || m.head != nil {
		return false
	}
	m.held = true
	return true
}
func (m *cellMutex) Lock() { m.LockContext(context.Background()) }

// LockContext bounds queued waiting by ctx alone. As with the previous cell
// TryLock fast path, an immediately available lock is acquired even if ctx is
// already canceled; guest execution still uses its existing call context.
// Queued cancellation relinquishes any reservation already handed to it.
func (m *cellMutex) LockContext(ctx context.Context) bool {
	m.guard.Lock()
	if !m.held && m.head == nil {
		m.held = true
		m.guard.Unlock()
		return true
	}
	if ctx.Err() != nil {
		m.guard.Unlock()
		return false
	}
	waiter := &cellMutexWaiter{ready: make(chan struct{}), prev: m.tail}
	if m.tail == nil {
		m.head = waiter
	} else {
		m.tail.next = waiter
	}
	m.tail = waiter
	m.guard.Unlock()
	select {
	case <-waiter.ready:
	case <-ctx.Done():
	}
	m.guard.Lock()
	if waiter.granted && ctx.Err() == nil {
		m.guard.Unlock()
		return true
	}
	if waiter.granted {
		m.handoffLocked()
	} else {
		m.unlinkLocked(waiter)
	}
	m.guard.Unlock()
	return false
}
func (m *cellMutex) Unlock() {
	m.guard.Lock()
	defer m.guard.Unlock()
	if !m.held {
		panic("unlock of unlocked cell mutex")
	}
	m.handoffLocked()
}
func (m *cellMutex) unlinkLocked(waiter *cellMutexWaiter) {
	if waiter.prev == nil {
		m.head = waiter.next
	} else {
		waiter.prev.next = waiter.next
	}
	if waiter.next == nil {
		m.tail = waiter.prev
	} else {
		waiter.next.prev = waiter.prev
	}
	waiter.prev = nil
	waiter.next = nil
}
func (m *cellMutex) handoffLocked() {
	if m.head == nil {
		m.held = false
		return
	}
	waiter := m.head
	m.unlinkLocked(waiter)
	waiter.granted = true
	// held stays true until the recipient unlocks or cancels its reservation.
	close(waiter.ready)
}
