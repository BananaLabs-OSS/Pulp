package run

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

func controlBoundFixture(t *testing.T, cap ext.Capability) (*cellRuntime, *host.Registry) {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, "cell.wasm")
	if e := os.WriteFile(p, multiHostLifecycleWASM, 0600); e != nil {
		t.Fatal(e)
	}
	spec := &manifest.CellSpec{Name: "effects", WASMPath: p, Capabilities: []string{cap.Name}}
	scope := mustScope(t, "control-test", "one", "effects", "primary")
	reg := host.NewRegistry()
	reg.Gated(cap)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cell, e := host.LoadScoped(ctx, spec, reg, nil, slog.Default(), scope)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = cell.Close(context.Background()) })
	return &cellRuntime{spec: spec, scope: scope, cell: cell, registry: reg, ctx: ctx, cancel: cancel, events: make(chan routedEvent), declared: map[string]bool{cap.Name: true}, configBytes: []byte("requires missing guest memory")}, reg
}
func TestActualGuestControlCloseDeduplicatesBoundHookAndPreservesUntrackedHook(t *testing.T) {
	guest, native := 0, 0
	cap := ext.Capability{Name: "control.actual.bound", Provider: "synthetic", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return nil }, TeardownCell: func(context.Context, string) error { guest++; return nil }}
	rt, _ := controlBoundFixture(t, cap)
	legacy := ext.Capability{Name: "control.untracked.native", TeardownCell: func(context.Context, string) error { native++; return nil }}
	rt.declared[legacy.Name] = true
	ops := &runtimeOps{runtimes: map[string]*cellRuntime{"effects": rt}, allCaps: []ext.Capability{cap, legacy}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if e := ops.shutdownCell("effects"); e != nil {
		t.Fatal(e)
	}
	if guest != 1 || native != 1 {
		t.Fatalf("bound/untracked hooks=%d/%d", guest, native)
	}
}
func TestActualGuestControlCleanupFailureRetainsCellUntilRetry(t *testing.T) {
	calls := 0
	fail := true
	cap := ext.Capability{Name: "control.actual.retry", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return nil }, TeardownCell: func(context.Context, string) error {
		calls++
		if fail {
			return errors.New("synthetic cleanup unavailable")
		}
		return nil
	}}
	rt, _ := controlBoundFixture(t, cap)
	ops := &runtimeOps{runtimes: map[string]*cellRuntime{"effects": rt}, allCaps: []ext.Capability{cap}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if e := ops.shutdownCell("effects"); e == nil || rt.cell == nil || ops.stopped["effects"] {
		t.Fatal("failed cleanup lost retryable cell ownership")
	}
	fail = false
	if e := ops.shutdownCell("effects"); e != nil {
		t.Fatal(e)
	}
	if calls != 2 || rt.cell != nil {
		t.Fatal("cleanup retry repeated/dropped actual hook")
	}
}
func TestActualGuestReplacementRetiresOldBindingBeforeSameScopeRegister(t *testing.T) {
	for _, reload := range []bool{false, true} {
		t.Run(map[bool]string{false: "crash", true: "control-reload"}[reload], func(t *testing.T) {
			var order []string
			cap := ext.Capability{Name: "control.actual.order", Register: func(wazero.HostModuleBuilder, ext.Cell) error { order = append(order, "register"); return nil }, TeardownCell: func(context.Context, string) error { order = append(order, "retire"); return nil }}
			rt, reg := controlBoundFixture(t, cap)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			if reload {
				ops := &runtimeOps{runtimes: map[string]*cellRuntime{"effects": rt}, allCaps: []ext.Capability{cap}, registry: reg, parentCtx: context.Background(), logger: logger}
				if e := ops.reloadCell("effects"); e == nil {
					t.Fatal("minimal replacement unexpectedly initialized")
				}
			} else {
				if reinstantiateCell(rt, logger) {
					t.Fatal("minimal replacement unexpectedly initialized")
				}
			}
			if !reflect.DeepEqual(order, []string{"register", "retire", "register", "retire"}) {
				t.Fatalf("replacement lost actual binding order: %v", order)
			}
		})
	}
}

func TestActualGuestPartialApplicationCleanupRemainsRetryableBeforeStarted(t *testing.T) {
	fail := true
	attempts := 0
	cap := ext.Capability{Name: "control.partial.application", Register: func(wazero.HostModuleBuilder, ext.Cell) error { return errors.New("synthetic partial binding") }, TeardownCell: func(context.Context, string) error {
		attempts++
		if fail {
			return errors.New("synthetic cleanup unavailable")
		}
		return nil
	}}
	root := t.TempDir()
	path := filepath.Join(root, "partial.wasm")
	if e := os.WriteFile(path, multiHostLifecycleWASM, 0600); e != nil {
		t.Fatal(e)
	}
	reg := host.NewRegistry()
	reg.Gated(cap)
	scope := mustScope(t, "partial-app", "one", "effects", "primary")
	cell, err := host.LoadScoped(context.Background(), &manifest.CellSpec{Name: "effects", WASMPath: path, Capabilities: []string{cap.Name}}, reg, nil, slog.Default(), scope)
	if err == nil || cell == nil {
		t.Fatal("test did not retain actual failed binding")
	}
	runtime := &applicationRuntime{application: HostedApplication{Identity: ApplicationIdentity{ApplicationID: "partial-app", InstanceID: "one"}}, config: ScopedApplicationRuntimeFactoryConfig{Logger: slog.Default()}, runtimes: map[string]*cellRuntime{"effects": {cell: cell, cancel: func() {}, events: make(chan routedEvent)}}}
	if e := runtime.Shutdown(context.Background()); e == nil || len(runtime.runtimes) != 1 {
		t.Fatal("not-started runtime forgot failed guest cleanup")
	}
	if e := runtime.Start(context.Background()); e == nil || len(runtime.runtimes) != 1 {
		t.Fatal("new Start overwrote retained failed application")
	}
	fail = false
	if e := runtime.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if len(runtime.runtimes) != 0 || attempts != 3 {
		t.Fatalf("partial application retry did not retire exact guest: attempts=%d", attempts)
	}
}
