package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFixtureWASICommandOverridesNativeRaceEnvironment(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "amd64")
	t.Setenv("GOCACHE", "/native-cache")
	cmd := fixtureWASICommand(context.Background(), t.TempDir(), "/fixture.wasm", "/guest-cache")
	expected := map[string]string{"GOOS": "wasip1", "GOARCH": "wasm", "CGO_ENABLED": "0", "GOCACHE": "/guest-cache"}
	counts := map[string]int{}
	for _, item := range cmd.Env {
		key, value, _ := strings.Cut(item, "=")
		if want, ok := expected[key]; ok {
			counts[key]++
			if value != want {
				t.Fatalf("%s=%q, want %q", key, value, want)
			}
		}
	}
	for key := range expected {
		if counts[key] != 1 {
			t.Fatalf("%s appears %d times", key, counts[key])
		}
	}
	if cmd.WaitDelay != 2*time.Second {
		t.Fatal("child pipe cleanup is unbounded")
	}
}

func TestFixtureWASIBuildCacheValidatesAndCreatesDirectory(t *testing.T) {
	fallback := filepath.Join(t.TempDir(), "fallback")
	t.Setenv("PULP_FIXTURE_GO_CACHE", "")
	if got, err := fixtureWASIBuildCache(fallback); err != nil || got != fallback {
		t.Fatal(got, err)
	}
	shared := filepath.Join(t.TempDir(), "shared")
	t.Setenv("PULP_FIXTURE_GO_CACHE", shared)
	if got, err := fixtureWASIBuildCache(fallback); err != nil || got != shared {
		t.Fatal(got, err)
	}
	if info, err := os.Stat(shared); err != nil || !info.IsDir() {
		t.Fatal("shared cache not created", err)
	}
	t.Setenv("PULP_FIXTURE_GO_CACHE", "relative-cache")
	if _, err := fixtureWASIBuildCache(fallback); err == nil {
		t.Fatal("relative shared cache accepted")
	}
	blocked := filepath.Join(t.TempDir(), "regular-file")
	if err := os.WriteFile(blocked, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PULP_FIXTURE_GO_CACHE", blocked)
	if _, err := fixtureWASIBuildCache(fallback); err == nil {
		t.Fatal("non-directory cache accepted")
	}
}

func TestFixtureWASICommandHonorsCancelledBuildContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := fixtureWASICommand(ctx, t.TempDir(), filepath.Join(t.TempDir(), "fixture.wasm"), t.TempDir())
	if _, err := cmd.CombinedOutput(); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled compiler: %v", err)
	}
}

func TestFixtureWASICommandKillsCompilerAtDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cmd := fixtureWASICommand(ctx, t.TempDir(), filepath.Join(t.TempDir(), "fixture.wasm"), t.TempDir())
	cmd.Path = os.Args[0]
	cmd.Args = []string{os.Args[0], "-test.run=^TestFixtureCompilerSleepHelper$"}
	cmd.Env = append(cmd.Env, "PULP_FIXTURE_COMPILER_HELPER=1")
	started := time.Now()
	_, err := cmd.CombinedOutput()
	if err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("compiler not stopped by deadline: %v / %v", err, ctx.Err())
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("compiler teardown exceeded bound: %s", elapsed)
	}
}

func TestFixtureCompilerSleepHelper(t *testing.T) {
	if os.Getenv("PULP_FIXTURE_COMPILER_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}
