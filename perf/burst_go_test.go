package perf

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestBurstActualGoFixturePreservesBuffers(t *testing.T) {
	module := os.Getenv("PULP_PERF_TEST_GO_WASM")
	if module == "" {
		t.Skip("set PULP_PERF_TEST_GO_WASM to the explicitly built ordinary-Go fixture")
	}
	r, err := Run(context.Background(), Config{Workload: "go", ModulePath: module, Mode: "shared", Instances: 2, Concurrency: 4, Bursts: 3, Calls: 12, PayloadBytes: 64, StateBytes: 4096, BurstPause: time.Millisecond, IdleAfter: 10 * time.Millisecond, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !r.CleanupVerified || !r.IsolationVerified || r.Idle == nil || len(r.Bursts) != 3 {
		t.Fatal("incomplete Go burst proof")
	}
	for _, burst := range r.Bursts {
		if burst.Calls != 4 || len(burst.GuestMemory) != 2 {
			t.Fatal("missing calls/stats")
		}
		if err := verifyRetainedBuffers(burst.GuestMemory, r.GuestMemory.AfterInit); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyRetainedBuffers(r.Idle.GuestMemory, r.GuestMemory.AfterInit); err != nil {
		t.Fatal(err)
	}
}
