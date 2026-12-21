package perf

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sort"
	"time"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
)

// Config describes a bounded synthetic workload. Shared mode reuses compiled
// code in one WASI-only runtime; it still creates private guest instances.
type Config struct {
	// Workload defaults to core. The go workload requires the explicitly built
	// testdata/perf-go-cell artifact; its path is never emitted in reports.
	Workload     string        `json:"workload"`
	ModulePath   string        `json:"-"`
	MemoryPages  uint32        `json:"configured_memory_pages"`
	GuestGOGC    *int          `json:"configured_guest_gogc"`
	Mode         string        `json:"mode"`
	Instances    int           `json:"instances"`
	Calls        int           `json:"calls"`
	PayloadBytes uint32        `json:"payload_bytes"`
	StateBytes   uint32        `json:"state_bytes_per_instance"`
	Timeout      time.Duration `json:"timeout_ns"`
	Concurrency  int           `json:"concurrency"`
	Bursts       int           `json:"bursts"`
	BurstPause   time.Duration `json:"burst_pause_ns"`
	IdleAfter    time.Duration `json:"idle_after_ns"`
}

func (c Config) validate() error {
	if c.Concurrency < 0 || c.Concurrency > 16 || c.Bursts < 0 || c.Bursts > 10 || c.Bursts > c.Calls {
		return errors.New("concurrency must be1..16 and bursts1..10 with at least one call per burst")
	}
	if c.BurstPause < 0 || c.BurstPause > time.Second || c.IdleAfter < 0 || c.IdleAfter > 5*time.Second {
		return errors.New("burst pause must be0..1s and idle0..5s")
	}
	if c.Workload != "" && c.Workload != "core" && c.Workload != "go" {
		return errors.New("workload must be core or go")
	}
	if c.Workload == "go" && c.ModulePath == "" {
		return errors.New("go workload requires the built perf-go-cell WASM artifact")
	}
	if c.Workload != "go" && (c.ModulePath != "" || c.MemoryPages != 0 || c.GuestGOGC != nil) {
		return errors.New("module, memory-page and guest-GC options require the go workload")
	}
	if c.GuestGOGC != nil && (*c.GuestGOGC < -1 || *c.GuestGOGC > 1000) {
		return errors.New("guest GOGC must be -1..1000")
	}
	if c.Workload == "go" && (c.memoryPages() < 128 || c.memoryPages() > 2048) {
		return errors.New("go guest memory limit must be 128..2048 pages")
	}
	if c.Mode != "isolated" && c.Mode != "shared" {
		return errors.New("mode must be isolated or shared")
	}
	if c.Instances < 1 || c.Instances > 16 || c.Calls < 1 || c.Calls > 1000000 {
		return errors.New("instances must be 1..16; calls must be 1..1000000")
	}
	if c.PayloadBytes > 1<<20 || c.StateBytes > 32<<20 || uint64(c.Instances)*uint64(c.memoryPages())*65536 > 256<<20 {
		return errors.New("payload/state or aggregate guest memory exceeds benchmark budget")
	}
	if c.Timeout <= 0 || c.Timeout > 10*time.Minute {
		return errors.New("timeout must be positive and at most 10 minutes")
	}
	return nil
}

func (c Config) memoryPages() uint32 {
	if c.Workload == "go" {
		if c.MemoryPages != 0 {
			return c.MemoryPages
		}
		return 1024
	}
	return uint32((uint64(c.StateBytes) + 2*uint64(c.PayloadBytes) + 131071) / 65536)
}

type RuntimeSettings struct {
	WazeroVersion             string `json:"wazero_version"`
	MaxMemoryPagesPerInstance uint32 `json:"max_memory_pages_per_instance"`
	Interruptible             bool   `json:"interruptible"`
	HostEnvironmentForwarded  bool   `json:"host_environment_forwarded"`
	GuestMmapRequested        bool   `json:"guest_mmap_requested"`
	GuestMmapSupported        bool   `json:"guest_mmap_supported"`
	NativeGOGC                uint64 `json:"native_gogc_percent"`
	NativeGoMemoryLimitBytes  uint64 `json:"native_go_memory_limit_bytes"`
}

