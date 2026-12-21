package host

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

func admissionKey(data string) compileAdmissionKey {
	return compileAdmissionKey{digest: sha256.Sum256([]byte(data)), config: compileAdmissionConfig{kind: "test-default"}}
}
func waitAdmissionRefs(t *testing.T, c *compileAdmissionCoordinator, key compileAdmissionKey, want uint64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		gate := c.gates[key]
		refs := uint64(0)
		if gate != nil {
			refs = gate.refs
		}
		c.mu.Unlock()
		if refs == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("admission refs=%d want%d", refs, want)
		}
		runtime.Gosched()
	}
}
func admissionEmpty(t *testing.T, c *compileAdmissionCoordinator) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.gates) != 0 {
		t.Fatalf("retained%d idle admission gates", len(c.gates))
	}
}
func TestCompileAdmissionSameKeySerializesEveryOwnCompiler(t *testing.T) {
	var coordinator compileAdmissionCoordinator
	key := admissionKey("same")
	entered := make(chan int, 6)
	release := make(chan struct{})
	done := make(chan error, 6)
	var active atomic.Int32
	var calls [6]atomic.Int32
	for i := 0; i < 6; i++ {
		go func(index int) {
			_, err := coordinator.run(context.Background(), key, func(context.Context) (wazero.CompiledModule, error) {
				if active.Add(1) != 1 {
					t.Error("overlapping same-key compilation")
				}
				calls[index].Add(1)
				entered <- index
				<-release
				active.Add(-1)
				return nil, nil
			})
			done <- err
		}(i)
	}
	waitAdmissionRefs(t, &coordinator, key, 6)
	for i := 0; i < 6; i++ {
		<-entered
		if active.Load() != 1 {
			t.Fatal("incorrect compiler admission")
		}
		release <- struct{}{}
	}
	for i := 0; i < 6; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if calls[i].Load() != 1 {
			t.Fatal("compiler was shared/skipped", i)
		}
	}
	admissionEmpty(t, &coordinator)
}
func TestCompileAdmissionDifferentContentConfigAndDomainsOverlap(t *testing.T) {
	for _, name := range []string{"content", "cache-domain", "memory", "interruptible", "kind"} {
		t.Run(name, func(t *testing.T) {
			var coordinator compileAdmissionCoordinator
			first := admissionKey("first")
			second := first
			switch name {
			case "content":
				second.digest = sha256.Sum256([]byte("second"))
			case "cache-domain":
				first.config.cacheDomain = new(int)
				second.config.cacheDomain = new(int)
			case "memory":
				second.config.memoryPages = 1
			case "interruptible":
				second.config.interruptible = true
			case "kind":
				second.config.kind = "other"
			}
			entered := make(chan struct{}, 2)
			release := make(chan struct{})
			done := make(chan error, 2)
			for _, key := range []compileAdmissionKey{first, second} {
				go func() {
					_, err := coordinator.run(context.Background(), key, func(context.Context) (wazero.CompiledModule, error) {
						entered <- struct{}{}
						<-release
						return nil, nil
					})
					done <- err
				}()
			}
			for i := 0; i < 2; i++ {
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					t.Fatal("independent compiler key globally serialized")
				}
			}
			close(release)
			for i := 0; i < 2; i++ {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			admissionEmpty(t, &coordinator)
		})
	}
}
func TestCompileAdmissionQueuedCancelAndLeaderErrorDoNotPoisonFollowers(t *testing.T) {
	var coordinator compileAdmissionCoordinator
	key := admissionKey("same")
	entered := make(chan struct{})
	release := make(chan struct{})
	leader := make(chan error, 1)
	sentinel := errors.New("compile failed")
	go func() {
		_, err := coordinator.run(context.Background(), key, func(context.Context) (wazero.CompiledModule, error) { close(entered); <-release; return nil, sentinel })
		leader <- err
	}()
	<-entered
	canceled, cancel := context.WithCancel(context.Background())
	waiter := make(chan error, 1)
	go func() {
		_, err := coordinator.run(canceled, key, func(context.Context) (wazero.CompiledModule, error) {
			t.Error("canceled waiter compiled")
			return nil, nil
		})
		waiter <- err
	}()
	waitAdmissionRefs(t, &coordinator, key, 2)
	cancel()
	if err := <-waiter; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waitAdmissionRefs(t, &coordinator, key, 1)
	follower := make(chan error, 1)
	var followerCalls atomic.Int32
	go func() {
		_, err := coordinator.run(context.Background(), key, func(context.Context) (wazero.CompiledModule, error) { followerCalls.Add(1); return nil, nil })
		follower <- err
	}()
	waitAdmissionRefs(t, &coordinator, key, 2)
	close(release)
	if err := <-leader; !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if err := <-follower; err != nil || followerCalls.Load() != 1 {
		t.Fatal("leader error cached or follower skipped", err)
	}
	admissionEmpty(t, &coordinator)
}
func TestCompileAdmissionLeaderCancellationAndPanicReleaseGate(t *testing.T) {
	var coordinator compileAdmissionCoordinator
	key := admissionKey("same")
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := coordinator.run(ctx, key, func(ctx context.Context) (wazero.CompiledModule, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		done <- err
	}()
	<-entered
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	admissionEmpty(t, &coordinator)
	if _, err := coordinator.run(ctx, key, func(context.Context) (wazero.CompiledModule, error) {
		t.Error("already canceled caller compiled")
		return nil, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	admissionEmpty(t, &coordinator)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("compiler panic swallowed")
			}
		}()
		coordinator.run(context.Background(), key, func(context.Context) (wazero.CompiledModule, error) { panic("test compiler") })
	}()
	admissionEmpty(t, &coordinator)
}

