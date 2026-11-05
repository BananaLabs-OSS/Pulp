package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/run"
)

type fakeProviderAccess struct {
	identity run.ApplicationIdentity
	call     func(context.Context, string, string, []byte) ([]byte, error)
}

func (f *fakeProviderAccess) Identity() run.ApplicationIdentity { return f.identity }
func (f *fakeProviderAccess) CallProvider(ctx context.Context, cell, provider string, request []byte) ([]byte, error) {
	return f.call(ctx, cell, provider, request)
}

type fakeDirectRuntime struct {
	identity run.ApplicationIdentity
	options  run.DirectApplicationOptions
	access   run.ApplicationProviderAccess
	stopped  bool
}

func (f *fakeDirectRuntime) Identity() run.ApplicationIdentity { return f.identity }
func (f *fakeDirectRuntime) CompositionIdentity() run.ApplicationCompositionIdentity {
	return run.ApplicationCompositionIdentity{ApplicationID: f.identity.ApplicationID}
}
func (f *fakeDirectRuntime) Start(ctx context.Context) error {
	if err := f.options.Lifecycle.AfterApplicationStart(ctx, f.identity); err != nil {
		return err
	}
	return f.options.Lifecycle.(run.ApplicationLifecycleObserverV2).AfterApplicationStartWithProvider(ctx, f.identity, f.access)
}
func (f *fakeDirectRuntime) Shutdown(ctx context.Context) error {
	f.stopped = true
	return f.options.Lifecycle.BeforeApplicationShutdown(ctx, f.identity)
}

func testRegistry(t *testing.T, call func(context.Context, string, string, []byte) ([]byte, error)) (*bridgeRegistry, **fakeDirectRuntime) {
	t.Helper()
	var created *fakeDirectRuntime
	factory := func(_ string, options run.DirectApplicationOptions) (run.DirectApplicationRuntime, error) {
		identity := run.ApplicationIdentity{ApplicationID: "test", InstanceID: "primary"}
		created = &fakeDirectRuntime{identity: identity, options: options}
		created.access = &fakeProviderAccess{identity: identity, call: call}
		return created, nil
	}
	return newBridgeRegistry(factory), &created
}

func TestBridgeStartCallShutdown(t *testing.T) {
	registry, runtime := testRegistry(t, func(_ context.Context, cell, provider string, request []byte) ([]byte, error) {
		if cell != "engine" || provider != "query.v1" {
			t.Fatalf("unexpected target %q %q", cell, provider)
		}
		return append([]byte("response:"), request...), nil
	})
	handle, err := registry.start("/tmp/application/pulp.app.toml", t.TempDir(), "primary", 1000)
	if err != nil || handle == 0 {
		t.Fatalf("start = %d, %v", handle, err)
	}
	response, err := registry.call(handle, "engine", "query.v1", []byte("request"), 1000)
	if err != nil || !bytes.Equal(response, []byte("response:request")) {
		t.Fatalf("call = %q, %v", response, err)
	}
	if err := registry.shutdown(handle, 1000); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if !(*runtime).stopped {
		t.Fatal("runtime was not stopped")
	}
	if _, err := registry.call(handle, "engine", "query.v1", nil, 1000); err == nil {
		t.Fatal("closed handle remained callable")
	}
}

func TestBridgeBoundsAndAbsolutePaths(t *testing.T) {
	registry, _ := testRegistry(t, func(context.Context, string, string, []byte) ([]byte, error) { return nil, nil })
	if _, err := registry.start("relative.toml", t.TempDir(), "", 1000); err == nil {
		t.Fatal("relative manifest path accepted")
	}
	handle, err := registry.start("/tmp/pulp.app.toml", t.TempDir(), "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.call(handle, strings.Repeat("x", maxNameBytes+1), "provider", nil, 1000); err == nil {
		t.Fatal("oversize cell name accepted")
	}
	if _, err := registry.call(handle, "engine", "provider", make([]byte, maxRequestBytes+1), 1000); err == nil {
		t.Fatal("oversize request accepted")
	}
	if _, err := registry.call(handle, "engine", "provider", nil, uint32(maxCallDuration/time.Millisecond)+1); err == nil {
		t.Fatal("oversize timeout accepted")
	}
}

func TestBridgeCallDeadlineAndResponseBound(t *testing.T) {
	registry, _ := testRegistry(t, func(ctx context.Context, _, _ string, request []byte) ([]byte, error) {
		if len(request) != 0 {
			return make([]byte, maxResponseBytes+1), nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	handle, err := registry.start("/tmp/pulp.app.toml", t.TempDir(), "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := registry.call(handle, "engine", "provider", nil, 5); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline call error = %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("bounded call did not return promptly")
	}
	if _, err := registry.call(handle, "engine", "provider", []byte{1}, 1000); err == nil || !strings.Contains(err.Error(), "response exceeds") {
		t.Fatalf("oversize response error = %v", err)
	}
}
