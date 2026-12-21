package host

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

// Exercise the guest's real Go runtime, not just the module configuration.
func TestGuestGoGCIsExplicitAndWorksWithBothLoaders(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	wasm := filepath.Join(dir, "guest.wasm")
	if err := os.WriteFile(source, []byte(`package main
import "runtime/debug"
//go:wasmexport pulp_init
func initCell() int32 { return 0 }
//go:wasmexport pulp_step
func step() int32 { return 0 }
//go:wasmexport pulp_shutdown
func shutdown() int32 { return 0 }
//go:wasmexport guest_gc_percent
func gcPercent() int32 { return int32(debug.SetGCPercent(-1)) }
func main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-trimpath", "-o", wasm, source)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, output)
	}
	for _, cached := range []bool{false, true} {
		name := "isolated"
		if cached {
			name = "cached"
		}
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, setting string
				want          uint64
			}{
				{"default", "", 100}, {"explicit", "20", 20},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("GOGC", "7")
					t.Setenv("PULP_GUEST_GOGC", tc.setting)
					ctx := context.Background()
					scope, err := ext.NewScope("fixture", "blue", "gc", "primary")
					if err != nil {
						t.Fatal(err)
					}
					spec := &manifest.CellSpec{Name: "gc", WASMPath: wasm}
					var cell *Cell
					if cached {
						rt := wazero.NewRuntime(ctx)
						defer rt.Close(ctx)
						cache := NewModuleCache()
						defer cache.Close(ctx)
						cacheScope, scopeErr := cache.NewScope(rt, ModuleRuntimeConfig{Fingerprint: "guest-gc-test"})
						if scopeErr != nil {
							t.Fatal(scopeErr)
						}
						cell, err = LoadScopedCached(ctx, spec, nil, nil, nil, scope, cacheScope)
					} else {
						cell, err = LoadScoped(ctx, spec, nil, nil, slog.Default(), scope)
					}
					if err != nil {
						t.Fatal(err)
					}
					defer cell.Close(ctx)
					got, err := cell.module.ExportedFunction("guest_gc_percent").Call(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if len(got) != 1 || got[0] != tc.want {
						t.Fatalf("guest GC = %v, want %d", got, tc.want)
					}
				})
			}
		})
	}
}
