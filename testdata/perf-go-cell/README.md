# Ordinary-Go performance reactor fixture

This independent standard-library-only module exercises an ordinary Go runtime
inside Pulp's WASI reactor ABI. It is a synthetic workload, not an application
or a production-memory qualification. It imports no Fiber/Pulp SDK and requests
no Pulp capabilities. Ordinary Go still imports `wasi_snapshot_preview1` runtime
functions (time, randomness, scheduling, arguments/environment and file-descriptor
operations). Run with no preopened files, empty/discarded stdio and no forwarded
host environment, as the perf runner does. It is not literally import-free like
the generated core-WASM fixture.

Build with Go **1.25.13**, from this directory:

```sh
GOWORK=off GOPROXY=off go test ./...
GOWORK=off GOPROXY=off GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 \
  go build -buildmode=c-shared -trimpath -o /tmp/pulp-perf-go-cell.wasm .
```

No downloads, provider credentials, environment files or application data are
needed. The resulting WASM is supplied explicitly to `pulp-perf -workload go
-go-wasm /tmp/pulp-perf-go-cell.wasm` from the runtime checkout. Do not commit the
built binary. For reproducible measurements also pin native toolchain, wazero,
cache state, host/guest GC choices, memory limits and process settings.

`pulp_init(ptr,len)` requires bounded JSON (at most 4096 bytes):

```json
{"state_bytes":1048576,"payload_bytes":1024,"gc_percent":100}
```

Both byte counts are required unsigned integers; zero is valid. State is at most
32 MiB and payload at most 1 MiB. Unknown fields and trailing JSON are rejected.
`gc_percent` is optional, explicitly defaults to 100 and accepts -1 through 1000;
-1 disables automatic GC and can exhaust a finite memory cap. Init replaces and
touches the state with 0x5a, resets the private uint32 counter and applies that
GC setting. Invalid configuration returns nonzero without applying a new state.

The six-argument `pulp_on_call` accepts:

- `perf.echo`: returns a fresh copy of the argument, bounded by configured payload.
- `perf.counter`: returns the incremented private counter as four little-endian bytes.
- `perf.stats`: returns numeric JSON with `schema_version:1`, `heap_alloc_bytes`,
  `heap_sys_bytes`, `sys_bytes`, `gc_cycles`, `gogc_percent`, `state_bytes` and
  `retained_buffers`. Sample outside timed echo loops. These are logical guest-Go
  counters, not process RSS, and must not be added to overlapping host metrics.

Input buffers allocated by `pulp_alloc` and independent response buffers remain
live in a retained heap map until `pulp_free`. The host copies the response and
frees it separately from the inputs. Free is idempotent and does not trust its
size argument. An empty-argument stats query normally observes two caller-owned
buffers (provider name and output parameters); its own response is allocated
*after* that snapshot. Compare identical queries rather than expecting zero.
Allocation requests above 1 MiB + 4096 bytes return null. Lifecycle step is a no-op;
shutdown releases retained buffers/state. No application behavior or provider
operations occur.

The pinned build's declared initial memory is 40 pages (2.5 MiB), with no binary
maximum. That is an instantiation minimum, **not** a sufficient runtime budget.
Start controlled benchmarks with an explicit 1024-page (64 MiB) per-instance cap
and the runner's 256 MiB aggregate cap. A tiny 4096-byte-state/64-byte-payload smoke
passed at this limit; that does not establish a minimum safe limit for larger
states, disabled GC or sustained traffic. For larger experiments the runner may
permit up to 2048 pages (128 MiB) per instance while retaining the aggregate cap.
The 32 MiB state policy does not promise every valid configuration fits 64 MiB:
Go heap targets, response copies and transient allocations also need headroom.
Never reuse the core-WASM fixture's state-only memory-size formula for this Go
runtime fixture, and never silently raise caps after an OOM.
