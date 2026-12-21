# Measuring Pulp runtime performance

`pulp-perf` measures the actual scoped Pulp loaders and call ABI with either a
generated, import-free core-WASM fixture or an ordinary-Go/WASI fixture. It creates private guest instances, touches a
configurable state region, verifies independent counters, then performs bounded
round-robin echo calls, serially by default. It has no network, application data, or capability
bindings. It does not change production configuration.

The default `-workload core` isolates runtime and ABI overhead. To include a Go
guest runtime, collector, heap state, and independent response allocations,
first build the standalone fixture from its own module:

```sh
cd testdata/perf-go-cell
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -trimpath -o /tmp/perf-go-cell.wasm .
cd ../..
/tmp/pulp-perf -workload go -go-wasm /tmp/perf-go-cell.wasm -mode shared -guest-gogc 100
```

Use the module's pinned Go version; the fixture has no external dependencies.
Supply only the trusted local fixture build and keep its path stable while
running. The CLI checks regular-file type, limits the module read to 16 MiB,
copies it into its private temporary directory, and reports its digest rather
than its local source path. This is a benchmark operator interface, not an
untrusted module-upload endpoint. A substituted module must satisfy the fixture
ABI and stats contract to complete; the label alone cannot attest its compiler.

The Go workload defaults to a 64 MiB per-instance cap (`-memory-pages 1024`).
Each page is 64 KiB. Configured guest caps total at most 256 MiB; the Go runtime
and compiler consume additional native memory outside that guest cap. This cap
is a controlled starting point, not a recommended application production limit.
`-guest-gogc` sets only the fixture's collector, via its init configuration;
omitting it uses 100. A smaller value generally trades more collection work for
less heap headroom and must be measured. `-1` disables collection and can exhaust
the capped guest. The core workload rejects Go-only options.

Go reports include per-instance guest runtime statistics after initialization
and after calls. These logical heap/system counters overlap RSS/cgroup views;
do not add them to host memory. Sampling calls themselves allocate, and the
guest statistics precede their response serialization. `retained_buffers`
includes the stats request's own name/out-parameter buffers (normally two), so
the harness compares equal baseline/final queries rather than requiring zero.
It rejects a workload that leaves additional pinned call buffers behind.

From this module, using its pinned Go toolchain:

```sh
go build -o /tmp/pulp-perf ./cmd/pulp-perf
/tmp/pulp-perf -mode isolated -instances 4 -calls 10000 > /tmp/isolated.json
/tmp/pulp-perf -mode shared -instances 4 -calls 10000 > /tmp/shared.json
```

Each invocation starts a fresh process and, by default, a fresh temporary disk
compilation cache that is removed afterward. `-cache-dir /tmp/my-pulp-cache`
allows deliberate reuse across invocations. The report labels that directory's
state unverified: directory reuse does not prove a machine-code cache hit. The
library API uses the host's existing process-wide persistent compilation cache
and makes no cold-cache claim. Neither mode claims cold OS file caches.

`isolated` creates one runtime per guest. `shared` uses the existing ModuleCache
with one compatible WASI-only runtime, while retaining separate linear
memories and globals. This is compilation reuse, not fusion. Never extend this
sharing to incompatible host-import bindings or authority scopes.

Reports include module SHA256, platform/toolchain/wazero version, native GC
settings, interruptibility, guest memory page limit, configuration, per-instance
load/init times, nearest-rank p50/p95/p99 call latency, wall-clock throughput,
host allocations during calls, in-memory cache compilation count where known,
and memory before load, after initialization, after calls, and after closing.
Load time includes file reading, cache lookup/compilation, and instantiation;
these are not separately timed. Call latency excludes response verification;
throughput includes verification and timing overhead. Allocations include host
bookkeeping and any concurrent Go process activity. No forced GC is performed.
Closing resources does not imply immediate RSS reclamation.

The runtime settings record whether mapped guest memory was requested via
`PULP_LINEAR_MEMORY_MMAP=true` and supported on this platform; they do not prove
that every reservation succeeded (the allocator can fall back to heap memory).
The cleanup flag covers guest/runtime/cache closure and temporary module file
removal. The CLI also checks private temporary compilation-cache removal before
emitting success; explicitly supplied cache directories are retained.

