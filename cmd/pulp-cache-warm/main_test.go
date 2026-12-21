package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

func TestApplicationWasmPathsWarmsPhysicalArtifactsInsteadOfFusedLogicalMembers(t *testing.T) {
	a := &manifest.CellSpec{Name: "a", WASMPath: "unused-a.wasm"}
	b := &manifest.CellSpec{Name: "b", WASMPath: "unused-b.wasm"}
	c := &manifest.CellSpec{Name: "orchestrator", WASMPath: "orchestrator.wasm"}
	app := &manifest.Application{
		Placements: []manifest.CellPlacement{{Spec: a}, {Spec: b}, {Spec: c}},
		ExecutionUnits: []manifest.ExecutionUnit{{
			Artifact: &manifest.CellSpec{Name: "fused", WASMPath: "physical.wasm"},
			Members:  []string{"a", "b"},
		}},
	}
	if got := applicationWasmPaths(app); !reflect.DeepEqual(got, []string{"physical.wasm", "orchestrator.wasm"}) {
		t.Fatalf("physical modules = %v", got)
	}
}

func TestWarmCompilesDiscoveredModulesIntoPersistentCache(t *testing.T) {
	root := t.TempDir()
	module := filepath.Join(root, "nested", "cell.wasm")
	if err := os.MkdirAll(filepath.Dir(module), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(module, []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignore.txt"), []byte("not wasm"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "cache")
	if err := warm(context.Background(), cache, []string{root}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("persistent compilation cache is empty")
	}
}

func TestWasmPathsRejectsEmptyInputTree(t *testing.T) {
	if _, err := wasmPaths([]string{t.TempDir()}); err == nil {
		t.Fatal("empty input tree was accepted")
	}
}

func TestWarmCoversSupervisedAndSharedRuntimeWithoutColdCompilation(t *testing.T) {
	ctx := context.Background()
	// (module (func (export "answer") (result i32) i32.const 42))
	wasm := []byte{
		0, 0x61, 0x73, 0x6d, 1, 0, 0, 0,
		1, 5, 1, 0x60, 0, 1, 0x7f,
		3, 2, 1, 0,
		7, 10, 1, 6, 'a', 'n', 's', 'w', 'e', 'r', 0, 0,
		10, 6, 1, 4, 0, 0x41, 42, 0x0b,
	}
	root := t.TempDir()
	module := filepath.Join(root, "cell.wasm")
	if err := os.WriteFile(module, wasm, 0600); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(root, "cache")
	if err := warm(ctx, cacheDir, []string{module}); err != nil {
		t.Fatal(err)
	}
	files := func() map[string]int64 {
		result := map[string]int64{}
		if err := filepath.Walk(cacheDir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !info.IsDir() {
				result[path] = info.ModTime().UnixNano()
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := files()
	if len(before) == 0 {
		t.Fatal("warmer wrote no persistent modules")
	}
	// Each mode gets a fresh cache/runtime: only the persisted image cache
	// can satisfy these loads, not the warmer's in-memory compiled modules.
	for _, interruptible := range []bool{false, true} {
		cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCompilationCache(cache).WithCloseOnContextDone(interruptible))
		mod, err := runtime.Instantiate(ctx, wasm)
		if err != nil {
			t.Fatal(err)
		}
		values, err := mod.ExportedFunction("answer").Call(ctx)
		if err != nil || len(values) != 1 || values[0] != 42 {
			t.Fatalf("interruptible=%v: result=%v, error=%v", interruptible, values, err)
		}
		if err := runtime.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if err := cache.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if after := files(); !reflect.DeepEqual(before, after) {
		t.Fatal("runtime had to create or rewrite compilation-cache entries after image warming")
	}
}
