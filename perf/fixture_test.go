package perf_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/BananaLabs-OSS/Pulp/perf"
	"github.com/tetratelabs/wazero"
)

func fixtureFile(t *testing.T, state, payload uint32) string {
	t.Helper()
	b, e := perf.SyntheticModule(state, payload)
	if e != nil {
		t.Fatal(e)
	}
	p := filepath.Join(t.TempDir(), "synthetic.wasm")
	if e = os.WriteFile(p, b, 0600); e != nil {
		t.Fatal(e)
	}
	return p
}
func fixtureScope(t *testing.T, id string) ext.Scope {
	t.Helper()
	s, e := ext.NewScope("synthetic", id, "fixture", "primary")
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func fixtureCounter(t *testing.T, c *host.Cell, want uint32) {
	t.Helper()
	b, e := c.Call(context.Background(), "perf.counter", nil)
	if e != nil || len(b) != 4 {
		t.Fatalf("counter=%x err=%v", b, e)
	}
	if got := binary.LittleEndian.Uint32(b); got != want {
		t.Fatalf("counter=%d want%d", got, want)
	}
}
func TestSyntheticModuleDeterminismBoundsAndNoImports(t *testing.T) {
	a, e := perf.SyntheticModule(8192, 1024)
	if e != nil {
		t.Fatal(e)
	}
	b, _ := perf.SyntheticModule(8192, 1024)
	if !bytes.Equal(a, b) {
		t.Fatal("nondeterministic fixture")
	}
	for _, v := range [][2]uint32{{(32 << 20) + 1, 0}, {0, (1 << 20) + 1}, {^uint32(0), ^uint32(0)}} {
		if _, e = perf.SyntheticModule(v[0], v[1]); e == nil {
			t.Fatal("oversize accepted")
		}
	}
	ctx := context.Background()
	r := wazero.NewRuntime(ctx)
	defer r.Close(ctx)
	compiled, e := r.CompileModule(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	defer compiled.Close(ctx)
	if len(compiled.ImportedFunctions()) != 0 || len(compiled.ImportedMemories()) != 0 {
		t.Fatal("fixture imports authority")
	}
	for _, name := range []string{"_initialize", "pulp_init", "pulp_step", "pulp_shutdown", "pulp_alloc", "pulp_free", "pulp_on_call"} {
		if compiled.ExportedFunctions()[name] == nil {
			t.Fatal("missing", name)
		}
	}
}
func TestSyntheticModuleActualLoaderEchoCounterAndArenaReuse(t *testing.T) {
	ctx := context.Background()
	p := fixtureFile(t, 8192, 1024)
	c, e := host.LoadScoped(ctx, &manifest.CellSpec{Name: "fixture", WASMPath: p}, nil, &host.Limits{DisableHostEnvironment: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), fixtureScope(t, "one"))
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close(ctx)
	if e = c.Init(ctx, nil); e != nil {
		t.Fatal(e)
	}
	payload := bytes.Repeat([]byte("x"), 1024)
	for i := 0; i < 200; i++ {
		got, e := c.Call(ctx, "perf.echo", payload)
		if e != nil || !bytes.Equal(got, payload) {
			t.Fatalf("echo%d: %v", i, e)
		}
	}
	fixtureCounter(t, c, 1)
	fixtureCounter(t, c, 2)
	for _, name := range []string{"xxxx.xxxx", "perf.invalid", "unknown"} {
		if _, e = c.Call(ctx, name, nil); e == nil {
			t.Fatal("unknown provider accepted", name)
		}
	}
	if _, e = c.Call(ctx, "perf.echo", make([]byte, 1025)); e == nil {
		t.Fatal("oversize payload accepted")
	}
	if e = c.Init(ctx, nil); e != nil {
		t.Fatal(e)
	}
	fixtureCounter(t, c, 1)
	if e = c.Shutdown(ctx); e != nil {
		t.Fatal(e)
	}
}
func TestSyntheticModuleCachedInstancesRemainIndependent(t *testing.T) {
	ctx := context.Background()
	p := fixtureFile(t, 65536, 128)
	runtime := wazero.NewRuntime(ctx)
	defer runtime.Close(ctx)
	cache := host.NewModuleCache()
	defer cache.Close(ctx)
	scope, e := cache.NewScope(runtime, host.ModuleRuntimeConfig{Fingerprint: "synthetic-fixed"})
	if e != nil {
		t.Fatal(e)
	}
	load := func(id string) *host.Cell {
		c, e := host.LoadScopedCached(ctx, &manifest.CellSpec{Name: "fixture", WASMPath: p}, nil, &host.Limits{DisableHostEnvironment: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), fixtureScope(t, id), scope)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close(ctx) })
		if e = c.Init(ctx, nil); e != nil {
			t.Fatal(e)
		}
		return c
	}
	first, second := load("a"), load("b")
	fixtureCounter(t, first, 1)
	fixtureCounter(t, first, 2)
	fixtureCounter(t, second, 1)
	if cache.Stats().Compilations != 1 {
		t.Fatal("compiled more than once")
	}
	if e = first.Close(ctx); e != nil {
		t.Fatal(e)
	}
	fixtureCounter(t, second, 2)
}
func TestSyntheticModuleTouchesStateAndKeepsFixedMemory(t *testing.T) {
	ctx := context.Background()
	r := wazero.NewRuntime(ctx)
	defer r.Close(ctx)
	b, e := perf.SyntheticModule(65536, 64)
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
	state, ok := m.Memory().Read(4096, 65536)
	if !ok || !bytes.Equal(state, bytes.Repeat([]byte{0x5a}, 65536)) {
		t.Fatal("state not touched")
	}
	before := m.Memory().Size()
	if _, ok = m.Memory().Grow(1); ok {
		t.Fatal("fixture memory can grow")
	}
	if before != m.Memory().Size() {
		t.Fatal("memory changed")
	}
	max, e := perf.SyntheticModule(32<<20, 1<<20)
	if e != nil || len(max) > 4096 {
		t.Fatal("bound fixture generator allocated payload-sized binary", e, len(max))
	}
}
