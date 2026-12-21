// pulp-perf runs one bounded synthetic Pulp benchmark per process.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/BananaLabs-OSS/Pulp/perf"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("pulp-perf", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	cfg := perf.Config{}
	flags.StringVar(&cfg.Workload, "workload", "core", "core or go fixture workload")
	flags.StringVar(&cfg.ModulePath, "go-wasm", "", "explicit built testdata/perf-go-cell WASM artifact")
	pages := flags.Uint("memory-pages", 0, "Go fixture memory cap in 64 KiB pages (default 1024)")
	flags.Func("guest-gogc", "Go guest GC percent (-1..1000; default 100)", func(s string) error {
		v, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		cfg.GuestGOGC = &v
		return nil
	})
	flags.StringVar(&cfg.Mode, "mode", "isolated", "isolated or shared WASI-only runtime")
	flags.IntVar(&cfg.Instances, "instances", 4, "private guest instances (1..16)")
	flags.IntVar(&cfg.Calls, "calls", 10000, "total round-robin echo calls across all bursts")
	flags.IntVar(&cfg.Concurrency, "concurrency", 1, "fixed worker count1..16; may exceed instances")
	flags.IntVar(&cfg.Bursts, "bursts", 1, "bursts1..10 sharing the total call count")
	flags.DurationVar(&cfg.BurstPause, "burst-pause", 0, "cancellable pause between bursts, at most1s")
	flags.DurationVar(&cfg.IdleAfter, "idle-after", 0, "cancellable idle after final burst, at most5s; no forced GC")
	payload := flags.Uint("payload-bytes", 1024, "echo payload bytes (at most 1 MiB)")
	state := flags.Uint("state-bytes", 1<<20, "touched state bytes per guest (at most 32 MiB)")
	flags.DurationVar(&cfg.Timeout, "timeout", time.Minute, "whole workload deadline (at most 10m)")
	cacheDir := flags.String("cache-dir", "", "explicit persistent compilation cache; default fresh temporary cache")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *payload > 1<<20 || *state > 32<<20 || *pages > 2048 {
		return fmt.Errorf("payload/state exceeds benchmark budget")
	}
	cfg.PayloadBytes = uint32(*payload)
	cfg.StateBytes = uint32(*state)
	cfg.MemoryPages = uint32(*pages)
	cacheKind := "explicit-directory-state-unverified"
	if *cacheDir == "" {
		dir, err := os.MkdirTemp("", "pulp-perf-cache-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		*cacheDir = dir
		cacheKind = "fresh-private-directory"
	}
	// Set once, before any host runtime is created. No production environment or
	// credentials are forwarded to the generated fixture.
	if err := os.Setenv("PULP_WAZERO_CACHE", *cacheDir); err != nil {
		return err
	}
	report, err := perf.Run(context.Background(), cfg)
	if err != nil {
		return err
	}
	if cacheKind == "fresh-private-directory" {
		if err = os.RemoveAll(*cacheDir); err != nil {
			return fmt.Errorf("remove private compilation cache: %w", err)
		}
	}
	result := struct {
		PersistentCache string      `json:"persistent_compilation_cache"`
		Report          perf.Report `json:"report"`
	}{cacheKind, report}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
