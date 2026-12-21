package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/vmihailenco/msgpack/v5"
)

func TestDirectApplicationExposesCanonicalCompositionIdentity(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("lua.cell.toml", "name=\"lua\"\nversion=\"1\"\n")
	script := []byte("return true\n")
	write("app.lua", string(script))
	digest := sha256.Sum256(script)
	appPath := filepath.Join(dir, "pulp.app.toml")
	write("pulp.app.toml", fmt.Sprintf("name=\"identity\"\nversion=\"1\"\ncells=[\"lua.cell.toml\"]\n[orchestrator]\nmanifest=\"lua.cell.toml\"\nscript=\"app.lua\"\nsha256=\"%x\"\n", digest))
	inspected, err := InspectApplicationComposition(appPath)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := NewDirectApplicationRuntime(appPath, DirectApplicationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := runtime.CompositionIdentity(); got != inspected || got.ApplicationID != "identity" || len(got.SHA256) != 64 {
		t.Fatalf("runtime identity = %#v, inspected = %#v", got, inspected)
	}
}

// TestApplicationRuntimeShutdownDoesNotSuperviseCancelledIdleStep exercises
// the production application teardown path while a restartable cell is taking
// idle steps. Cancellation is the mechanism that wakes that loop, not a WASM
// crash, so it must never trigger the crash supervisor to re-instantiate a
// module with its already-cancelled runtime context.
func TestApplicationRuntimeShutdownDoesNotSuperviseCancelledIdleStep(t *testing.T) {
	root := t.TempDir()
	builtWASM := buildLuaHarnessCell(t, filepath.Join("..", "testdata", "lua-math-engine"), "shutdown-idle", t.TempDir())
	wasmPath := filepath.Join(root, "idle.wasm")
	wasmBytes, err := os.ReadFile(builtWASM)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wasmPath, wasmBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	writePlacementAppFile(t, root, "idle.cell.toml", fmt.Sprintf("name = \"idle\"\nversion = \"1\"\nwasm = %q\nrestart = \"on_crash\"\n", filepath.Base(wasmPath)))
	script := "return true"
	digest := sha256.Sum256([]byte(script))
	appPath := writePlacementAppFile(t, root, "pulp.app.toml", fmt.Sprintf(`
name = "shutdown-idle"
version = "1"
cells = ["idle.cell.toml"]
[orchestrator]
manifest = "idle.cell.toml"
script = "app.lua"
sha256 = "%x"
`, digest))
	writePlacementAppFile(t, root, "app.lua", script)

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for attempt := 0; attempt < 25; attempt++ {
		runtime, err := NewDirectApplicationRuntime(appPath, DirectApplicationOptions{Logger: logger})
		if err != nil {
			t.Fatalf("new runtime %d: %v", attempt, err)
		}
		if err := runtime.Start(context.Background()); err != nil {
			t.Fatalf("start runtime %d: %v", attempt, err)
		}
		if err := runtime.Shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown runtime %d: %v", attempt, err)
		}
	}
	if got := logs.String(); strings.Contains(got, "RE-INSTANTIATED") || strings.Contains(got, "re-instantiate:") {
		t.Fatalf("shutdown cancellation unexpectedly triggered crash supervision:\n%s", got)
	}
}

