package run

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
)

type retryingEffectLifecycle struct {
	fail   bool
	before int
}

func (*retryingEffectLifecycle) AfterApplicationStart(context.Context, ApplicationIdentity) error {
	return nil
}
func (o *retryingEffectLifecycle) BeforeApplicationShutdown(context.Context, ApplicationIdentity) error {
	o.before++
	if o.fail {
		return errors.New("synthetic effect still in flight")
	}
	return nil
}

func TestHostedEffectLifecycleDrainFailureRetainsApplicationForRetry(t *testing.T) {
	identity := ApplicationIdentity{ApplicationID: "owned", InstanceID: "one"}
	scope, _ := ext.NewScope("owned", "one", "host", "primary")
	foreign, _ := ext.NewScope("owned", "two", "host", "primary")
	observer := &retryingEffectLifecycle{fail: true}
	var retired []ext.Scope
	cap := ext.Capability{Name: "synthetic", TeardownScope: func(_ context.Context, s ext.Scope) error { retired = append(retired, s); return nil }}
	app := &hostedEffectTestApplication{application: HostedApplication{Identity: identity}, capabilityScope: scope, capabilities: []ext.Capability{cap}, lifecycle: observer}
	host := &HostedEffectTestHost{apps: map[ApplicationIdentity]*hostedEffectTestApplication{identity: app}, order: []ApplicationIdentity{identity}}
	if e := host.Shutdown(context.Background()); e == nil {
		t.Fatal("unfinished lifecycle reported closed")
	}
	if host.apps[identity] != app || app.retired || len(retired) != 0 {
		t.Fatal("failed drain fell through or forgot owned lifetime")
	}
	observer.fail = false
	if e := host.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if len(retired) != 1 || retired[0] != scope || retired[0] == foreign {
		t.Fatalf("wrong scoped teardown: %v", retired)
	}
	if e := host.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if observer.before != 2 || len(retired) != 1 {
		t.Fatal("repeated close repeated retired callbacks")
	}
	var nilApp *hostedEffectTestApplication
	if e := nilApp.close(context.Background()); e != nil {
		t.Fatal(e)
	}
}

func TestProductionEffectLifecycleDrainFailureCannotFallThroughToCapabilityTeardown(t *testing.T) {
	observer := &retryingEffectLifecycle{fail: true}
	calls := 0
	runtime := &applicationRuntime{application: HostedApplication{Identity: ApplicationIdentity{ApplicationID: "owned", InstanceID: "one"}}, config: ScopedApplicationRuntimeFactoryConfig{Lifecycle: observer}, started: true, setupCaps: map[string]bool{"synthetic": true}, allCaps: []ext.Capability{{Name: "synthetic", TeardownScope: func(context.Context, ext.Scope) error { calls++; return nil }}}}
	if e := runtime.Shutdown(context.Background()); e == nil {
		t.Fatal("in-flight effect reported closed")
	}
	if !runtime.started || calls != 0 {
		t.Fatal("production failed drain retired lifetime")
	}
	observer.fail = false
	if e := runtime.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if runtime.started || calls != 1 {
		t.Fatal("production successful retry failed teardown")
	}
	if e := runtime.Shutdown(context.Background()); e != nil {
		t.Fatal(e)
	}
	if calls != 1 {
		t.Fatal("production repeated teardown")
	}
}

func TestHostedEffectLifecyclePartialSetupReturnsExactRecoverableOwnership(t *testing.T) {
	root := t.TempDir()
	script := "return true"
	digest := sha256.Sum256([]byte(script))
	writePlacementAppFile(t, root, "app.lua", script)
	writePlacementAppFile(t, root, "owner.cell.toml", "name = \"owner\"\nversion = \"1\"\nwasm = \"missing.wasm\"\ncapabilities = [\"synthetic\"]\n")
	appPath := writePlacementAppFile(t, root, "pulp.app.toml", fmt.Sprintf("name = \"partial-owner\"\nversion = \"1\"\ncells = [\"owner.cell.toml\"]\n[orchestrator]\nmanifest = \"owner.cell.toml\"\nscript = \"app.lua\"\nsha256 = \"%x\"\n", digest))
	var setup, retired ext.Scope
	count := 0
	caps := map[string]ext.Capability{"synthetic": {Name: "synthetic", Setup: func(env ext.SetupEnv) error {
		setup = env.EffectiveScope()
		return errors.New("synthetic partially initialized setup")
	}, TeardownScope: func(_ context.Context, s ext.Scope) error { retired = s; count++; return nil }}}
	started, err := startHostedEffectTestApplication(context.Background(), root, NewEndpointRegistry(), newCrossApplicationRegistry(), caps, slog.Default(), nil, nil, HostedApplication{Identity: ApplicationIdentity{ApplicationID: "partial-owner", InstanceID: "one"}, ManifestPath: appPath})
	if err == nil || started == nil {
		t.Fatalf("partial setup lost custody: %v", err)
	}
	if err := started.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if setup != retired || count != 1 {
		t.Fatal("partial setup retired wrong scope")
	}
	if err := started.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("partial cleanup repeated")
	}
}

func TestMultiHostLifecycleRetainsFailedDrainAndStartupRollbackForRetry(t *testing.T) {
	for _, failedStart := range []bool{false, true} {
		t.Run(fmt.Sprint(failedStart), func(t *testing.T) {
			owned := &fakeApplicationRuntime{identity: ApplicationIdentity{ApplicationID: "owned", InstanceID: "one"}, stopErr: errors.New("still draining")}
			if failedStart {
				owned.startErr = errors.New("partial start")
			}
			loader := HostManifestLoaderFunc(func(context.Context, string) ([]HostedApplication, error) {
				return []HostedApplication{testHostedApplication("owned", "one")}, nil
			})
			supervisor := testMultiHostSupervisor(t, loader, ApplicationRuntimeFactoryFunc(func(context.Context, HostedApplication) (ApplicationRuntime, error) { return owned, nil }))
			startErr := supervisor.Start(context.Background(), "synthetic")
			if failedStart {
				if startErr == nil {
					t.Fatal("partial start unexpectedly succeeded")
				}
			} else {
				if startErr != nil {
					t.Fatal(startErr)
				}
				if e := supervisor.Shutdown(context.Background()); e == nil {
					t.Fatal("failed drain reported stopped")
				}
			}
			if supervisor.state != multiHostDraining || len(supervisor.runtimes) != 1 {
				t.Fatal("supervisor discarded retained owner")
			}
			if e := supervisor.Start(context.Background(), "synthetic"); !errors.Is(e, ErrMultiHostRunning) {
				t.Fatal("new start bypassed draining lifetime")
			}
			owned.stopErr = nil
			if e := supervisor.Shutdown(context.Background()); e != nil {
				t.Fatal(e)
			}
			if supervisor.state != multiHostStopped || len(supervisor.runtimes) != 0 {
				t.Fatal("successful retry retained false active lifetime")
			}
		})
	}
}
