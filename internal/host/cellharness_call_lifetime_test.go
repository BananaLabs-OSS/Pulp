package host

import (
	"bytes"
	"context"
	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"io"
	"log/slog"
	"testing"
)

func TestFiberCallResponseSurvivesReentrantStackGrowth(t *testing.T) {
	wasm := BuildCell(t, "../../testdata/fiber-call-lifetime")
	for _, kind := range []string{"sibling", "application"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			respond := func(ctx context.Context, m api.Module, ap, al, rp, rl uint32) uint32 {
				args, ok := m.Memory().Read(ap, al)
				if !ok {
					return 2
				}
				copyArgs := append([]byte(nil), args...)
				if _, err := m.ExportedFunction("probe_grow").Call(ctx); err != nil {
					t.Errorf("grow: %v", err)
					return 7
				}
				if _, err := m.ExportedFunction("probe_gc").Call(ctx); err != nil {
					t.Errorf("gc: %v", err)
					return 7
				}
				if len(copyArgs) == 1 && copyArgs[0] == 255 {
					return 4
				}
				if len(copyArgs) == 1 && copyArgs[0] == 0 {
					copyArgs = nil
				}
				return writeComposedHarnessSiblingResponse(ctx, m, copyArgs, rp, rl)
			}
			bind := func(b wazero.HostModuleBuilder, c ext.Cell) error {
				b.NewFunctionBuilder().WithFunc(func(ctx context.Context, m api.Module, tp, tl, fp, fl, ap, al, rp, rl uint32) uint32 {
					return respond(ctx, m, ap, al, rp, rl)
				}).Export("pulp_call")
				b.NewFunctionBuilder().WithFunc(func(ctx context.Context, m api.Module, a, b, c, d, e, f, g, h, ap, al, rp, rl uint32) uint32 {
					return respond(ctx, m, ap, al, rp, rl)
				}).Export("pulp_app_call_v1")
				return nil
			}
			registry := NewRegistry()
			registry.Always(ext.Capability{Name: "call-lifetime", Register: bind, Stub: bind})
			cell, err := Load(ctx, &manifest.CellSpec{SchemaVersion: manifest.CurrentSchemaVersion, Name: "call-lifetime", Version: "0.0.0-test", WASMPath: wasm}, registry, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer cell.Close(ctx)
			if err = cell.Init(ctx, nil); err != nil {
				t.Fatal(err)
			}
			baseline := probeAllocLive(t, ctx, cell)
			for i := 0; i < 20; i++ {
				want := bytes.Repeat([]byte{byte(i + 1)}, 64)
				got, err := cell.Call(ctx, kind, want)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("iteration %d: response length %d, want %d", i, len(got), len(want))
				}
			}
			for _, input := range [][]byte{{0}, {255}} {
				got, err := cell.Call(ctx, kind, input)
				if (err != nil) != (input[0] == 255) || len(got) != 0 {
					t.Fatalf("empty/error response: %v %v", got, err)
				}
			}
			if live := probeAllocLive(t, ctx, cell); live != baseline {
				t.Fatalf("pinned response slots leaked: %d, baseline %d", live, baseline)
			}

		})
	}
}
