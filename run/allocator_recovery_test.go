package run

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

// A minimal guest succeeds once, then its allocator reads beyond its one-page
// memory. Re-instantiation resets that guest state. This reproduces the actual
// production allocator trap without relying on a Go panic or error-string stub.
func allocatorTrapGuest() []byte {
	leb := func(n int) []byte {
		var out []byte
		for n >= 128 {
			out = append(out, byte(n)|128)
			n >>= 7
		}
		return append(out, byte(n))
	}
	wasm := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	section := func(id byte, body []byte) {
		wasm = append(wasm, id)
		wasm = append(wasm, leb(len(body))...)
		wasm = append(wasm, body...)
	}
	// (i32,i32)->i32, ()->i32, (i32)->i32, (i32,i32)->(), (6*i32)->i32.
	section(1, []byte{5, 0x60, 2, 0x7f, 0x7f, 1, 0x7f, 0x60, 0, 1, 0x7f, 0x60, 1, 0x7f, 1, 0x7f, 0x60, 2, 0x7f, 0x7f, 0, 0x60, 6, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f})
	section(3, []byte{6, 0, 0, 1, 2, 3, 4})
	section(5, []byte{1, 0, 1})                   // One memory, minimum one page.
	section(6, []byte{1, 0x7f, 1, 0x41, 0, 0x0b}) // Mutable poisoned flag.
	exports := []byte{7}
	for i, name := range []string{"pulp_init", "pulp_step", "pulp_shutdown", "pulp_alloc", "pulp_free", "pulp_on_call", "memory"} {
		exports = append(exports, byte(len(name)))
		exports = append(exports, name...)
		if i == 6 {
			exports = append(exports, 2, 0)
		} else {
			exports = append(exports, 0, byte(i))
		}
	}
	section(7, exports)
	bodies := [][]byte{
		{0, 0x41, 0, 0x0b}, {0, 0x41, 0, 0x0b}, {0, 0x41, 0, 0x0b},
		// if poisoned: i32.load(65536), which traps; otherwise return 32.
		{0, 0x23, 0, 0x04, 0x40, 0x41, 0x80, 0x80, 0x04, 0x28, 2, 0, 0x1a, 0x0b, 0x41, 32, 0x0b},
		{0, 0x0b},
		// Poison the next allocation; return one MessagePack byte (42) at 256.
		{0, 0x41, 1, 0x24, 0, 0x20, 4, 0x41, 0x80, 2, 0x36, 2, 0, 0x20, 5, 0x41, 1, 0x36, 2, 0, 0x41, 0x80, 2, 0x41, 42, 0x3a, 0, 0, 0x41, 0, 0x0b},
	}
	code := []byte{byte(len(bodies))}
	for _, body := range bodies {
		code = append(code, leb(len(body))...)
		code = append(code, body...)
	}
	section(10, code)
	return wasm
}

func TestAllocatorTrapRecordsProviderBeforeFailedRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allocator.wasm")
	if err := os.WriteFile(path, allocatorTrapGuest(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	spec := &manifest.CellSpec{Name: "allocator", WASMPath: path, Restart: manifest.RestartOnCrash}
	cell, err := host.Load(ctx, spec, nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer cell.Close(ctx)
	if err := cell.Init(ctx, nil); err != nil {
		t.Fatal(err)
	}
	rt := &cellRuntime{ctx: ctx, cell: cell, spec: spec}
	if _, err := callRuntimeProvider(ctx, rt, "probe", nil, logger); err != nil {
		t.Fatal(err)
	}
	// Make recovery fail before a replacement cell can initialize.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := callRuntimeProvider(ctx, rt, "probe", nil, logger); err == nil {
		t.Fatal("expected allocator trap")
	}
	text := logs.String()
	start, failed := strings.Index(text, "cell synchronous call trap; re-instantiating"), strings.Index(text, "re-instantiate: load failed")
	if start < 0 || failed <= start || !strings.Contains(text[start:failed], "provider=probe") || !rt.failed.Load() {
		t.Fatalf("missing provider evidence before failed recovery: %s", text)
	}
}

func TestAllocatorTrapRecreatesCellWithoutReplayingCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allocator.wasm")
	if err := os.WriteFile(path, allocatorTrapGuest(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	spec := &manifest.CellSpec{Name: "allocator", WASMPath: path, Restart: manifest.RestartOnCrash}
	cell, err := host.Load(ctx, spec, nil, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := cell.Init(ctx, nil); err != nil {
		t.Fatal(err)
	}
	rt := &cellRuntime{ctx: ctx, cell: cell, spec: spec}
	defer func() { rt.cell.Close(ctx) }()
	if result, err := callRuntimeProvider(ctx, rt, "probe", nil, logger); err != nil || len(result) != 1 || result[0] != 42 {
		t.Fatalf("initial call: %x, %v", result, err)
	}
	if result, err := callRuntimeProvider(ctx, rt, "probe", nil, logger); err == nil || !strings.Contains(err.Error(), "out of bounds memory access") || result != nil {
		t.Fatalf("failed call was hidden or replayed: %x, %v", result, err)
	}
	if rt.cell == cell {
		t.Fatal("poisoned guest was not replaced")
	}
	if result, err := callRuntimeProvider(ctx, rt, "probe", nil, logger); err != nil || len(result) != 1 || result[0] != 42 {
		t.Fatalf("fresh call did not recover: %x, %v", result, err)
	}
}