func TestExecutionUnitStartsOneArtifactForLogicalMembers(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PULP_WAZERO_CACHE", filepath.Join(root, "wazero"))
	wasm := buildLuaHarnessCell(t, filepath.Join("..", "testdata", "lua-math-engine"), "execution-unit", t.TempDir())
	wasmBytes, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "engine.wasm"), wasmBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	writePlacementAppFile(t, root, "alpha.cell.toml", "name = \"alpha\"\nversion = \"1\"\nwasm = \"unused-alpha.wasm\"\nprovides = [\"math.double\"]\n")
	writePlacementAppFile(t, root, "beta.cell.toml", "name = \"beta\"\nversion = \"1\"\nwasm = \"unused-beta.wasm\"\nprovides = [\"math.other\"]\n")
	writePlacementAppFile(t, root, "engine.cell.toml", "name = \"math-engine\"\nversion = \"1\"\nwasm = \"engine.wasm\"\nprovides = [\"math.double\", \"math.other\"]\n")
	writePlacementAppFile(t, root, "lua.cell.toml", "name = \"lua\"\nversion = \"1\"\nwasm = \"engine.wasm\"\n")
	script := "return true"
	writePlacementAppFile(t, root, "app.lua", script)
	digest := sha256.Sum256([]byte(script))
	appPath := writePlacementAppFile(t, root, "pulp.app.toml", fmt.Sprintf(`name = "execution-unit"
version = "1"
cells = ["alpha.cell.toml", "beta.cell.toml", "lua.cell.toml"]
[[execution_units]]
name = "math"
artifact = "engine.cell.toml"
members = ["alpha", "beta"]
[orchestrator]
manifest = "lua.cell.toml"
script = "app.lua"
sha256 = "%x"
`, digest))
	app, err := manifest.LoadApp(appPath)
	if err != nil {
		t.Fatal(err)
	}
	placements, _, _, err := executionPlacements(app)
	if err != nil {
		t.Fatal(err)
	}
	if len(placements) != 2 || placements[0].Spec.Name != "math-engine" || placements[1].Spec.Name != "lua" {
		t.Fatalf("physical placement order = %#v, want fused engine at the first member position before lua", placements)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	runtime := newDirectApplicationRuntime(app, DirectApplicationOptions{Logger: logger})
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer runtime.Shutdown(context.Background())
	if runtime.host == nil || len(runtime.host.runtime.runtimes) != 2 || runtime.host.runtime.runtimes["alpha"] != nil || runtime.host.runtime.runtimes["beta"] != nil {
		t.Fatalf("physical runtimes = %#v", runtime.host.runtime.runtimes)
	}
	logical := map[string]*manifest.CellSpec{"alpha": app.Cells.Cells[0]}
	registry := newPlacedSiblingRegistry(runtime.host.runtime.runtimes, logical, map[string]string{"alpha": "math-engine"})
	input, _ := msgpack.Marshal(map[string]any{"value": int64(21)})
	output, err := registry.callDirect(context.Background(), "lua", "alpha", "math.double", input)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := msgpack.Unmarshal(output, &result); err != nil || result["value"] != int64(42) {
		t.Fatalf("logical call result = %#v, err=%v", result, err)
	}
	// Host lifecycle bridges must resolve the same logical members as sibling
	// calls, without granting another fused member's provider contract.
	cross := newCrossApplicationRegistry()
	hosted := runtime.host.runtime.application
	if err := cross.markReady(hosted, runtime.host.runtime); err != nil {
		t.Fatal(err)
	}
	defer cross.markUnavailable(hosted.Identity)
	caller := testCrossApplicationCaller([]string{hosted.Identity.ApplicationID}, "math.double", "math.other")
	output, err = cross.call(context.Background(), caller, hosted.Identity, "alpha", "math.double", input)
	if err != nil {
		t.Fatalf("cross-application call to fused logical member: %v", err)
	}
	if err := msgpack.Unmarshal(output, &result); err != nil || result["value"] != int64(42) {
		t.Fatalf("cross-application logical result = %#v, err=%v", result, err)
	}
	for _, denied := range []struct{ cell, provider string }{{"alpha", "math.other"}, {"beta", "math.double"}, {"math-engine", "math.double"}, {"foreign", "math.double"}} {
		if _, err := cross.call(context.Background(), caller, hosted.Identity, denied.cell, denied.provider, input); err == nil {
			t.Fatalf("cross-application access escaped logical contract %s/%s", denied.cell, denied.provider)
		}
	}
	withoutGrant := testCrossApplicationCaller([]string{hosted.Identity.ApplicationID})
	if _, err := cross.call(context.Background(), withoutGrant, hosted.Identity, "alpha", "math.double", input); err == nil {
		t.Fatal("fused cross-application call bypassed caller grant")
	}
	access := runtime.host.runtime.providerAccess
	output, err = access.CallProvider(context.Background(), "alpha", "math.double", input)
	if err != nil {
		t.Fatalf("host provider call to fused logical member: %v", err)
	}
	if err := msgpack.Unmarshal(output, &result); err != nil || result["value"] != int64(42) {
		t.Fatalf("host logical call result = %#v, err=%v", result, err)
	}
	for _, denied := range []struct{ cell, provider string }{{"alpha", "math.other"}, {"beta", "math.double"}, {"foreign", "math.double"}} {
		if _, err := access.CallProvider(context.Background(), denied.cell, denied.provider, input); err == nil {
			t.Fatalf("host access allowed undeclared provider %s/%s", denied.cell, denied.provider)
		}
	}
	if _, ok := access.providerCallLocks.Load("math-engine"); !ok {
		t.Fatal("fused members must share the physical runtime lock")
	}
	if _, ok := access.providerCallLocks.Load("alpha"); ok {
		t.Fatal("logical member used a separate execution lock")
	}
	if err := runtime.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := access.CallProvider(context.Background(), "alpha", "math.double", input); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("fused host provider access after shutdown = %v", err)
	}
	if got := logs.String(); !strings.Contains(got, `msg="physical execution unit active" unit=math artifact=math-engine members=2`) {
		t.Fatalf("startup did not report the selected physical execution unit:\n%s", got)
	} else if strings.Contains(got, "isolated fallback active pending fused artifact") {
		t.Fatalf("startup falsely reported isolated fallback for an active execution unit:\n%s", got)
	}
}

