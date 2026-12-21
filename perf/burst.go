package perf

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"
)

// BurstReport samples memory after all workers and guest-stat queries finish.
// It is a phase observation, not a workload peak or a reclamation guarantee.
type BurstReport struct {
	Index              int                `json:"index"`
	Calls              int                `json:"calls"`
	CallsWallNs        int64              `json:"calls_wall_ns"`
	CallsPerSecond     float64            `json:"calls_per_second"`
	Latency            Latency            `json:"call_latency"`
	HostAllocatedBytes uint64             `json:"host_allocated_bytes_during_calls"`
	HostAllocations    uint64             `json:"host_allocations_during_calls"`
	Memory             MemorySnapshot     `json:"after_burst_memory"`
	GuestMemory        []GuestMemoryStats `json:"after_burst_go_guest_memory"`
}

// IdleReport observes a cancellable idle window without forcing GC or stepping
// guests. Guest-stat sampling afterward itself allocates and may trigger GC.
type IdleReport struct {
	ObservedNs  int64              `json:"observed_idle_ns"`
	Memory      MemorySnapshot     `json:"after_idle_memory"`
	GuestMemory []GuestMemoryStats `json:"after_idle_go_guest_memory"`
}

func burstCount(total, bursts, index int) int {
	n := total / bursts
	if index < total%bursts {
		n++
	}
	return n
}
func waitPhase(ctx context.Context, duration time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if duration == 0 {
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

type burstJob struct {
	index    int
	enqueued time.Time
}

// executeBurst uses at most16 workers and a bounded producer queue. In parallel
// mode latency starts before enqueue, including queue/backpressure and cell-lock
// contention. Verification is outside each latency measurement. Every worker is
// joined on cancellation/error before callers inspect memory or close cells.
func executeBurst(ctx context.Context, offset int, samples []int64, concurrency int, payload []byte, call func(context.Context, int) ([]byte, error)) error {
	invoke := func(ctx context.Context, job burstJob) error {
		result, err := call(ctx, offset+job.index)
		samples[job.index] = time.Since(job.enqueued).Nanoseconds()
		if err != nil {
			return err
		}
		if !bytes.Equal(result, payload) {
			return errors.New("echo payload mismatch")
		}
		return nil
	}
	if concurrency == 1 {
		for index := range samples {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := invoke(ctx, burstJob{index, time.Now()}); err != nil {
				return err
			}
		}
		return nil
	}
	if concurrency > len(samples) {
		concurrency = len(samples)
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan burstJob, concurrency)
	var workers sync.WaitGroup
	var once sync.Once
	var firstError error
	for i := 0; i < concurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for job := range jobs {
				if workCtx.Err() != nil {
					return
				}
				if err := invoke(workCtx, job); err != nil {
					once.Do(func() { firstError = err; cancel() })
					return
				}
			}
		}()
	}
produce:
	for index := range samples {
		job := burstJob{index, time.Now()}
		select {
		case jobs <- job:
		case <-workCtx.Done():
			break produce
		}
	}
	close(jobs)
	workers.Wait()
	if firstError != nil {
		return firstError
	}
	return workCtx.Err()
}
func verifyRetainedBuffers(samples, baseline []GuestMemoryStats) error {
	if len(samples) != len(baseline) {
		return errors.New("guest statistics instance count changed")
	}
	for i := range samples {
		if samples[i].RetainedBuffers != baseline[i].RetainedBuffers {
			return errors.New("guest retained call buffers after phase")
		}
	}
	return nil
}
