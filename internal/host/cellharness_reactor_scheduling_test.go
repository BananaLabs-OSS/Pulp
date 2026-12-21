package host

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/abi"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

// database/sql cancels each completed transaction's cleanup goroutine. A Go
// reactor must let that runnable goroutine finish before yielding back to its
// host; forced GC cannot reclaim its live stack while it remains unscheduled.
func TestFiberReactorDrainsCompletedTransactionGoroutines(t *testing.T) {
	wasm := BuildCell(t, "../../testdata/fiber-reactor-scheduling")
	for _, boundary := range []string{"provider", "idle-step"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			cell, err := Load(ctx, &manifest.CellSpec{Name: "reactor-scheduling", WASMPath: wasm}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			defer cell.Close(ctx)
			if err := cell.Init(ctx, nil); err != nil {
				t.Fatal(err)
			}
			count := func() uint64 {
				t.Helper()
				values, err := cell.module.ExportedFunction("probe_goroutines").Call(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return values[0]
			}
			baseline := count()
			for i := 0; i < 1000; i++ {
				if boundary == "provider" {
					out, err := cell.Call(ctx, "transaction", nil)
					if err != nil || string(out) != "committed" {
						t.Fatalf("transaction %d: %q, %v", i, out, err)
					}
				} else {
					values, err := cell.module.ExportedFunction("probe_queue_cleanup").Call(ctx)
					if err != nil || values[0] != 0 {
						t.Fatalf("queue cleanup: %v %v", values, err)
					}
					if _, err := cell.Step(ctx, abi.StepEnvelope{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if got := count(); got > baseline+8 {
				t.Fatalf("completed transaction goroutines retained: before=%d after=%d", baseline, got)
			}
		})
	}
}