// This imports one private host function. Each runtime binds its own distinct
// return value; same module bytes must never transfer that import namespace.
var privateImportCompileWASM = []byte{
	0, 97, 115, 109, 1, 0, 0, 0,
	1, 11, 2, 0x60, 0, 1, 0x7f, 0x60, 2, 0x7f, 0x7f, 1, 0x7f,
	2, 14, 1, 4, 'p', 'u', 'l', 'p', 5, 'v', 'a', 'l', 'u', 'e', 0, 0,
	3, 4, 3, 1, 1, 0,
	7, 41, 3, 9, 'p', 'u', 'l', 'p', '_', 'i', 'n', 'i', 't', 0, 1, 9, 'p', 'u', 'l', 'p', '_', 's', 't', 'e', 'p', 0, 2, 13, 'p', 'u', 'l', 'p', '_', 's', 'h', 'u', 't', 'd', 'o', 'w', 'n', 0, 3,
	10, 19, 3, 7, 0, 0x10, 0, 0x1a, 0x41, 0, 0x0b, 4, 0, 0x10, 0, 0x0b, 4, 0, 0x41, 0, 0x0b,
}

func TestCompileAdmissionSixRuntimeImportsStayPrivate(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "private-import.wasm")
	if err := os.WriteFile(file, privateImportCompileWASM, 0600); err != nil {
		t.Fatal(err)
	}
	// Identical compiler options share the process cache, but each loader still
	// owns a distinct runtime/compiler result and private host import binder.
	cells := make([]*Cell, 6)
	var workers sync.WaitGroup
	errorsOut := make(chan error, 6)
	for i := range cells {
		workers.Add(1)
		go func(index int) {
			defer workers.Done()
			registry := NewRegistry()
			register := func(builder wazero.HostModuleBuilder, _ ext.Cell) error {
				builder.NewFunctionBuilder().WithFunc(func() uint32 { return uint32(index + 1) }).Export("value")
				return nil
			}
			registry.Always(ext.Capability{Name: "test-private", Register: register, Stub: register})
			scope, err := ext.NewScope("compile-test", string(rune('a'+index)), "private", "primary")
			if err != nil {
				errorsOut <- err
				return
			}
			cell, err := LoadScoped(ctx, &manifest.CellSpec{Name: "private", WASMPath: file}, registry, &Limits{DisableHostEnvironment: true}, slog.New(slog.NewTextHandler(io.Discard, nil)), scope)
			if err == nil {
				cells[index] = cell
				err = cell.Init(ctx, nil)
			}
			if err != nil {
				errorsOut <- err
			}
		}(i)
	}
	workers.Wait()
	close(errorsOut)
	for _, cell := range cells {
		if cell != nil {
			defer cell.Close(ctx)
		}
	}
	for err := range errorsOut {
		t.Error(err)
	}
	if t.Failed() {
		return
	}
	for i, cell := range cells {
		value, err := cell.stepFn.Call(ctx, 0, 0)
		if err != nil || value[0] != uint64(i+1) {
			t.Fatalf("runtime%d import leaked: %v %v", i, value, err)
		}
	}
	if err := cells[0].Close(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(cells); i++ {
		value, err := cells[i].stepFn.Call(ctx, 0, 0)
		if err != nil || value[0] != uint64(i+1) {
			t.Fatal("closing one runtime affected sibling", i, value, err)
		}
	}
	admissionEmpty(t, &processCompileAdmission)
}