Memory metrics cover overlapping scopes and **must not be added**. Go heap,
process RSS, and cgroup memory answer different questions; cgroup memory may
include other processes and file cache. A cgroup peak is its historical peak,
not a peak reset for this workload. Unavailable/unlimited OS values are `null`,
whereas zero is a valid observation. The reported cgroup maximum belongs to the
current group and does not resolve tighter ancestor limits. See
[runtime memory](runtime-memory.md) for guest GC and mapped-memory behavior.

The core fixture has no Go guest runtime or collector; the Go fixture adds those
mechanisms but still uses synthetic state and serial echo calls. Neither predicts
application startup, production RAM, game tick performance, concurrent tail
latency, or benefits from fusion. Extend workloads and collect representative
application evidence before changing memory limits or placement. No production
savings target is inferred from this microbenchmark.

Keep CPU load, Go/wazero versions, architecture, guest state, payload, instance
count, and cache preparation consistent. Run multiple independent samples,
alternate comparison order, and preserve failures. Do not benchmark during
builds or other CPU-intensive qualification. The bounded default is a starting
point, not a universal performance score or acceptance threshold.

For focused cache mechanics (hashing, warm leasing, contention, instantiation,
scope/config separation), run:

```sh
go test ./internal/host -run '^$' -bench '^BenchmarkModuleCache' -benchmem -count 3
```

These cache benchmarks use a different tiny fixture and no disk compilation
cache. Compare their results only with the same benchmark and configuration.

## Bounded bursts, contention and idle observations

`-calls` remains the total number of calls, including when `-bursts` is greater
than one. Bursts share that total evenly; the first remainder bursts get one
extra call. Each burst has at least one call. Defaults remain one burst, one
worker and no pause or idle window. Bounds are 1–10 bursts and 1–16 workers.
Workers may exceed guest instances to test serialized contention on a hot cell.

```sh
/tmp/pulp-perf -workload go -go-wasm /tmp/perf-go-cell.wasm \
  -mode shared -instances 4 -concurrency 4 -calls 10000 -bursts 5 \
  -burst-pause 100ms -idle-after 1s
```

The worker pool and producer queue are bounded by configured concurrency; there
is no goroutine per call. Job index deterministically selects a guest round-robin
across the whole workload. The existing cell mutex serializes calls to the same
guest. Parallel latency starts before the bounded producer enqueue, so it
includes producer backpressure, queue residence and cell-lock contention. Serial
latency retains its prior call-start-to-response meaning. Response verification
is outside each latency measurement; active-burst throughput includes it.

A report's `bursts` array contains counts, active wall time, latency, host
allocation counters and post-burst host/guest memory for each burst. Aggregate
call wall time is the sum of active bursts: pauses, idle and guest-stat sampling
are excluded. Allocation deltas include pool/bookkeeping allocations and other
process activity. `-burst-pause` is at most one second and occurs only between
bursts; `-idle-after` is at most five seconds after the final burst. Both are
context-cancellable and fit within the existing whole-run timeout. On errors or
cancellation all workers are joined before guest statistics or cleanup.

Post-burst and post-idle memory values are phase samples, **not sampled peaks**.
The `idle` report records the actual idle wait and observations afterward; no
forced GC or synthetic guest step runs during that wait. Sampling guest stats
itself allocates and can trigger normal GC after idle. The Go fixture's retained
buffer count is checked against its initial equal-query baseline after every
burst and after idle. A lower sample does not prove peak reduction, immediate
reclamation or suitability of a smaller production memory limit.

## Cold lifecycle and compilation-cache measurements

Measure cold lifecycle startup separately from steady-state call benchmarks.
Use separate initially empty wazero caches, preserve the application deadline,
and include all initialization and shutdown outcomes. A Go compiler cache and
a wazero machine-code cache are different layers; warming the former does not
establish that the latter is warm. Record the resolved wazero version and actual
compiler-input equality when comparing runtime changes.

Direct `Load`/`LoadScoped` use per-content/configuration/cache-domain compilation
admission. Each scoped runtime still compiles and owns its own module; followers
can benefit from a shared machine-code cache without sharing imports or mutable
state. Different keys remain concurrent, waiting callers retain their own
cancellation, and idle gates are removed. The separate `ModuleCache` retains its
existing coalescing and eviction semantics. No cross-process guarantee applies.

