package host

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
)

type moduleCacheBlockedCompileRuntime struct {
	wazero.Runtime
	started    chan struct{}
	resume     chan struct{}
	calls      atomic.Uint32
	firstError error
}

func (r *moduleCacheBlockedCompileRuntime) CompileModule(ctx context.Context, blob []byte) (wazero.CompiledModule, error) {
	if r.calls.Add(1) == 1 {
		close(r.started)
		select {
		case <-r.resume:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if r.firstError != nil {
			return nil, r.firstError
		}
	}
	return r.Runtime.CompileModule(ctx, blob)
}

func TestModuleCacheEvictedCompileCannotRemoveReplacement(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		name := "compiled"
		if failFirst {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			runtime := &moduleCacheBlockedCompileRuntime{Runtime: wazero.NewRuntime(ctx), started: make(chan struct{}), resume: make(chan struct{})}
			defer runtime.Close(context.Background())
			if failFirst {
				runtime.firstError = errors.New("first compile fixture failure")
			}
			cache := NewModuleCache()
			defer cache.Close(context.Background())
			scope, err := cache.NewScope(runtime, ModuleRuntimeConfig{Fingerprint: "same-runtime-and-configuration"})
			if err != nil {
				t.Fatal(err)
			}
			first := make(chan error, 1)
			go func() {
				lease, err := scope.Acquire(ctx, counterWASM)
				if lease != nil {
					_ = lease.Close(ctx)
				}
				first <- err
			}()
			select {
			case <-runtime.started:
			case <-ctx.Done():
				t.Fatal("compile did not start")
			}
			if err = scope.Evict(ctx, counterWASM); err != nil {
				t.Fatal(err)
			}
			replacement, err := scope.Acquire(ctx, counterWASM)
			if err != nil {
				t.Fatal(err)
			}
			defer replacement.Close(context.Background())
			close(runtime.resume)
			select {
			case err = <-first:
				if failFirst && err == nil {
					t.Fatal("first compile error was lost")
				}
				if !failFirst && !errors.Is(err, ErrModuleCacheEvicted) {
					t.Fatalf("first lease: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("old compilation did not finish")
			}
			if stats := cache.Stats(); stats.Entries != 1 || stats.Compilations != 2 {
				t.Fatalf("old compilation removed replacement: %+v", stats)
			}
			next, err := scope.Acquire(ctx, counterWASM)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close(context.Background())
			if next.entry != replacement.entry {
				t.Fatal("replacement was not retained")
			}
			instance, err := next.Instantiate(ctx, wazero.NewModuleConfig().WithName(""))
			if err != nil {
				t.Fatal(err)
			}
			defer instance.Close(context.Background())
			got, err := instance.Module().ExportedFunction("inc").Call(ctx)
			if err != nil || len(got) != 1 || got[0] != 1 {
				t.Fatalf("replacement unusable: %v %v", got, err)
			}
		})
	}
}

func TestModuleCacheWarmLeaseSurvivesConcurrentRetirement(t *testing.T) {
	ctx := context.Background()
	runtime := wazero.NewRuntime(ctx)
	defer runtime.Close(ctx)
	cache := NewModuleCache()
	defer cache.Close(ctx)
	scope, err := cache.NewScope(runtime, ModuleRuntimeConfig{Fingerprint: "private-runtime"})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := scope.Acquire(ctx, counterWASM)
	if err != nil {
		t.Fatal(err)
	}
	if err = initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	warm, err := scope.Acquire(ctx, counterWASM)
	if err != nil {
		t.Fatal(err)
	}
	defer warm.Close(ctx)
	retired := make(chan error, 2)
	go func() { retired <- scope.Evict(ctx, counterWASM) }()
	go func() { retired <- cache.Close(ctx) }()
	for range 2 {
		if err = <-retired; err != nil {
			t.Fatal(err)
		}
	}
	instance, err := warm.Instantiate(ctx, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		t.Fatal("retirement freed a warm lease", err)
	}
	defer instance.Close(ctx)
	got, err := instance.Module().ExportedFunction("inc").Call(ctx)
	if err != nil || len(got) != 1 || got[0] != 1 {
		t.Fatalf("retired lease instance: %v %v", got, err)
	}
	if _, err = scope.Acquire(ctx, counterWASM); !errors.Is(err, ErrModuleCacheClosed) {
		t.Fatalf("closed cache admitted work: %v", err)
	}
}

func TestModuleCacheWarmLeaseHonorsCanceledContext(t *testing.T) {
	ctx := context.Background()
	runtime := wazero.NewRuntime(ctx)
	defer runtime.Close(ctx)
	cache := NewModuleCache()
	defer cache.Close(ctx)
	scope, err := cache.NewScope(runtime, ModuleRuntimeConfig{Fingerprint: "private-runtime"})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := scope.Acquire(ctx, counterWASM)
	if err != nil {
		t.Fatal(err)
	}
	if err = initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if lease, err := scope.Acquire(canceled, counterWASM); !errors.Is(err, context.Canceled) {
		if lease != nil {
			_ = lease.Close(ctx)
		}
		t.Fatalf("canceled warm acquire: %v", err)
	}
	if stats := cache.Stats(); stats.Compilations != 1 || stats.Entries != 1 {
		t.Fatalf("cancellation damaged cache: %+v", stats)
	}
}
