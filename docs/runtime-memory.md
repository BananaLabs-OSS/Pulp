# Runtime memory controls

`PULP_MEMORY_DIAGNOSTICS=true` adds bounded startup counters at cell loading,
compilation, and initialization. Logs include cell/stage names, guest memory
size, Go heap counters, and process/cgroup memory counters. Cgroup counters
resolve the process's actual membership through its mount roots, including
nested cgroup v1/v2 mounts. Existing numeric fields retain zero when unavailable;
explicit `*_available` flags distinguish missing counters from an observed zero.
An unavailable or unlimited local cgroup maximum has `cgroup_max_available=false`;
the local maximum does not account for tighter ancestor limits. Anonymous and
file-cache counters overlap other memory views, and cgroup peak is historical,
not reset for this startup. Reads are bounded, sequential observations. It does
not inspect guest data or log paths, configuration or credentials; leave it unset
for ordinary lifecycle-only logging.

The native host and every Go WASM guest have separate garbage collectors.
Host `GOMEMLIMIT` and `GOGC` do not configure guest heaps. The explicit
`PULP_GUEST_GOGC` setting forwards only that value as guest `GOGC`, in both
isolated and cached module loaders. An unset value preserves Go's guest
default; native `GOGC` is never inherited implicitly.

`PULP_INIT_PARALLELISM` bounds the number of cells initialized simultaneously
inside each application. Unset or `0` preserves unbounded initialization;
`1` initializes serially while retaining dependency order. Negative or invalid
values fail startup. This setting does not serialize runtime requests.

`PULP_LINEAR_MEMORY_MMAP=true` opts 64-bit Linux (amd64/arm64) hosts into
demand-paged guest linear memory. Each instance reserves its own maximum virtual
address range; the kernel supplies physical pages as the guest touches them.
Growth preserves the backing address instead of copying the guest heap into a
larger Go allocation. Guest memory limits and bounds checks remain unchanged,
and closing an instance releases its reservation. Other platforms and unset
values retain the existing allocator. If the OS refuses a reservation, a warning
identifies fallback to a fixed-address Go buffer, which can commit the full
maximum. Qualify both cold startup and sustained work under the actual container
limit before enabling this option in a deployment.

Mapped guest memory and compiled machine code are outside Go's managed heap.
`GOMEMLIMIT` therefore does not bound total process memory: use process RSS and
cgroup anonymous/kernel counters alongside Go heap diagnostics. A successful
short startup test does not prove a long-running maintenance budget.

Wazero's disk cache depends on the WASM bytes, runtime version, interruption
mode, and CPU features. A cache prepared during an image build may miss on the
deployment CPU. Do not qualify a memory-constrained release solely with a warm
local cache.

`pulp-cache-warm -cache DIR -host HOST` validates a host composition and compiles
its selected physical artifacts in both execution modes. Fused logical members
are replaced by their selected execution-unit artifacts. The command does not
instantiate guests, run migrations, or invoke application capabilities. Running
it as a separate startup process releases compilation allocations before the
long-lived application loads its guest heaps. Retain the same cache directory
for the application, and verify an empty-cache start at the deployment limits.

`pulp-wasm-pack -input MODULE.wasm -output MODULE.wasm` combines sparse active
data segments before release pinning and cache warming. Go-linked guests may
contain tens of thousands of segments; their runtime metadata can outweigh the
payload. The packer preserves every non-data section byte-for-byte and fills
only initially zero gaps in a locally defined, unshared memory. It rejects
imported memory, passive/index-addressed segments, nonconstant offsets,
overlapping or unordered segments, out-of-bounds data, and spans over 256 MiB.
Use validated inputs; validate the resulting module through the normal runtime
compiler and regenerate its manifest digest. The output digest changes even
though code and initial memory are unchanged. An unsupported input fails the
build rather than silently changing its semantics.
