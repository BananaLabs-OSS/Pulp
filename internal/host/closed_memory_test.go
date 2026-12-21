//go:build linux && (amd64 || arm64)

package host

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

// Cancellation can close a module without clearing its cached function handles.
// Run in a subprocess: entering released mapped memory is a fatal native fault,
// not a recoverable Go panic.
func TestCancelledMappedCellDoesNotReenterReleasedMemory(t *testing.T) {
	if os.Getenv("PULP_CLOSED_MEMORY_CHILD") != "true" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCancelledMappedCellDoesNotReenterReleasedMemory$", "-test.timeout=30s")
		cmd.Env = append(os.Environ(), "PULP_CLOSED_MEMORY_CHILD=true")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("closed-memory regression: %v\n%s", err, output)
		}
		return
	}
	t.Setenv("PULP_LINEAR_MEMORY_MMAP", "true")
	wasm := memoryReactorWASM()
	// Replace the no-op lifecycle body with i32.load(0), so stale entry into
	// a closed module cannot accidentally pass by avoiding guest memory.
	wasm = append(wasm[:len(wasm)-8], 10, 9, 1, 7, 0, 65, 0, 40, 2, 0, 11)
	path := filepath.Join(t.TempDir(), "closed-memory.wasm")
	if err := os.WriteFile(path, wasm, 0600); err != nil {
		t.Fatal(err)
	}
	cell, err := Load(context.Background(), &manifest.CellSpec{Name: "closed-memory", WASMPath: path}, nil, &Limits{Interruptible: true}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer cell.Close(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := cell.Shutdown(ctx); err == nil {
		t.Fatal("cancelled shutdown succeeded")
	}
	if !cell.module.IsClosed() {
		t.Fatal("cancelled shutdown did not close the module")
	}
	if err := cell.Shutdown(context.Background()); err == nil {
		t.Fatal("shutdown entered a closed module")
	}
}
