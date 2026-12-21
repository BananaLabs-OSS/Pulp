// Command pulp-cache-warm compiles every WASM module below one or more paths
// into Pulp's persistent wazero cache without instantiating or initializing a
// cell. A build-time cache is an optimization, not a portable startup guarantee:
// wazero also keys compiled code by CPU features. Run it as a separate startup
// process on the target CPU to bound compilation memory before loading guests.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

func main() {
	cacheDir := flag.String("cache", "", "destination directory for the persistent wazero cache")
	hostPath := flag.String("host", "", "warm the selected physical modules of a host manifest without initializing guests")
	flag.Parse()
	if *cacheDir == "" || (*hostPath == "" && flag.NArg() == 0) || (*hostPath != "" && flag.NArg() != 0) {
		fmt.Fprintln(os.Stderr, "usage: pulp-cache-warm -cache DIR [-host HOST | PATH [PATH...]]")
		os.Exit(2)
	}
	paths := flag.Args()
	if *hostPath != "" {
		var err error
		paths, err = hostWasmPaths(*hostPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve pulp host: %v\n", err)
			os.Exit(1)
		}
	}
	if err := warm(context.Background(), *cacheDir, paths); err != nil {
		fmt.Fprintf(os.Stderr, "warm pulp cache: %v\n", err)
		os.Exit(1)
	}
}

func hostWasmPaths(path string) ([]string, error) {
	h, err := manifest.LoadHost(path)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, app := range h.Applications {
		paths = append(paths, applicationWasmPaths(app.Application)...)
	}
	return wasmPaths(paths)
}

func applicationWasmPaths(app *manifest.Application) []string {
	var paths []string
	fused := make(map[string]bool)
	for _, unit := range app.ExecutionUnits {
		paths = append(paths, unit.Artifact.WASMPath)
		for _, member := range unit.Members {
			fused[member] = true
		}
	}
	for _, placement := range app.Placements {
		if !fused[placement.Spec.Name] {
			paths = append(paths, placement.Spec.WASMPath)
		}
	}
	return paths
}

func warm(ctx context.Context, cacheDir string, roots []string) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	paths, err := wasmPaths(roots)
	if err != nil {
		return err
	}
	cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
	if err != nil {
		return err
	}
	defer cache.Close(ctx)
	// Supervised capability-bearing cells are interruptible; the shared
	// import-free runtime is not. Wazero includes this flag in its module ID,
	// so warming only the default mode leaves most production cells cold.
	for _, interruptible := range []bool{false, true} {
		if err := warmMode(ctx, cache, paths, interruptible); err != nil {
			return err
		}
	}
	fmt.Printf("warmed %d WASM modules in both execution modes in %s\n", len(paths), cacheDir)
	return nil
}

func warmMode(ctx context.Context, cache wazero.CompilationCache, paths []string, interruptible bool) error {
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCompilationCache(cache).WithCloseOnContextDone(interruptible))
	defer runtime.Close(ctx)
	for _, path := range paths {
		wasm, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		compiled, compileErr := runtime.CompileModule(ctx, wasm)
		if compileErr != nil {
			return fmt.Errorf("compile %s: %w", path, compileErr)
		}
		if closeErr := compiled.Close(ctx); closeErr != nil {
			return fmt.Errorf("close %s: %w", path, closeErr)
		}
	}
	return nil
}

func wasmPaths(roots []string) ([]string, error) {
	unique := make(map[string]struct{})
	for _, root := range roots {
		info, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if strings.EqualFold(filepath.Ext(root), ".wasm") {
				unique[root] = struct{}{}
			}
			continue
		}
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !entry.IsDir() && strings.EqualFold(filepath.Ext(path), ".wasm") {
				unique[path] = struct{}{}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(unique) == 0 {
		return nil, errors.New("no WASM modules found")
	}
	paths := make([]string, 0, len(unique))
	for path := range unique {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths, nil
}