func TestApplicationRuntimeSiblingRegistryIsApplicationLocal(t *testing.T) {
	provider := &cellRuntime{spec: &manifest.CellSpec{Name: "provider", Provides: []string{"math.sum"}}}
	consumer := &cellRuntime{spec: &manifest.CellSpec{Name: "consumer", Consumes: []string{"math.sum"}, DependsOn: []string{"provider"}}}
	local := newSiblingRegistry(map[string]*cellRuntime{"provider": provider, "consumer": consumer})
	if !allowedToCall(local, "consumer", "provider", "math.sum") {
		t.Fatal("local application consumer could not call its declared provider")
	}
	if allowedToCall(local, "consumer", "provider", "math.subtract") {
		t.Fatal("consumer could call a provider not explicitly consumed")
	}

	otherProvider := &cellRuntime{spec: &manifest.CellSpec{Name: "provider", Provides: []string{"math.sum"}}}
	other := newSiblingRegistry(map[string]*cellRuntime{"provider": otherProvider})
	if allowedToCall(other, "consumer", "provider", "math.sum") {
		t.Fatal("foreign application accepted a caller absent from its local graph")
	}
	if _, err := other.callDirect(context.Background(), "consumer", "consumer", "math.sum", nil); err == nil {
		t.Fatal("foreign application unexpectedly resolved a missing caller target")
	}
}

func TestSiblingRegistryAllowsExactHostImportWhenProviderIsColocated(t *testing.T) {
	runtimes := map[string]*cellRuntime{
		"consumer": {spec: &manifest.CellSpec{Name: "consumer", HostConsumes: []string{"resolver.resolve.v1"}}},
		"resolver": {spec: &manifest.CellSpec{Name: "resolver", Provides: []string{"resolver.resolve.v1"}}},
	}
	registry := newSiblingRegistry(runtimes)
	if !allowedToCall(registry, "consumer", "resolver", "resolver.resolve.v1") {
		t.Fatal("exact host import did not survive provider colocation")
	}
	if allowedToCall(registry, "consumer", "resolver", "resolver.admin.v1") {
		t.Fatal("provider colocation broadened host import authority")
	}
}

