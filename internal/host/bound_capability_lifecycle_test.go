package host

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

func boundLifecycleSpec(t *testing.T, name string, caps ...string) *manifest.CellSpec {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cell.wasm")
	if e := os.WriteFile(p, minimalPulpLifecycleWASM, 0600); e != nil {
		t.Fatal(e)
	}
	return &manifest.CellSpec{Name: name, WASMPath: p, Capabilities: caps}
}
func boundLifecycleScope(t *testing.T, app, instance, cell, placement string) ext.Scope {
	t.Helper()
	s, e := ext.NewScope(app, instance, cell, placement)
	if e != nil {
		t.Fatal(e)
	}
	return s
}

func TestBoundGuestCloseRetiresOnlyActualRegisterScopes(t *testing.T) {
	ctx := context.Background()
	live := map[string]bool{}
	closes := map[string]int{}
	stubs := 0
	scopeTeardown := 0
	cap := Capability{Name: "tracked", Provider: "synthetic", Register: func(_ wazero.HostModuleBuilder, c ext.Cell) error { live[ext.CellIDOf(c)] = true; return nil }, TeardownCell: func(_ context.Context, id string) error { delete(live, id); closes[id]++; return nil }, TeardownScope: func(context.Context, ext.Scope) error { scopeTeardown++; return nil }}
	reg := &Registry{gated: map[string]Capability{"tracked": cap, "stub-only": {Name: "stub-only", Stub: func(wazero.HostModuleBuilder, ext.Cell) error { stubs++; return nil }, TeardownCell: func(context.Context, string) error {
		t.Error("unregistered stub acquired teardown ownership")
		return nil
	}}}}
	scopes := []ext.Scope{boundLifecycleScope(t, "sessions", "primary", "effects", "primary"), boundLifecycleScope(t, "other", "primary", "effects", "primary"), boundLifecycleScope(t, "sessions", "blue", "effects", "primary"), boundLifecycleScope(t, "sessions", "primary", "effects", "worker-two"), boundLifecycleScope(t, "sessions", "primary", "physical-fused", "primary")}
	cells := make([]*Cell, 0, len(scopes))
	for _, scope := range scopes {
		c, e := LoadScoped(ctx, boundLifecycleSpec(t, scope.CellID(), "tracked"), reg, nil, slog.Default(), scope)
		if e != nil {
			t.Fatal(e)
		}
		cells = append(cells, c)
	}
	logicalUnbound := boundLifecycleScope(t, "sessions", "primary", "commerce", "primary").RoutingID()
	live[logicalUnbound] = true
	if e := cells[0].Close(ctx); e != nil {
		t.Fatal(e)
	}
	if len(live) != len(scopes) || live[scopes[0].RoutingID()] {
		t.Fatal("closing one actual guest touched foreign/unbound owners")
	}
	if e := cells[0].Close(ctx); e != nil {
		t.Fatal(e)
	}
	if closes[scopes[0].RoutingID()] != 1 {
		t.Fatal("repeated close repeated native teardown")
	}
	for _, c := range cells[1:] {
		if e := c.Close(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if len(live) != 1 || !live[logicalUnbound] || scopeTeardown != 0 || stubs != len(scopes) {
		t.Fatal("manifest/stub/app scope incorrectly swept")
	}
	if !cells[0].OwnsCapabilityTeardown("tracked", "synthetic") {
		t.Fatal("control dedup lost actual binding metadata")
	}
}
func TestBoundGuestPartialRegisterFailureReturnsRetryableCleanup(t *testing.T) {
	attempts := 0
	fail := true
	var recorded ext.Scope
	cap := Capability{Name: "partial", Register: func(_ wazero.HostModuleBuilder, c ext.Cell) error {
		recorded = ext.ScopeOf(c)
		return errors.New("synthetic partial registration")
	}, TeardownCell: func(_ context.Context, id string) error {
		attempts++
		if id != recorded.RoutingID() {
			t.Fatal("wrong partial ownership")
		}
		if fail {
			return errors.New("synthetic cleanup unavailable")
		}
		return nil
	}}
	reg := &Registry{gated: map[string]Capability{"partial": cap}}
	scope := boundLifecycleScope(t, "partial", "one", "effects", "primary")
	cell, err := LoadScoped(context.Background(), boundLifecycleSpec(t, "effects", "partial"), reg, nil, slog.Default(), scope)
	if err == nil || cell == nil || attempts != 1 {
		t.Fatalf("lost partial cleanup custody: cell=%v err=%v attempts=%d", cell != nil, err, attempts)
	}
	if cell.runtime != nil {
		t.Fatal("native cleanup ran before module close")
	}
	fail = false
	if err := cell.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatal("failed hook was not retried")
	}
	if err := cell.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatal("retired hook repeated")
	}
}
func TestBoundGuestModuleCloseFailureDoesNotRetireCapabilities(t *testing.T) {
	calls := 0
	cap := Capability{Name: "tracked", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return nil }, TeardownCell: func(context.Context, string) error { calls++; return nil }}
	reg := &Registry{gated: map[string]Capability{"tracked": cap}}
	c, e := LoadScoped(context.Background(), boundLifecycleSpec(t, "effects", "tracked"), reg, nil, slog.Default(), boundLifecycleScope(t, "close", "one", "effects", "primary"))
	if e != nil {
		t.Fatal(e)
	}
	closer := c.closeModule
	c.closeModule = func(context.Context) error { return errors.New("module not closed") }
	if e := c.Close(context.Background()); e == nil || calls != 0 {
		t.Fatal("failed module close retired live native bindings")
	}
	c.closeModule = closer
	if e := c.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("successful module retry did not retire native state")
	}
}
func TestBoundGuestInitFailureStillOwnsExactClose(t *testing.T) {
	calls := 0
	cap := Capability{Name: "tracked", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return nil }, TeardownCell: func(context.Context, string) error { calls++; return nil }}
	reg := &Registry{gated: map[string]Capability{"tracked": cap}}
	c, e := LoadScoped(context.Background(), boundLifecycleSpec(t, "effects", "tracked"), reg, nil, slog.Default(), boundLifecycleScope(t, "init", "one", "effects", "primary"))
	if e != nil {
		t.Fatal(e)
	}
	if e := c.Init(context.Background(), []byte("requires missing memory")); e == nil {
		t.Fatal("minimal fixture unexpectedly initialized")
	}
	if e := c.Close(context.Background()); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("init failure lost native ownership")
	}
}
func TestBoundGuestCachedPartialFailurePreservesSharedRuntime(t *testing.T) {
	ctx := context.Background()
	runtime := wazero.NewRuntime(ctx)
	defer runtime.Close(ctx)
	cache := NewModuleCache()
	defer cache.Close(ctx)
	scope, e := cache.NewScope(runtime, ModuleRuntimeConfig{Fingerprint: "bound-failure"})
	if e != nil {
		t.Fatal(e)
	}
	first, e := LoadScopedCached(ctx, boundLifecycleSpec(t, "unrelated"), nil, nil, slog.Default(), boundLifecycleScope(t, "cache", "foreign", "unrelated", "primary"), scope)
	if e != nil {
		t.Fatal(e)
	}
	closed := 0
	reg := &Registry{gated: map[string]Capability{"partial": {Name: "partial", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return errors.New("synthetic bind failure") }, TeardownCell: func(context.Context, string) error { closed++; return nil }}}}
	failed, e := LoadScopedCached(ctx, boundLifecycleSpec(t, "effects", "partial"), reg, nil, slog.Default(), boundLifecycleScope(t, "cache", "one", "effects", "primary"), scope)
	if e == nil || failed != nil || closed != 1 {
		t.Fatal("cached partial binding cleanup failed")
	}
	if runtime.Module("wasi_snapshot_preview1") == nil || first.module.IsClosed() {
		t.Fatal("partial cleanup closed unrelated cached runtime/module")
	}
	if e := first.Close(ctx); e != nil {
		t.Fatal(e)
	}
}
