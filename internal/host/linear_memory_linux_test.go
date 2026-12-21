//go:build linux && (amd64 || arm64)

package host

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/experimental"
)

func TestGuestMappedMemoryGrowthAndRelease(t *testing.T) {
	for _, kind := range []string{"mapped", "heap-fallback"} {
		t.Run(kind, func(t *testing.T) {
			var memory experimental.LinearMemory = &heapGuestMemory{buffer: make([]byte, 3*65536)}
			if kind == "mapped" {
				memory = allocateGuestMemory(65536, 3*65536)
				if _, ok := memory.(*mappedGuestMemory); !ok {
					t.Fatal("test requires a successful mapping")
				}
			}
			defer memory.Free()
			first := memory.Reallocate(65536)
			first[0], first[len(first)-1] = 42, 91
			grown := memory.Reallocate(3 * 65536)
			if &first[0] != &grown[0] || grown[0] != 42 || grown[65535] != 91 || cap(first) != len(first) {
				t.Fatal("growth moved memory, lost data, or exposed uncommitted capacity")
			}
			for _, value := range grown[65536:] {
				if value != 0 {
					t.Fatal("new pages were not zero-filled")
				}
			}
			if memory.Reallocate(3*65536+1) != nil || memory.Reallocate(65536)[0] != 42 {
				t.Fatal("failed growth changed memory or exceeded the maximum")
			}
			memory.Free()
			memory.Free()
			if memory.Reallocate(0) != nil {
				t.Fatal("closed memory was reused")
			}
		})
	}
}

// A tiny reactor with one-page initial memory, a three-page maximum, and
// no-op lifecycle exports. This exercises the actual loaders and memory.grow.
func memoryReactorWASM() []byte {
	wasm := []byte{0, 97, 115, 109, 1, 0, 0, 0,
		1, 5, 1, 96, 0, 1, 127,
		3, 2, 1, 0,
		5, 4, 1, 1, 1, 3}
	exports := []byte{4}
	for _, name := range []string{"pulp_init", "pulp_step", "pulp_shutdown", "memory"} {
		exports = append(exports, byte(len(name)))
		exports = append(exports, name...)
		kind := byte(0)
		if name == "memory" {
			kind = 2
		}
		exports = append(exports, kind, 0)
	}
	wasm = append(wasm, 7, byte(len(exports)))
	wasm = append(wasm, exports...)
	return append(wasm, 10, 6, 1, 4, 0, 65, 0, 11)
}

func TestGuestMappedMemoryBothLoadersAndIsolation(t *testing.T) {
	t.Setenv("PULP_LINEAR_MEMORY_MMAP", "true")
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.wasm")
	if err := os.WriteFile(path, memoryReactorWASM(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cached := range []bool{false, true} {
		rt := wazero.NewRuntime(ctx)
		defer rt.Close(ctx)
		cache := NewModuleCache()
		defer cache.Close(ctx)
		scope, err := cache.NewScope(rt, ModuleRuntimeConfig{Fingerprint: "memory-test"})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"first", "second"} {
			placement, err := ext.NewScope("fixture", "primary", name, "primary")
			if err != nil {
				t.Fatal(err)
			}
			spec := &manifest.CellSpec{Name: name, WASMPath: path}
			var cell *Cell
			if cached {
				cell, err = LoadScopedCached(ctx, spec, nil, nil, nil, placement, scope)
			} else {
				cell, err = LoadScoped(ctx, spec, nil, nil, slog.Default(), placement)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer cell.Close(ctx)
			memory := cell.module.Memory()
			before, _ := memory.Read(0, 1)
			if before[0] != 0 {
				t.Fatal("separate instance inherited guest data")
			}
			before[0] = 97
			if pages, ok := memory.Grow(2); !ok || pages != 1 {
				t.Fatalf("grow: %d, %v", pages, ok)
			}
			after, _ := memory.Read(0, 1)
			if &before[0] != &after[0] || after[0] != 97 {
				t.Fatal("loader did not preserve a stable backing address")
			}
			if _, ok := memory.Grow(1); ok || memory.Size() != 3*65536 {
				t.Fatal("memory.grow exceeded the guest maximum")
			}
		}
	}
}

func TestGuestMappedMemoryRuntimeCloseReleasesReservation(t *testing.T) {
	ctx := context.Background()
	var memories []*mappedGuestMemory
	ctx = experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(func(capacity, maximum uint64) experimental.LinearMemory {
		memory := allocateGuestMemory(capacity, maximum).(*mappedGuestMemory)
		memories = append(memories, memory)
		return memory
	}))
	rt := wazero.NewRuntime(ctx)
	defer rt.Close(ctx)
	module, err := rt.Instantiate(ctx, memoryReactorWASM())
	if err != nil {
		t.Fatal(err)
	}
	if len(memories) != 1 {
		t.Fatalf("reservations: %d", len(memories))
	}
	if err := module.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !memories[0].closed || memories[0].buffer != nil {
		t.Fatal("module close leaked its mapping")
	}
}

func TestGuestMappedMemoryOptIn(t *testing.T) {
	ctx := context.Background()
	for _, setting := range []string{"", "false", "invalid"} {
		t.Setenv("PULP_LINEAR_MEMORY_MMAP", setting)
		if withGuestMemoryAllocator(ctx) != ctx {
			t.Fatalf("allocator changed without opt-in: %q", setting)
		}
	}
}