func TestPlacedSiblingRegistryKeepsLogicalContracts(t *testing.T) {
	logicalProvider := &manifest.CellSpec{Name: "vector", Provides: []string{"vector.v1.add"}}
	consumer := &cellRuntime{spec: &manifest.CellSpec{Name: "game", Consumes: []string{"vector.v1.add"}}}
	physical := &cellRuntime{spec: &manifest.CellSpec{Name: "math-engine", Provides: []string{"vector.v1.add", "matrix.v1.mul"}}}
	registry := newPlacedSiblingRegistry(
		map[string]*cellRuntime{"game": consumer, "math-engine": physical},
		map[string]*manifest.CellSpec{"vector": logicalProvider},
		map[string]string{"vector": "math-engine"},
	)
	if !allowedToCall(registry, "game", "vector", "vector.v1.add") {
		t.Fatal("logical provider was not routed to its physical execution unit")
	}
	if allowedToCall(registry, "game", "vector", "matrix.v1.mul") {
		t.Fatal("physical artifact leaked a provider outside the logical contract")
	}
}

func TestRepeatedPlacementSiblingCallsRequireExactInstanceAddress(t *testing.T) {
	providerSpec := &manifest.CellSpec{Name: "player-manager", Provides: []string{"player.tick.v1"}}
	consumerSpec := &manifest.CellSpec{Name: "game", Consumes: []string{"player.tick.v1"}, DependsOn: []string{"player-manager"}}
	registry := newSiblingRegistry(map[string]*cellRuntime{
		"player-manager@b1": {spec: providerSpec, address: "player-manager@b1"},
		"player-manager@b2": {spec: providerSpec, address: "player-manager@b2"},
		"game":              {spec: consumerSpec, address: "game"},
	})
	if !allowedToCall(registry, "game", "player-manager@b1", "player.tick.v1") {
		t.Fatal("exact repeated placement address was denied")
	}
	if allowedToCall(registry, "game", "player-manager", "player.tick.v1") {
		t.Fatal("ambiguous bare repeated placement address was accepted")
	}
	if missing := validateSiblingLinks(registry.runtimes); len(missing) != 0 {
		t.Fatalf("same-template repeated providers should remain placement-safe: %v", missing)
	}
}

