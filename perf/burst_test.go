package perf

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestBurstDistributionAndConfigBounds(t *testing.T) {
	if got := []int{burstCount(11, 3, 0), burstCount(11, 3, 1), burstCount(11, 3, 2)}; got[0] != 4 || got[1] != 4 || got[2] != 3 {
		t.Fatal(got)
	}
	base := Config{Mode: "shared", Instances: 1, Calls: 10, Timeout: time.Second}
	for _, change := range []func(*Config){func(c *Config) { c.Concurrency = -1 }, func(c *Config) { c.Concurrency = 17 }, func(c *Config) { c.Bursts = -1 }, func(c *Config) { c.Bursts = 11 }, func(c *Config) { c.Bursts = 2; c.Calls = 1 }, func(c *Config) { c.BurstPause = -1 }, func(c *Config) { c.BurstPause = time.Second + 1 }, func(c *Config) { c.IdleAfter = -1 }, func(c *Config) { c.IdleAfter = 5*time.Second + 1 }} {
		c := base
		change(&c)
		if c.validate() == nil {
			t.Fatalf("invalid configuration accepted %+v", c)
		}
	}
	base.Concurrency = 16
	base.Instances = 1
	base.Bursts = 10
	base.BurstPause = time.Second
	base.IdleAfter = 5 * time.Second
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
}
func TestExecuteBurstFixedWorkersExactJobsAndJoinedCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	done := make(chan error, 1)
	counts := make([]atomic.Int32, 31)
	var active, maxActive atomic.Int32
	callback := func(ctx context.Context, index int) ([]byte, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maxActive.Load(); n > old && !maxActive.CompareAndSwap(old, n); old = maxActive.Load() {
		}
		counts[index].Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			return []byte("x"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	samples := make([]int64, 27)
	go func() { done <- executeBurst(ctx, 3, samples, 4, []byte("x"), callback) }()
	for i := 0; i < 4; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if maxActive.Load() != 4 || active.Load() != 0 {
		t.Fatal("worker count/join", maxActive.Load(), active.Load())
	}
	for i := range counts {
		want := int32(0)
		if i >= 3 && i < 30 {
			want = 1
		}
		if counts[i].Load() != want {
			t.Fatal("incorrect job index", i, counts[i].Load())
		}
	}
	for _, n := range samples {
		if n <= 0 {
			t.Fatal("latency slot not written")
		}
	}
	// First error cancels and joins every worker before returning.
	active.Store(0)
	err := executeBurst(ctx, 0, make([]int64, 20), 8, []byte("x"), func(ctx context.Context, index int) ([]byte, error) {
		active.Add(1)
		defer active.Add(-1)
		if index == 0 {
			return nil, errors.New("fixture failure")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err == nil || active.Load() != 0 {
		t.Fatal("error did not join workers", err, active.Load())
	}
}
func TestBurstPauseAndIdleWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, duration := range []time.Duration{0, time.Second, 5 * time.Second} {
		if !errors.Is(waitPhase(ctx, duration), context.Canceled) {
			t.Fatal("ignored cancellation")
		}
	}
	if err := waitPhase(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
}
func TestBurstCoreSameCellContentionAndSerialDefaults(t *testing.T) {
	cfg := Config{Mode: "shared", Instances: 1, Calls: 11, Concurrency: 8, Bursts: 3, BurstPause: time.Millisecond, IdleAfter: time.Millisecond, PayloadBytes: 64, StateBytes: 4096, Timeout: 5 * time.Second}
	r, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !r.CleanupVerified || !r.IsolationVerified || len(r.Bursts) != 3 || r.Idle == nil {
		t.Fatal("incomplete burst proof")
	}
	total, wall := 0, int64(0)
	for _, b := range r.Bursts {
		total += b.Calls
		wall += b.CallsWallNs
		if b.Memory.Timestamp.IsZero() || b.GuestMemory != nil {
			t.Fatal("phase memory/scope")
		}
	}
	if total != 11 || wall != r.CallsWallNs || r.Idle.Memory.Timestamp.IsZero() {
		t.Fatal("wrong totals")
	}
	cfg.Concurrency = 0
	cfg.Bursts = 0
	cfg.IdleAfter = 0
	r, err = Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.Config.Concurrency != 1 || r.Config.Bursts != 1 || len(r.Bursts) != 1 || r.Idle != nil {
		t.Fatal("serial defaults changed")
	}
}
func TestRunCancellationDuringPauseAndIdleCleansFixture(t *testing.T) {
	for _, phase := range []string{"pause", "idle"} {
		t.Run(phase, func(t *testing.T) {
			temporary := t.TempDir()
			t.Setenv("TMPDIR", temporary)
			cfg := Config{Mode: "shared", Instances: 1, Calls: 2, PayloadBytes: 1, Timeout: 300 * time.Millisecond}
			if phase == "pause" {
				cfg.Bursts = 2
				cfg.BurstPause = time.Second
			} else {
				cfg.IdleAfter = 5 * time.Second
			}
			report, err := Run(context.Background(), cfg)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("deadline not observed", err)
			}
			if len(report.Bursts) != 1 {
				t.Fatalf("did not reach %s phase: bursts=%d", phase, len(report.Bursts))
			}
			files, err := os.ReadDir(temporary)
			if err != nil || len(files) != 0 {
				t.Fatal("temporary module survived cancellation", files, err)
			}
		})
	}
}
func TestRetainedBufferBaselineMismatchRejected(t *testing.T) {
	if verifyRetainedBuffers([]GuestMemoryStats{{RetainedBuffers: 3}}, []GuestMemoryStats{{RetainedBuffers: 2}}) == nil {
		t.Fatal("leak accepted")
	}
	if verifyRetainedBuffers(nil, []GuestMemoryStats{{RetainedBuffers: 2}}) == nil {
		t.Fatal("missing instance accepted")
	}
}
