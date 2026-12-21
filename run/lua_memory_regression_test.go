package run

import (
	"context"
	"fmt"
	"github.com/BananaLabs-OSS/Pulp/internal/testworkspace"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/vmihailenco/msgpack/v5"
)

// A native Lua test cannot reproduce the reactor's hard linear-memory ceiling.
// Repeat a bounded structured read in the real guest, under the default 256 MiB
// host limit. Oversized default Lua tables exhausted this ceiling even with a
// guest heap budget; the larger fixture reliably exposes that allocation waste.
func TestLuaReactorSurvivesRepeatedStructuredDispatch(t *testing.T) {
	wasm := buildLuaHarnessCell(t, testworkspace.Path("Pulp-Lua", "pulp-cell"), "lua-memory", t.TempDir())
	spec := &manifest.CellSpec{Name: "lua-orchestrator", Version: "0.0.0-test", WASMPath: wasm, Provides: []string{"orchestrator.dispatch"}}
	runtimes := map[string]*cellRuntime{spec.Name: {spec: spec}}
	registry := host.NewRegistry()
	registry.Always(siblingCapability(newSiblingRegistry(runtimes)))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cell, err := host.Load(ctx, spec, registry, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	runtimes[spec.Name].cell = cell
	t.Cleanup(func() { _ = cell.Shutdown(context.Background()); _ = cell.Close(context.Background()) })
	cfg, err := manifest.EncodeConfig(map[string]any{"script": `pulp.on("heap-probe",function(input) return {count=#input.items,last=input.items[#input.items].id} end)`, "timeout_ms": int64(5000)})
	if err != nil {
		t.Fatal(err)
	}
	if err = cell.Init(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	rows := make([]any, 2000)
	for i := range rows {
		rows[i] = map[string]any{"id": fmt.Sprint(i), "name": strings.Repeat("x", 100), "nested": map[string]any{"settings": map[string]any{"motd": strings.Repeat("y", 300), "pvp": true, "a": int64(1)}, "values": []any{1, 2, 3, 4, 5, 6, 7, 8}}}
	}
	request, err := msgpack.Marshal(luaDispatchRequest{Event: "heap-probe", Payload: map[string]any{"items": rows}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		response, err := cell.Call(ctx, "orchestrator.dispatch", request)
		if err != nil {
			t.Fatalf("structured dispatch %d: %v", i+1, err)
		}
		var result struct {
			Value struct {
				Count int    `msgpack:"count"`
				Last  string `msgpack:"last"`
			} `msgpack:"value"`
		}
		if err = msgpack.Unmarshal(response, &result); err != nil {
			t.Fatal(err)
		}
		if result.Value.Count != len(rows) || result.Value.Last != "1999" {
			t.Fatalf("dispatch %d returned corrupted data: %+v", i+1, result)
		}
	}
}