func TestApplicationRuntimeRepeatedPlacementsIsolateScopeEventsStorageAndShutdown(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	builtWASM := buildLuaHarnessCell(t, filepath.Join("..", "testdata", "lua-math-engine"), "placement-shared", t.TempDir())
	wasmPath := filepath.Join(root, "shared.wasm")
	wasmBytes, err := os.ReadFile(builtWASM)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wasmPath, wasmBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	writePlacementAppFile(t, root, "worker.cell.toml", fmt.Sprintf("name = \"player-manager\"\nversion = \"1\"\nwasm = %q\n", filepath.Base(wasmPath)))
	writePlacementAppFile(t, root, "lua.cell.toml", fmt.Sprintf("name = \"lua-orchestrator\"\nversion = \"1\"\nwasm = %q\n", filepath.Base(wasmPath)))
	script := "return true"
	writePlacementAppFile(t, root, "app.lua", script)
	digest := sha256.Sum256([]byte(script))
	appPath := writePlacementAppFile(t, root, "pulp.app.toml", fmt.Sprintf(`
name = "placement-test"
version = "1"
cells = ["worker.cell.toml", "lua.cell.toml"]
[[cell_placements]]
cell = "player-manager"
instances = ["b1", "b2"]
[orchestrator]
manifest = "lua.cell.toml"
script = "app.lua"
sha256 = "%x"
`, digest))
	loadedApp, err := manifest.LoadApp(appPath)
	if err != nil {
		t.Fatalf("load repeated placement app: %v", err)
	}
	observer := &selectiveApplicationLifecycleObserver{listedApplication: loadedApp.Name}
	restoreApplicationLifecycleObserver(t, observer)
	direct, err := startDirectApplication(ctx, loadedApp, HostRuntimeOptions{})
	if err != nil {
		t.Fatalf("start direct repeated placements: %v", err)
	}
	runtime := direct.runtime
	first := runtime.runtimes["player-manager@b1"]
	second := runtime.runtimes["player-manager@b2"]
	if first == nil || second == nil || first.cell == second.cell {
		t.Fatalf("placement cells = b1:%#v b2:%#v", first, second)
	}
	if first.scope.CellInstanceID() != "b1" || second.scope.CellInstanceID() != "b2" {
		t.Fatalf("placement scopes = %q, %q", first.scope.CellInstanceID(), second.scope.CellInstanceID())
	}
	if first.eventTarget == second.eventTarget || first.eventTarget == "" || second.eventTarget == "" {
		t.Fatalf("placement event targets = %q, %q", first.eventTarget, second.eventTarget)
	}
	firstStorage, err := first.scope.ResourceKey("storage.sqlite", "player")
	if err != nil {
		t.Fatal(err)
	}
	secondStorage, err := second.scope.ResourceKey("storage.sqlite", "player")
	if err != nil {
		t.Fatal(err)
	}
	if firstStorage == secondStorage {
		t.Fatalf("placement storage keys collided: %q", firstStorage)
	}
	if _, bareExists := runtime.runtimes["player-manager"]; bareExists {
		t.Fatal("repeated package retained ambiguous bare sibling address")
	}
	if err := direct.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown repeated placements: %v", err)
	}
	wantLifecycle := []string{"start:placement-test/default:placement-test/default", "stop:placement-test/default"}
	if fmt.Sprint(observer.events) != fmt.Sprint(wantLifecycle) {
		t.Fatalf("direct application lifecycle = %v, want %v", observer.events, wantLifecycle)
	}

	// The deployment observer is trusted to select the applications whose
	// owner effects it implements. Pulp supplies the exact identity; an
	// unlisted composition remains otherwise unaffected.
	unlisted := *loadedApp
	unlisted.Name = "unlisted"
	unlistedDirect, err := startDirectApplication(ctx, &unlisted, HostRuntimeOptions{})
	if err != nil {
		t.Fatalf("start unlisted direct application: %v", err)
	}
	if err := unlistedDirect.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown unlisted direct application: %v", err)
	}
	if fmt.Sprint(observer.events) != fmt.Sprint(wantLifecycle) {
		t.Fatalf("unlisted app changed effect lifecycle: %v", observer.events)
	}

	explicit := &selectiveApplicationLifecycleObserver{listedApplication: loadedApp.Name}
	publicRuntime, err := NewDirectApplicationRuntime(appPath, DirectApplicationOptions{Lifecycle: explicit})
	if err != nil {
		t.Fatalf("new public direct runtime: %v", err)
	}
	if got := publicRuntime.Identity(); got != (ApplicationIdentity{ApplicationID: "placement-test", InstanceID: "default"}) {
		t.Fatalf("public direct identity = %s", got)
	}
	namedRuntime, err := NewDirectApplicationRuntime(appPath, DirectApplicationOptions{InstanceID: "named-instance"})
	if err != nil {
		t.Fatalf("new named direct runtime: %v", err)
	}
	if got := namedRuntime.Identity(); got != (ApplicationIdentity{ApplicationID: "placement-test", InstanceID: "named-instance"}) {
		t.Fatalf("named direct identity = %s", got)
	}
	if err := publicRuntime.Start(ctx); err != nil {
		t.Fatalf("start public direct runtime: %v", err)
	}
	if err := publicRuntime.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown public direct runtime: %v", err)
	}
	if fmt.Sprint(explicit.events) != fmt.Sprint(wantLifecycle) {
		t.Fatalf("explicit public lifecycle = %v, want %v", explicit.events, wantLifecycle)
	}
	if fmt.Sprint(observer.events) != fmt.Sprint(wantLifecycle) {
		t.Fatalf("explicit public runtime mutated/invoked global lifecycle: %v", observer.events)
	}
}

type selectiveApplicationLifecycleObserver struct {
	listedApplication string
	events            []string
}

func (o *selectiveApplicationLifecycleObserver) AfterApplicationStart(context.Context, ApplicationIdentity) error {
	return fmt.Errorf("legacy lifecycle callback used instead of provider-aware callback")
}

