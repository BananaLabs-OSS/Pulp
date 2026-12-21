package host

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitCellQueue(t *testing.T, m *cellMutex, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		m.guard.Lock()
		count := 0
		for n := m.head; n != nil; n = n.next {
			count++
		}
		m.guard.Unlock()
		if count == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue length=%d want%d", count, want)
		}
		runtime.Gosched()
	}
}
func TestCellMutexUncontendedZeroAllocations(t *testing.T) {
	var m cellMutex
	if n := testing.AllocsPerRun(1000, func() {
		m.Lock()
		m.Unlock()
		if !m.TryLock() {
			panic("uncontended TryLock")
		}
		m.Unlock()
		if !m.LockContext(context.Background()) {
			panic("uncontended LockContext")
		}
		m.Unlock()
	}); n != 0 {
		t.Fatalf("uncontended allocations=%v", n)
	}
}
func TestCellMutexFIFOAndNoBarging(t *testing.T) {
	var m cellMutex
	m.Lock()
	acquired := make(chan int, 4)
	var workers sync.WaitGroup
	release := make([]chan struct{}, 4)
	for i := range release {
		release[i] = make(chan struct{})
		workers.Add(1)
		go func(index int) { defer workers.Done(); m.Lock(); acquired <- index; <-release[index]; m.Unlock() }(i)
		waitCellQueue(t, &m, i+1)
	}
	m.Unlock()
	for i := range release {
		if got := <-acquired; got != i {
			t.Fatalf("FIFO got%d want%d", got, i)
		}
		for tries := 0; tries < 20; tries++ {
			if m.TryLock() {
				t.Fatal("newcomer bypassed reserved/held ownership")
			}
		}
		close(release[i])
	}
	workers.Wait()
	if !m.TryLock() {
		t.Fatal("lock retained after queue drain")
	}
	m.Unlock()
}
func TestCellMutexCancellationUnlinksHeadMiddleAndTail(t *testing.T) {
	for _, cancelIndex := range []int{0, 1, 2} {
		t.Run(string(rune('0'+cancelIndex)), func(t *testing.T) {
			var m cellMutex
			m.Lock()
			acquired := make(chan int, 3)
			results := make(chan bool, 3)
			cancels := make([]context.CancelFunc, 3)
			for i := 0; i < 3; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				cancels[i] = cancel
				defer cancel()
				go func(index int) {
					ok := m.LockContext(ctx)
					if ok {
						acquired <- index
						m.Unlock()
					}
					results <- ok
				}(i)
				waitCellQueue(t, &m, i+1)
			}
			cancels[cancelIndex]()
			if ok := <-results; ok {
				t.Fatal("queued canceled waiter acquired")
			}
			waitCellQueue(t, &m, 2)
			m.Unlock()
			for i := 0; i < 3; i++ {
				if i == cancelIndex {
					continue
				}
				if got := <-acquired; got != i {
					t.Fatalf("remaining FIFO got%d want%d", got, i)
				}
			}
			for i := 0; i < 2; i++ {
				if !<-results {
					t.Fatal("live waiter canceled")
				}
			}
			if !m.TryLock() {
				t.Fatal("canceled queue retained lock")
			}
			m.Unlock()
		})
	}
}
func TestCellMutexCancellationAfterReservedGrantTransfersOwnership(t *testing.T) {
	var m cellMutex
	m.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan bool, 1)
	second := make(chan struct{})
	go func() {
		ok := m.LockContext(ctx)
		if ok {
			m.Unlock()
		}
		first <- ok
	}()
	waitCellQueue(t, &m, 1)
	go func() { m.Lock(); m.Unlock(); close(second) }()
	waitCellQueue(t, &m, 2)
	// Hold the state guard so the first recipient cannot accept its reservation
	// between grant and cancellation. Observable ownership must pass to second.
	m.guard.Lock()
	m.handoffLocked()
	cancel()
	m.guard.Unlock()
	if <-first {
		t.Fatal("canceled reserved grant was accepted")
	}
	<-second
	if !m.TryLock() {
		t.Fatal("reservation did not drain")
	}
	m.Unlock()
}
func TestCellMutexCancelGrantRacesExactlyOneOwner(t *testing.T) {
	for i := 0; i < 128; i++ {
		var m cellMutex
		m.Lock()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan bool, 1)
		go func() {
			ok := m.LockContext(ctx)
			if ok {
				m.Unlock()
			}
			done <- ok
		}()
		waitCellQueue(t, &m, 1)
		start := make(chan struct{})
		canceled := make(chan struct{})
		go func() { <-start; cancel(); close(canceled) }()
		close(start)
		m.Unlock()
		<-done
		<-canceled
		if !m.TryLock() {
			t.Fatalf("cancel/grant race leaked ownership at%d", i)
		}
		m.Unlock()
	}
}
func TestCellMutexIndependentCellsAndDeadlinePolicy(t *testing.T) {
	var first, second cellMutex
	first.Lock()
	if !second.TryLock() {
		t.Fatal("independent lock blocked")
	}
	second.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if first.LockContext(ctx) {
		t.Fatal("queued deadline acquired")
	}
	first.Unlock()
	// Preserve the previous free-cell TryLock fast-path policy.
	if !first.LockContext(ctx) {
		t.Fatal("uncontended fast-path compatibility changed")
	}
	first.Unlock()
}
func TestCellMutexConcurrentCriticalSections(t *testing.T) {
	var m cellMutex
	var active atomic.Int32
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 50; j++ {
				m.Lock()
				if active.Add(1) != 1 {
					t.Error("simultaneous owners")
				}
				active.Add(-1)
				m.Unlock()
			}
		}()
	}
	workers.Wait()
}
func TestCellMutexUnlockWithoutOwnerPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("unowned unlock did not panic")
		}
	}()
	var m cellMutex
	m.Unlock()
}
func TestCellLockForCallWaitsForCallerContextWithoutSyntheticGrace(t *testing.T) {
	var c Cell
	c.mu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() { done <- c.lockForCall(ctx) }()
	waitCellQueue(t, &c.mu, 1)
	select {
	case <-done:
		t.Fatal("waiter returned without caller cancellation")
	default:
	}
	cancel()
	if <-done {
		t.Fatal("canceled provider wait acquired")
	}
	c.mu.Unlock()
}
