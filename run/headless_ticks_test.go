package run

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/vmihailenco/msgpack/v5"
)

func TestHeadlessControllerTicksOnlyWhenOptedIn(t *testing.T) {
	wasm := buildLuaHarnessCell(t, filepath.Join("..", "testdata", "lua-math-engine"), "headless-ticks", t.TempDir())
	artifact, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "engine.wasm"), artifact, 0600); err != nil {
				t.Fatal(err)
			}
			writePlacementAppFile(t, root, "engine.cell.toml", fmt.Sprintf("name=\"engine\"\nversion=\"1\"\nwasm=\"engine.wasm\"\nidle_ticks=%t\nprovides=[\"math.ticks\"]\n", enabled))
			script := "return true"
			writePlacementAppFile(t, root, "app.lua", script)
			path := writePlacementAppFile(t, root, "pulp.app.toml", fmt.Sprintf("name=\"headless\"\nversion=\"1\"\ncells=[\"engine.cell.toml\"]\n[orchestrator]\nmanifest=\"engine.cell.toml\"\nscript=\"app.lua\"\nsha256=\"%x\"\n", sha256.Sum256([]byte(script))))
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			app, err := manifest.LoadApp(path)
			if err != nil {
				t.Fatal(err)
			}
			runtime := newDirectApplicationRuntime(app, DirectApplicationOptions{Logger: logger})
			if err := runtime.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer runtime.Shutdown(context.Background())
			cell := runtime.host.runtime.runtimes["engine"]
			if cell.declared["transport.http.inbound"] {
				t.Fatal("headless controller gained HTTP authority")
			}
			deadline := time.Now().Add(2 * time.Second)
			var ticks uint64
			for {
				wire, err := callRuntimeProvider(context.Background(), cell, "math.ticks", nil, logger)
				if err != nil {
					t.Fatal(err)
				}
				if err := msgpack.Unmarshal(wire, &ticks); err != nil {
					t.Fatal(err)
				}
				if ticks > 0 || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if (ticks > 0) != enabled {
				t.Fatalf("idle_ticks=%t, observed %d timer callbacks", enabled, ticks)
			}
		})
	}
}