func (o *selectiveApplicationLifecycleObserver) AfterApplicationStartWithProvider(_ context.Context, identity ApplicationIdentity, access ApplicationProviderAccess) error {
	if identity.ApplicationID == o.listedApplication {
		o.events = append(o.events, "start:"+identity.String()+":"+access.Identity().String())
	}
	return nil
}

func (o *selectiveApplicationLifecycleObserver) BeforeApplicationShutdown(_ context.Context, identity ApplicationIdentity) error {
	if identity.ApplicationID == o.listedApplication {
		o.events = append(o.events, "stop:"+identity.String())
	}
	return nil
}

func restoreApplicationLifecycleObserver(t *testing.T, observer ApplicationLifecycleObserver) {
	t.Helper()
	applicationLifecycleObservers.Lock()
	previous := applicationLifecycleObservers.observer
	applicationLifecycleObservers.observer = nil
	applicationLifecycleObservers.Unlock()
	if err := RegisterApplicationLifecycleObserver(observer); err != nil {
		t.Fatalf("register lifecycle observer: %v", err)
	}
	t.Cleanup(func() {
		applicationLifecycleObservers.Lock()
		applicationLifecycleObservers.observer = previous
		applicationLifecycleObservers.Unlock()
	})
}

func writePlacementAppFile(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func TestApplicationRuntimeFailureAndShutdownRemoveOnlyOwnEndpoints(t *testing.T) {
	registry := NewEndpointRegistry()
	blue := HostedApplication{Identity: ApplicationIdentity{ApplicationID: "sessions", InstanceID: "blue"}}
	green := HostedApplication{Identity: ApplicationIdentity{ApplicationID: "sessions", InstanceID: "green"}}
	blueScope, err := blue.NewCellScope("http", "primary")
	if err != nil {
		t.Fatal(err)
	}
	greenScope, err := green.NewCellScope("http", "primary")
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Ready(ext.Endpoint{Scope: blueScope, Capability: "transport.http.inbound", Name: "public", Address: "127.0.0.1:41001"}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Ready(ext.Endpoint{Scope: greenScope, Capability: "transport.http.inbound", Name: "public", Address: "127.0.0.1:41002"}); err != nil {
		t.Fatal(err)
	}

	runtime := &applicationRuntime{application: blue, config: ScopedApplicationRuntimeFactoryConfig{Endpoints: registry}, declaredUnion: map[string]bool{}, allCaps: nil}
	_ = runtime.startFailure(context.Canceled)
	if _, ok := registry.ApplicationAddress("sessions", "blue", "transport.http.inbound", "public"); ok {
		t.Fatal("failed blue application endpoint remained registered")
	}
	if address, ok := registry.ApplicationAddress("sessions", "green", "transport.http.inbound", "public"); !ok || address != "127.0.0.1:41002" {
		t.Fatalf("green endpoint changed during blue rollback: %q %t", address, ok)
	}
}

func TestApplicationRuntimeInstancesHaveDistinctStorageAndEventScopes(t *testing.T) {
	first := HostedApplication{Identity: ApplicationIdentity{ApplicationID: "sessions", InstanceID: "blue"}, StorageNamespace: "sessions-storage", EventNamespace: "sessions-events"}
	second := HostedApplication{Identity: ApplicationIdentity{ApplicationID: "sessions", InstanceID: "green"}, StorageNamespace: "sessions-storage", EventNamespace: "sessions-events"}
	firstScope, err := first.NewCellScope("cart", "primary")
	if err != nil {
		t.Fatal(err)
	}
	secondScope, err := second.NewCellScope("cart", "primary")
	if err != nil {
		t.Fatal(err)
	}
	if firstScope.RoutingID() == secondScope.RoutingID() {
		t.Fatal("event scopes collide across repeated app instances")
	}
	firstKey, err := firstScope.ResourceKey("storage.sqlite", "cart")
	if err != nil {
		t.Fatal(err)
	}
	secondKey, err := secondScope.ResourceKey("storage.sqlite", "cart")
	if err != nil {
		t.Fatal(err)
	}
	if firstKey == secondKey {
		t.Fatal("storage keys collide across repeated app instances")
	}
}