func settings(pages uint32) RuntimeSettings {
	s := RuntimeSettings{WazeroVersion: "unknown", MaxMemoryPagesPerInstance: pages, Interruptible: true, GuestMmapRequested: os.Getenv("PULP_LINEAR_MEMORY_MMAP") == "true", GuestMmapSupported: runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/tetratelabs/wazero" {
				s.WazeroVersion = dep.Version
				if dep.Replace != nil {
					s.WazeroVersion = dep.Replace.Version
				}
				break
			}
		}
	}
	samples := []metrics.Sample{{Name: "/gc/gogc:percent"}, {Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() == metrics.KindUint64 {
		s.NativeGOGC = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		s.NativeGoMemoryLimitBytes = samples[1].Value.Uint64()
	}
	return s
}

type PhaseMemory struct {
	BeforeLoad MemorySnapshot `json:"before_load"`
	AfterInit  MemorySnapshot `json:"after_init"`
	AfterCalls MemorySnapshot `json:"after_calls"`
	AfterClose MemorySnapshot `json:"after_close"`
}

// GuestMemoryStats describes one Go guest's logical runtime counters, not
// resident process memory. These overlap the host/RSS/cgroup views.
type GuestMemoryStats struct {
	SchemaVersion   int    `json:"schema_version"`
	HeapAllocBytes  uint64 `json:"heap_alloc_bytes"`
	HeapSysBytes    uint64 `json:"heap_sys_bytes"`
	SysBytes        uint64 `json:"sys_bytes"`
	GCCycles        uint64 `json:"gc_cycles"`
	GOGCPercent     int    `json:"gogc_percent"`
	StateBytes      uint32 `json:"state_bytes"`
	RetainedBuffers uint64 `json:"retained_buffers"`
}

type GuestPhases struct {
	AfterInit  []GuestMemoryStats `json:"after_init"`
	AfterCalls []GuestMemoryStats `json:"after_calls"`
}

type Latency struct {
	P50Ns int64 `json:"p50_ns"`
	P95Ns int64 `json:"p95_ns"`
	P99Ns int64 `json:"p99_ns"`
	MaxNs int64 `json:"max_ns"`
}

// Report is numeric metadata only. Memory scopes overlap and must not be added.
// Load includes file reading, compilation/cache lookup, and instantiation.
// Core and Go runtime fixtures are synthetic, not game or fusion benchmarks.
type Report struct {
	SchemaVersion      int             `json:"schema_version"`
	Workload           string          `json:"workload"`
	Config             Config          `json:"config"`
	GoVersion          string          `json:"go_version"`
	OS                 string          `json:"os"`
	Arch               string          `json:"arch"`
	GOMAXPROCS         int             `json:"gomaxprocs"`
	Runtime            RuntimeSettings `json:"runtime_settings"`
	ModuleSHA256       string          `json:"module_sha256"`
	LoadNs             []int64         `json:"load_ns_by_instance"`
	InitNs             []int64         `json:"init_ns_by_instance"`
	CallsWallNs        int64           `json:"calls_wall_ns"`
	CallsPerSecond     float64         `json:"calls_per_second"`
	Latency            Latency         `json:"call_latency"`
	HostAllocatedBytes uint64          `json:"host_allocated_bytes_during_calls"`
	HostAllocations    uint64          `json:"host_allocations_during_calls"`
	CacheCompilations  *uint64         `json:"in_memory_cache_compilations"`
	CacheEntries       *int            `json:"in_memory_cache_entries"`
	Memory             PhaseMemory     `json:"memory"`
	GuestMemory        *GuestPhases    `json:"go_guest_memory"`
	IsolationVerified  bool            `json:"private_instance_counters_verified"`
	CleanupVerified    bool            `json:"cleanup_verified"`
	Bursts             []BurstReport   `json:"bursts"`
	Idle               *IdleReport     `json:"idle"`
}

// Run measures the real Pulp loaders and call ABI with a core or Go fixture.
// Persistent compilation cache state is process-wide; Run deliberately
// makes no cold-cache claim. Use a new CLI process and private cache directory
// for a fresh persistent-cache sample. It neither tunes global GC nor forces GC.
func Run(ctx context.Context, cfg Config) (report Report, err error) {
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 1
	}
	if cfg.Bursts == 0 {
		cfg.Bursts = 1
	}
	if cfg.Workload == "" {
		cfg.Workload = "core"
	}
	if err = cfg.validate(); err != nil {
		return report, err
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if err = ctx.Err(); err != nil {
		return report, err
	}
	var wasm []byte
	if cfg.Workload == "go" {
		wasm, err = readFixtureModule(cfg.ModulePath)
	} else {
		wasm, err = SyntheticModule(cfg.StateBytes, cfg.PayloadBytes)
	}
	if err != nil {
		return report, err
	}
	dir, err := os.MkdirTemp("", "pulp-perf-module-")
	if err != nil {
		return report, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "fixture.wasm")
	if err = os.WriteFile(path, wasm, 0600); err != nil {
		return report, err
	}
	digest := sha256.Sum256(wasm)
	report = Report{SchemaVersion: 1, Workload: "synthetic-core-wasm-echo-v1", Config: cfg, GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH, GOMAXPROCS: runtime.GOMAXPROCS(0), ModuleSHA256: hex.EncodeToString(digest[:])}
	var initConfig []byte
	if cfg.Workload == "go" {
		report.Workload = "go-fixture-contract-echo-v1"
		report.GuestMemory = &GuestPhases{}
		initConfig, err = json.Marshal(struct {
			State   uint32 `json:"state_bytes"`
			Payload uint32 `json:"payload_bytes"`
			GC      *int   `json:"gc_percent,omitempty"`
		}{cfg.StateBytes, cfg.PayloadBytes, cfg.GuestGOGC})
		if err != nil {
			return report, err
		}
	}
	report.Memory.BeforeLoad = CaptureMemory()
	pages := cfg.memoryPages()
	report.Runtime = settings(pages)
	limits := &host.Limits{MaxMemoryPages: pages, CallTimeout: cfg.Timeout, Interruptible: true, DisableHostEnvironment: true}
	var shared wazero.Runtime
	var cache *host.ModuleCache
	var scope *host.ModuleCacheScope
	var cells []*host.Cell
	closed := false
	cleanup := func() error {
		if closed {
			return nil
		}
		closed = true
		var errs []error
		for i := len(cells) - 1; i >= 0; i-- {
			errs = append(errs, cells[i].Close(context.Background()))
		}
		if cache != nil {
			errs = append(errs, cache.Close(context.Background()))
		}
		if shared != nil {
			errs = append(errs, shared.Close(context.Background()))
		}
		return errors.Join(errs...)
	}
	defer func() { err = errors.Join(err, cleanup()) }()
	if cfg.Mode == "shared" {
		shared = host.NewRuntimeWithPersistentCompilationCache(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(pages).WithCloseOnContextDone(true))
		cache = host.NewModuleCache()
		scope, err = cache.NewScope(shared, host.ModuleRuntimeConfig{Fingerprint: fmt.Sprintf("perf-v2:pages=%d:interruptible=true:wasi-only-empty-env", pages)})
		if err != nil {
			return report, err
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for i := 0; i < cfg.Instances; i++ {
		if err = ctx.Err(); err != nil {
			return report, err
		}
		name := fmt.Sprintf("fixture-%d", i)
		placement, scopeErr := ext.NewScope("pulp-perf", "local", name, "sample")
		if scopeErr != nil {
			return report, scopeErr
		}
		spec := &manifest.CellSpec{Name: name, WASMPath: path}
		start := time.Now()
		var cell *host.Cell
		if scope != nil {
			cell, err = host.LoadScopedCached(ctx, spec, nil, limits, logger, placement, scope)
		} else {
			cell, err = host.LoadScoped(ctx, spec, nil, limits, logger, placement)
		}
		report.LoadNs = append(report.LoadNs, time.Since(start).Nanoseconds())
		if err != nil {
			return report, fmt.Errorf("load %d: %w", i, err)
		}
		cells = append(cells, cell)
		start = time.Now()
		err = cell.Init(ctx, initConfig)
		report.InitNs = append(report.InitNs, time.Since(start).Nanoseconds())
		if err != nil {
			return report, fmt.Errorf("init %d: %w", i, err)
		}
	}
	// Two rounds distinguish shared globals from genuinely private instances.
	for want := uint32(1); want <= 2; want++ {
		for _, cell := range cells {
			value, callErr := cell.Call(ctx, "perf.counter", nil)
			if callErr != nil {
				return report, callErr
			}
			if len(value) != 4 || binary.LittleEndian.Uint32(value) != want {
				return report, errors.New("private counter isolation check failed")
			}
		}
	}
	report.IsolationVerified = true
	if report.GuestMemory != nil {
		report.GuestMemory.AfterInit, err = readGuestStats(ctx, cells, cfg)
		if err != nil {
			return report, err
		}
	}
	report.Memory.AfterInit = CaptureMemory()
	payload := bytes.Repeat([]byte{0x5a}, int(cfg.PayloadBytes))
	latencies := make([]int64, cfg.Calls)
	offset := 0
	call := func(ctx context.Context, index int) ([]byte, error) {
		return cells[index%len(cells)].Call(ctx, "perf.echo", payload)
	}
	for burstIndex := 0; burstIndex < cfg.Bursts; burstIndex++ {
		count := burstCount(cfg.Calls, cfg.Bursts, burstIndex)
		samples := latencies[offset : offset+count]
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		callErr := executeBurst(ctx, offset, samples, cfg.Concurrency, payload, call)
		elapsed := time.Since(start).Nanoseconds()
		runtime.ReadMemStats(&after)
		if callErr != nil {
			return report, callErr
		}
		burst := BurstReport{Index: burstIndex, Calls: count, CallsWallNs: elapsed, Latency: summarizeLatency(samples), HostAllocatedBytes: after.TotalAlloc - before.TotalAlloc, HostAllocations: after.Mallocs - before.Mallocs}
		if elapsed > 0 {
			burst.CallsPerSecond = float64(count) * 1e9 / float64(elapsed)
		}
		if report.GuestMemory != nil {
			burst.GuestMemory, err = readGuestStats(ctx, cells, cfg)
			if err != nil {
				return report, err
			}
			if err = verifyRetainedBuffers(burst.GuestMemory, report.GuestMemory.AfterInit); err != nil {
				return report, err
			}
			report.GuestMemory.AfterCalls = burst.GuestMemory
		}
		burst.Memory = CaptureMemory()
		report.Memory.AfterCalls = burst.Memory
		report.CallsWallNs += burst.CallsWallNs
		report.HostAllocatedBytes += burst.HostAllocatedBytes
		report.HostAllocations += burst.HostAllocations
		report.Bursts = append(report.Bursts, burst)
		offset += count
		if burstIndex+1 < cfg.Bursts {
			if err = waitPhase(ctx, cfg.BurstPause); err != nil {
				return report, err
			}
		}
	}
	if report.CallsWallNs > 0 {
		report.CallsPerSecond = float64(cfg.Calls) * 1e9 / float64(report.CallsWallNs)
	}
	report.Latency = summarizeLatency(latencies)
	if cfg.IdleAfter > 0 {
		start := time.Now()
		if err = waitPhase(ctx, cfg.IdleAfter); err != nil {
			return report, err
		}
		idle := &IdleReport{ObservedNs: time.Since(start).Nanoseconds()}
		if report.GuestMemory != nil {
			idle.GuestMemory, err = readGuestStats(ctx, cells, cfg)
			if err != nil {
				return report, err
			}
			if err = verifyRetainedBuffers(idle.GuestMemory, report.GuestMemory.AfterInit); err != nil {
				return report, err
			}
		}
		idle.Memory = CaptureMemory()
		report.Idle = idle
	}
	if cache != nil {
		stats := cache.Stats()
		report.CacheCompilations = &stats.Compilations
		report.CacheEntries = &stats.Entries
	}
	if err = cleanup(); err != nil {
		return report, err
	}
	if err = os.RemoveAll(dir); err != nil {
		return report, err
	}
	report.CleanupVerified = true
	report.Memory.AfterClose = CaptureMemory()
	return report, nil
}

func readFixtureModule(name string) ([]byte, error) {
	// This is an explicitly supplied, trusted local build artifact, not an
	// attacker-controlled path. Reject accidental FIFOs/devices before Open,
	// then verify the opened file too. The caller must keep the path stable.
	before, statErr := os.Stat(name)
	if statErr != nil || !before.Mode().IsRegular() {
		return nil, errors.New("Go fixture must be a regular file")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, errors.New("open explicit Go fixture failed")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("Go fixture must be a regular file")
	}
	const maxBytes = 16 << 20
	if info.Size() > maxBytes {
		return nil, errors.New("Go fixture exceeds 16 MiB module budget")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, errors.New("read explicit Go fixture failed")
	}
	if len(b) > maxBytes {
		return nil, errors.New("Go fixture exceeds 16 MiB module budget")
	}
	if len(b) < 8 || !bytes.Equal(b[:8], []byte{0, 97, 115, 109, 1, 0, 0, 0}) {
		return nil, errors.New("Go fixture is not a core WASM v1 module")
	}
	return b, nil
}

func readGuestStats(ctx context.Context, cells []*host.Cell, cfg Config) ([]GuestMemoryStats, error) {
	stats := make([]GuestMemoryStats, 0, len(cells))
	wantGC := 100
	if cfg.GuestGOGC != nil {
		wantGC = *cfg.GuestGOGC
	}
	for i, cell := range cells {
		b, err := cell.Call(ctx, "perf.stats", nil)
		if err != nil {
			return nil, fmt.Errorf("guest %d stats: %w", i, err)
		}
		if len(b) > 4096 {
			return nil, errors.New("guest stats exceed 4096 bytes")
		}
		var sample GuestMemoryStats
		if err = json.Unmarshal(b, &sample); err != nil {
			return nil, fmt.Errorf("guest %d invalid stats", i)
		}
		if sample.SchemaVersion != 1 || sample.StateBytes != cfg.StateBytes || sample.GOGCPercent != wantGC || sample.HeapSysBytes == 0 || sample.SysBytes == 0 {
			return nil, fmt.Errorf("guest %d stats do not match Go fixture contract", i)
		}
		stats = append(stats, sample)
	}
	return stats, nil
}

func summarizeLatency(samples []int64) Latency {
	if len(samples) == 0 {
		return Latency{}
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	percentile := func(p int) int64 { return samples[(len(samples)*p+99)/100-1] }
	return Latency{P50Ns: percentile(50), P95Ns: percentile(95), P99Ns: percentile(99), MaxNs: samples[len(samples)-1]}
}
