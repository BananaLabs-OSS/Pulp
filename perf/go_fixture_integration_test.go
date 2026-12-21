package perf

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestGoFixtureActualLoadersAndGuestStats(t *testing.T) {
	if testing.Short() {
		t.Skip("Go reactor build and real runtime integration")
	}
	module := os.Getenv("PULP_PERF_TEST_GO_WASM")
	if module == "" {
		module = filepath.Join(t.TempDir(), "perf-go-cell.wasm")
		buildCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		compiler := filepath.Join(runtime.GOROOT(), "bin", "go")
		if runtime.GOOS == "windows" {
			compiler += ".exe"
		}
		command := exec.CommandContext(buildCtx, compiler, "build", "-buildmode=c-shared", "-trimpath", "-buildvcs=false", "-o", module, ".")
		command.Dir = filepath.Join("..", "testdata", "perf-go-cell")
		command.Env = []string{"GOROOT=" + runtime.GOROOT(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOMAXPROCS=2"}
		cache := os.Getenv("GOCACHE")
		if cache == "" {
			cache = filepath.Join(t.TempDir(), "go-cache")
		}
		command.Env = append(command.Env, "GOCACHE="+cache)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build standalone Go fixture: %v\n%s", err, output)
		}
	}
	for i, mode := range []string{"isolated", "shared"} {
		t.Run(mode, func(t *testing.T) {
			gc := 100
			if i == 1 {
				gc = 20
			}
			report, err := Run(context.Background(), Config{Workload: "go", ModulePath: module, Mode: mode, Instances: 2, Calls: 100, PayloadBytes: 1024, StateBytes: 65536, GuestGOGC: &gc, Timeout: 30 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if !report.CleanupVerified || !report.IsolationVerified || report.GuestMemory == nil || len(report.GuestMemory.AfterCalls) != 2 {
				t.Fatal("incomplete Go workload verification")
			}
			for j, stats := range report.GuestMemory.AfterCalls {
				if stats.GOGCPercent != gc || stats.StateBytes != 65536 || stats.HeapSysBytes == 0 || stats.RetainedBuffers != report.GuestMemory.AfterInit[j].RetainedBuffers {
					t.Fatalf("incorrect guest statistics: %+v", stats)
				}
			}
		})
	}
}
