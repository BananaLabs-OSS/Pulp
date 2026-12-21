package run

import (
	"context"
	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"testing"
	"time"
)

func TestWorkerProviderCancellationWhileTargetBusy(t *testing.T) {
	a := &applicationProviderAccess{active: true}
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	a.providerCallLocks.Store("controller", gate)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := a.CallProvider(ctx, "controller", "run.execute.v1", nil); err != context.DeadlineExceeded {
		t.Fatalf("busy target ignored cancellation: %v", err)
	}
	if len(gate) != 1 {
		t.Fatal("cancelled waiter stole active target lease")
	}
}

func TestWorkerProviderBindingRejectsScopeAndTargetEscalation(t *testing.T) {
	scope, err := ext.NewScope("test-app", "one", "caller", "primary")
	if err != nil {
		t.Fatal(err)
	}
	other, err := ext.NewScope("test-app", "two", "caller", "primary")
	if err != nil {
		t.Fatal(err)
	}
	b := workerProviderBinding{scope: scope, target: "controller", provider: "run.execute.v1"}
	for _, tc := range []struct {
		scope            ext.Scope
		target, provider string
	}{{other, "controller", "run.execute.v1"}, {scope, "other", "run.execute.v1"}, {scope, "controller", "other.v1"}} {
		if _, err := b.CallWorkerProvider(context.Background(), tc.scope, tc.target, tc.provider, nil); err == nil {
			t.Fatal("unauthorized provider admitted")
		}
	}
}

func TestWorkerProviderExactPairsDenyCrossProduct(t *testing.T) {
	scope, _ := ext.NewScope("pairs-app", "one", "caller", "primary")
	b := workerProviderBinding{scope: scope, pairs: map[workerProviderPair]bool{{"a", "first.v1"}: true, {"b", "second.v1"}: true}}
	for _, pair := range []workerProviderPair{{"a", "second.v1"}, {"b", "first.v1"}, {"", ""}} {
		if _, err := b.CallWorkerProvider(context.Background(), scope, pair.Target, pair.Provider, nil); err == nil {
			t.Fatal("crossproduct authority admitted")
		}
	}
	for _, raw := range []string{`[]`, `[{"target":"a","provider":"*"}]`, `[{"target":"a","provider":"first.v1"},{"target":"a","provider":"first.v1"}]`, `[{"target":"a","provider":"first.v1"}] true`} {
		if _, err := workerGrantPairs(ext.PlacementGrant{Attributes: map[string]string{"pairs_json": raw}}); err == nil {
			t.Fatal("invalid pairs accepted")
		}
	}
	pairs, err := workerGrantPairs(ext.PlacementGrant{Attributes: map[string]string{"pairs_json": `[{"target":"a","provider":"first.v1"},{"target":"b","provider":"second.v1"}]`}})
	if err != nil || len(pairs) != 2 {
		t.Fatal("exact pairs denied", err)
	}
}

func TestWorkerProviderGrantRequiresCallerConsumes(t *testing.T) {
	scope, err := ext.NewScope("test-app", "one", "caller", "primary")
	if err != nil {
		t.Fatal(err)
	}
	grants, err := ext.NewStaticPlacementGrants([]ext.PlacementGrant{{Scope: scope, Capability: "workers", Resource: "provider-call", Rights: []string{"call"}, Attributes: map[string]string{"target": "controller", "provider": "run.execute.v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	caller := &cellRuntime{scope: scope, spec: &manifest.CellSpec{Name: "caller", Capabilities: []string{"workers"}}}
	r := &applicationRuntime{ctx: context.Background(), config: ScopedApplicationRuntimeFactoryConfig{PlacementGrants: grants}, runtimes: map[string]*cellRuntime{"caller": caller}, providerAccess: &applicationProviderAccess{logicalSpecs: map[string]*manifest.CellSpec{"controller": {Provides: []string{"run.execute.v1"}}}}}
	if err := r.bindWorkerProviders(); err == nil {
		t.Fatal("grant bypassed caller declaration")
	}
	caller.spec.Consumes = []string{"run.execute.v1"}
	if err := r.bindWorkerProviders(); err != nil {
		t.Fatal(err)
	}
	for _, revoke := range r.workerProviderRevocations {
		revoke()
	}
	if _, err := ext.CallWorkerProvider(context.Background(), scope, "controller", "run.execute.v1", nil); err == nil {
		t.Fatal("revoked placement admitted")
	}
}
