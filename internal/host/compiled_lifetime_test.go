//go:build linux && (amd64 || arm64)

package host

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

// The shared engine belongs to the process-wide cache. Run alone so its
// pinned wazero 1.11 reference counts cannot include unrelated test activity.
func TestDirectCompiledLifetime(t *testing.T) {
	if os.Getenv("PULP_COMPILED_LIFETIME_CHILD") != "true" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestDirectCompiledLifetime$", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), "PULP_COMPILED_LIFETIME_CHILD=true", "PULP_WAZERO_CACHE="+t.TempDir())
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("lifetime regression: %v\n%s", err, output)
		}
		return
	}
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	path := filepath.Join(t.TempDir(), "reactor.wasm")
	if err := os.WriteFile(path, memoryReactorWASM(), 0600); err != nil {
		t.Fatal(err)
	}
	load := func(name string) *Cell {
		c, err := Load(ctx, &manifest.CellSpec{Name: name, WASMPath: path}, nil, nil, logger)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(ctx) })
		return c
	}
	baseline := compiledCacheEntries(t)
	first, sibling := load("first"), load("sibling")
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sibling.stepFn.Call(ctx); err != nil {
		t.Fatalf("closed sibling invalidated live instance: %v", err)
	}
	if err := sibling.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := compiledCacheEntries(t); got != baseline {
		t.Fatalf("closed reactor remains in shared engine: got %d want %d", got, baseline)
	}
	reloaded := load("reloaded")
	if _, err := reloaded.stepFn.Call(ctx); err != nil {
		t.Fatal(err)
	}
	// Even retained closed Cell values must not retain guest function engines.
	reloaded.snapshotFn, reloaded.restoreFn = reloaded.stepFn, reloaded.stepFn
	reloaded.snapshotErrorPtrFn, reloaded.snapshotErrorLenFn = reloaded.stepFn, reloaded.stepFn
	reloaded.restoreErrorPtrFn, reloaded.restoreErrorLenFn = reloaded.stepFn, reloaded.stepFn
	if err := reloaded.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if reloaded.snapshotFn != nil || reloaded.restoreFn != nil || reloaded.snapshotErrorPtrFn != nil || reloaded.snapshotErrorLenFn != nil || reloaded.restoreErrorPtrFn != nil || reloaded.restoreErrorLenFn != nil {
		t.Fatal("closed cell retains snapshot function engines")
	}
	// Valid Wasm with missing lifecycle exports must also release compilation.
	if err := os.WriteFile(path, []byte{0, 97, 115, 109, 1, 0, 0, 0}, 0600); err != nil {
		t.Fatal(err)
	}
	before := compiledCacheEntries(t)
	if c, err := Load(ctx, &manifest.CellSpec{Name: "invalid-abi", WASMPath: path}, nil, nil, logger); err == nil {
		_ = c.Close(ctx)
		t.Fatal("missing ABI accepted")
	}
	if got := compiledCacheEntries(t); got != before {
		t.Fatalf("failed load retained compiled code: %d -> %d", before, got)
	}
	if err := os.WriteFile(path, memoryReactorWASM(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, &manifest.CellSpec{Name: "invalid-capability", WASMPath: path, Capabilities: []string{"missing"}}, NewRegistry(), nil, logger); err == nil || !strings.Contains(err.Error(), "bind capabilities") {
		t.Fatalf("expected binding failure: %v", err)
	}
	if got := compiledCacheEntries(t); got != before {
		t.Fatalf("binding failure retained compiled code: %d -> %d", before, got)
	}
	if err := os.WriteFile(path, trappingStartReactor(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(ctx, &manifest.CellSpec{Name: "trapping-start", WASMPath: path}, nil, nil, logger); err == nil || !strings.Contains(err.Error(), "instantiate wasm") {
		t.Fatalf("expected instantiation failure: %v", err)
	}
	if got := compiledCacheEntries(t); got != before {
		t.Fatalf("instantiation failure retained compiled code: %d -> %d", before, got)
	}
}

func trappingStartReactor() []byte {
	wasm := []byte{0, 97, 115, 109, 1, 0, 0, 0, 1, 5, 1, 96, 0, 1, 127, 3, 2, 1, 0}
	exports := []byte{4}
	for _, name := range []string{"pulp_init", "pulp_step", "pulp_shutdown", "_initialize"} {
		exports = append(exports, byte(len(name)))
		exports = append(exports, name...)
		exports = append(exports, 0, 0)
	}
	wasm = append(wasm, 7, byte(len(exports)))
	wasm = append(wasm, exports...)
	return append(wasm, 10, 5, 1, 3, 0, 0, 11) // unreachable start function
}

// Reflection reads only map lengths, never code or guest data. Keep this test
// coupled to the pinned engine layout so upgrades require an explicit review.
func compiledCacheEntries(t *testing.T) int {
	t.Helper()
	cache := reflect.ValueOf(sharedWazeroCache())
	if cache.Kind() != reflect.Pointer {
		t.Fatal("persistent cache unavailable")
	}
	engines := cache.Elem().FieldByName("engs")
	if engines.Kind() != reflect.Array {
		t.Fatal("review wazero cache layout")
	}
	total := 0
	for i := 0; i < engines.Len(); i++ {
		e := engines.Index(i)
		if e.IsNil() {
			continue
		}
		m := e.Elem().Elem().FieldByName("compiledModules")
		if m.Kind() != reflect.Map {
			t.Fatal("review wazero engine layout")
		}
		total += m.Len()
	}
	return total
}
