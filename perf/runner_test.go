package perf

import (
	"context"
	"testing"
	"time"
)

func TestRunPrivateInstancesAndCleanup(t *testing.T) {
	for _, mode := range []string{"isolated", "shared"} {
		t.Run(mode, func(t *testing.T) {
			report, err := Run(context.Background(), Config{Mode: mode, Instances: 3, Calls: 1000, PayloadBytes: 4096, StateBytes: 65536, Timeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if !report.IsolationVerified || !report.CleanupVerified {
				t.Fatal("instance isolation/cleanup not verified")
			}
			if len(report.LoadNs) != 3 || len(report.InitNs) != 3 || report.Latency.P50Ns <= 0 || report.Latency.P99Ns < report.Latency.P50Ns {
				t.Fatalf("incomplete timings: %+v", report)
			}
			if mode == "shared" && (report.CacheCompilations == nil || *report.CacheCompilations != 1 || report.CacheEntries == nil || *report.CacheEntries != 1) {
				t.Fatal("identical import-free instances did not share compilation")
			}
			if mode == "isolated" && report.CacheCompilations != nil {
				t.Fatal("isolated cache count must be unavailable")
			}
		})
	}
}

func TestRunRejectsUnboundedWorkAndCancellation(t *testing.T) {
	base := Config{Mode: "shared", Instances: 1, Calls: 1, Timeout: time.Second}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.Mode = "fusion" }, func(c *Config) { c.Instances = 17 }, func(c *Config) { c.Calls = 1000001 },
		func(c *Config) { c.PayloadBytes = 1<<20 + 1 }, func(c *Config) { c.StateBytes = 32<<20 + 1 },
		func(c *Config) { c.Instances = 16; c.StateBytes = 32 << 20 }, func(c *Config) { c.Timeout = 0 },
		func(c *Config) { c.Instances = 16; c.StateBytes = (16 << 20) - 65535 },
	} {
		cfg := base
		mutate(&cfg)
		if _, err := Run(context.Background(), cfg); err == nil {
			t.Fatalf("accepted unbounded config %+v", cfg)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, base); err == nil {
		t.Fatal("accepted cancelled context")
	}
}

func TestLatencyNearestRank(t *testing.T) {
	samples := make([]int64, 100)
	for i := range samples {
		samples[i] = int64(100 - i)
	}
	got := summarizeLatency(samples)
	if got != (Latency{P50Ns: 50, P95Ns: 95, P99Ns: 99, MaxNs: 100}) {
		t.Fatal(got)
	}
	if summarizeLatency(nil) != (Latency{}) {
		t.Fatal("empty sample")
	}
}
