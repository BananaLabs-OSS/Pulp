package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/tetratelabs/wazero"
)

type fixtureCompilationRuntime interface {
	CompileModule(context.Context, []byte) (wazero.CompiledModule, error)
	Close(context.Context) error
}

func fixturePrecompileRuntime(ctx context.Context) fixtureCompilationRuntime {
	// Match host.LoadScoped(nil limits): default memory pages, noninterruptible,
	// default engine/features, and the exact shared persistent compilation cache.
	return host.NewRuntimeWithPersistentCompilationCache(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(host.DefaultMaxMemoryPages))
}

func precompileFixtureBytes(ctx context.Context, wasm []byte, create func(context.Context) fixtureCompilationRuntime) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	runtime := create(ctx)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, runtime.Close(cleanup))
	}()
	compiled, err := runtime.CompileModule(ctx, wasm)
	if err != nil {
		return fmt.Errorf("compile fixture into host cache: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, compiled.Close(cleanup))
	}()
	return nil
}

func precompileFixtureWASM(t *testing.T, path string) {
	t.Helper()
	wasm, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture for host precompile: %v", err)
	}
	setup, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	started := time.Now()
	t.Logf("fixture host precompile started: %s", path)
	// Compile only: no guest instantiation, host imports, app Init or effects.
	if err := precompileFixtureBytes(setup, wasm, fixturePrecompileRuntime); err != nil {
		t.Fatalf("precompile %s: %v", path, err)
	}
	t.Logf("fixture host precompile completed: %s (%s)", path, time.Since(started).Round(time.Millisecond))
}

func TestFixturePrecompileRejectsCancelledOrMalformedInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	created := false
	if err := precompileFixtureBytes(ctx, nil, func(context.Context) fixtureCompilationRuntime { created = true; return nil }); !errors.Is(err, context.Canceled) || created {
		t.Fatal("cancelled setup reached compiler", err)
	}
	setup, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := precompileFixtureBytes(setup, []byte("invalid wasm"), fixturePrecompileRuntime); err == nil {
		t.Fatal("malformed fixture accepted")
	}
	if err := precompileFixtureBytes(setup, []byte{0, 97, 115, 109, 1, 0, 0, 0}, fixturePrecompileRuntime); err != nil {
		t.Fatal("valid fixture compilation failed", err)
	}
}

type fixtureCompileLifecycleRuntime struct {
	failure                               error
	runtimeClosed, moduleClosed, compiled int
}

func (r *fixtureCompileLifecycleRuntime) CompileModule(context.Context, []byte) (wazero.CompiledModule, error) {
	r.compiled++
	if r.failure != nil {
		return nil, r.failure
	}
	return &fixtureCompileLifecycleModule{owner: r}, nil
}
func (r *fixtureCompileLifecycleRuntime) Close(context.Context) error { r.runtimeClosed++; return nil }

type fixtureCompileLifecycleModule struct {
	wazero.CompiledModule
	owner *fixtureCompileLifecycleRuntime
}

func (m *fixtureCompileLifecycleModule) Close(context.Context) error {
	m.owner.moduleClosed++
	return nil
}

func TestFixturePrecompileAlwaysClosesOwnedRuntimeAndModule(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			runtime := &fixtureCompileLifecycleRuntime{}
			if failed {
				runtime.failure = errors.New("fixture compile rejected")
			}
			err := precompileFixtureBytes(context.Background(), nil, func(context.Context) fixtureCompilationRuntime { return runtime })
			if (err != nil) != failed || runtime.compiled != 1 || runtime.runtimeClosed != 1 {
				t.Fatalf("runtime ownership failed: %+v / %v", runtime, err)
			}
			wantModuleClosed := 1
			if failed {
				wantModuleClosed = 0
			}
			if runtime.moduleClosed != wantModuleClosed {
				t.Fatal("compiled handle ownership failed", runtime.moduleClosed)
			}
		})
	}
}
