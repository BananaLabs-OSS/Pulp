package perf_test

import (
	"bytes"
	"context"
	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/perf"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// This allocation-only comparison deliberately changes only function-handle
// lookup. Both variants use the same raw WASM ABI, copies and seven allocator/
// free calls as Cell.Call. It does not modify Pulp's production call path.
func rawFixtureRoundTrip(ctx context.Context, m api.Module, cached bool) func() {
	alloc, free, onCall := m.ExportedFunction("pulp_alloc"), m.ExportedFunction("pulp_free"), m.ExportedFunction("pulp_on_call")
	payload := bytes.Repeat([]byte{0x5a}, 64)
	return func() {
		allocate := func(n uint64) uint32 {
			fn := alloc
			if !cached {
				fn = m.ExportedFunction("pulp_alloc")
			}
			v, e := fn.Call(ctx, n)
			if e != nil {
				panic(e)
			}
			return uint32(v[0])
		}
		release := func(p, n uint32) {
			fn := free
			if !cached {
				fn = m.ExportedFunction("pulp_free")
			}
			if _, e := fn.Call(ctx, uint64(p), uint64(n)); e != nil {
				panic(e)
			}
		}
		name, args, out := allocate(9), allocate(64), allocate(8)
		if !m.Memory().Write(name, []byte("perf.echo")) || !m.Memory().Write(args, payload) {
			panic("write failed")
		}
		v, e := onCall.Call(ctx, uint64(name), 9, uint64(args), 64, uint64(out), uint64(out+4))
		if e != nil || v[0] != 0 {
			panic("fixture call failed")
		}
		resultPtr, _ := m.Memory().ReadUint32Le(out)
		resultLen, _ := m.Memory().ReadUint32Le(out + 4)
		result, ok := m.Memory().Read(resultPtr, resultLen)
		copied := append([]byte(nil), result...)
		if !ok || !bytes.Equal(copied, payload) {
			panic("echo failed")
		}
		release(resultPtr, resultLen)
		release(out, 8)
		release(args, 64)
		release(name, 9)
	}
}
func TestExportedFunctionLookupAllocationEvidence(t *testing.T) {
	ctx := context.Background()
	r := wazero.NewRuntime(ctx)
	defer r.Close(ctx)
	b, e := perf.SyntheticModule(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	m, e := r.Instantiate(ctx, b)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close(ctx)
	if _, e = m.ExportedFunction("pulp_init").Call(ctx, 0, 0); e != nil {
		t.Fatal(e)
	}
	lookup, cached := rawFixtureRoundTrip(ctx, m, false), rawFixtureRoundTrip(ctx, m, true)
	lookupAllocs := testing.AllocsPerRun(50, lookup)
	cachedAllocs := testing.AllocsPerRun(50, cached)
	measure := func(call func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for i := 0; i < 50; i++ {
			call()
		}
		runtime.ReadMemStats(&after)
		return (after.TotalAlloc - before.TotalAlloc) / 50
	}
	lookupBytes, cachedBytes := measure(lookup), measure(cached)
	t.Logf("same raw ABI64B: repeated lookup %.0f allocs/op %d B/op; cached handles %.0f allocs/op %d B/op", lookupAllocs, lookupBytes, cachedAllocs, cachedBytes)
	if lookupAllocs <= cachedAllocs || lookupBytes <= cachedBytes {
		t.Fatal("expected repeated exported lookup to allocate more than cached handles")
	}
}
func TestCellCallAllocationEvidence(t *testing.T) {
	ctx := context.Background()
	wasm, e := perf.SyntheticModule(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(t.TempDir(), "alloc.wasm")
	if e = os.WriteFile(file, wasm, 0600); e != nil {
		t.Fatal(e)
	}
	placement, e := ext.NewScope("perf", "allocation", "fixture", "primary")
	if e != nil {
		t.Fatal(e)
	}
	c, e := host.LoadScoped(ctx, &manifest.CellSpec{Name: "fixture", WASMPath: file}, nil, &host.Limits{DisableHostEnvironment: true, Interruptible: true, MaxMemoryPages: 2, CallTimeout: time.Second}, slog.New(slog.NewTextHandler(io.Discard, nil)), placement)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close(ctx)
	if e = c.Init(ctx, nil); e != nil {
		t.Fatal(e)
	}
	payload := bytes.Repeat([]byte{0x5a}, 64)
	call := func() {
		got, e := c.Call(ctx, "perf.echo", payload)
		if e != nil || !bytes.Equal(got, payload) {
			panic("actual loader echo failed")
		}
	}
	allocs := testing.AllocsPerRun(20, call)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 20; i++ {
		call()
	}
	runtime.ReadMemStats(&after)
	t.Logf("actual Cell.Call64B interruptible=true: %.0f allocs/op %d B/op", allocs, (after.TotalAlloc-before.TotalAlloc)/20)
	if bytesPerCall := (after.TotalAlloc - before.TotalAlloc) / 20; bytesPerCall >= 16*1024 {
		t.Fatalf("small warmed call allocated %d bytes; repeated handle creation regression", bytesPerCall)
	}
}
