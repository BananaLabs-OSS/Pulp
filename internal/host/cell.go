package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BananaLabs-OSS/Pulp/abi"
	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

// Resource-limit defaults applied to every cell unless the manifest
// overrides them. They bound a single cell so a buggy or hostile cell
// cannot OOM the host or wedge all co-located cells with an infinite loop.
const (
	// DefaultMaxMemoryPages caps a cell's WASM linear memory. wazero's bare
	// default is the wasm maximum (65536 pages = 4 GiB), which lets one cell
	// grow until the host process is OOM-killed. 4096 pages = 256 MiB is a
	// generous per-cell budget that still leaves headroom for co-located
	// cells; override per-cell via manifest `max_memory_pages`.
	DefaultMaxMemoryPages uint32 = 4096

	// DefaultCallTimeout bounds a single pulp_init / pulp_step / pulp_on_call
	// invocation. Combined with WithCloseOnContextDone, a cell that loops
	// forever inside a call traps and returns at the deadline instead of
	// pinning a core and the cell mutex; override via `call_timeout_ms`.
	DefaultCallTimeout = 30 * time.Second

	// DefaultMaxMessageBytes bounds one event payload, sibling-call argument,
	// or sibling-call response. A cell has a fixed linear-memory budget and
	// guest allocators intentionally retain their high-water mark, so allowing
	// an unbounded message lets one request permanently consume a cell.
	DefaultMaxMessageBytes = 8 * 1024 * 1024
)

// Limits are the per-cell resource bounds applied at instantiation and on
// every WASM call. A nil *Limits (or a zero field) falls back to the
// Default* values above.
type Limits struct {
	// DisableHostEnvironment gives guests an empty environment instead of the legacy curated host values.
	DisableHostEnvironment bool
	// MaxMemoryPages caps linear memory in 64 KiB pages. 0 => default.
	MaxMemoryPages uint32
	// CallTimeout bounds a single WASM entry point. 0 => default.
	CallTimeout time.Duration

	// Interruptible opts this cell into wazero's WithCloseOnContextDone.
	// It is intentionally off by default: ordinary caller cancellation must not
	// close a long-lived reactor module that happens to be serving that call.
	// Use it only with an external supervisor that can re-instantiate a runaway
	// cell after the interrupted call closes its module.
	Interruptible bool
	// DisableInterruptible is retained for source compatibility. It wins over
	// Interruptible when both fields are supplied.
	DisableInterruptible bool
}

func (l *Limits) interruptible() bool { return l != nil && l.Interruptible && !l.DisableInterruptible }

func (l *Limits) maxMemoryPages() uint32 {
	if l != nil && l.MaxMemoryPages != 0 {
		return l.MaxMemoryPages
	}
	return DefaultMaxMemoryPages
}

func (l *Limits) callTimeout() time.Duration {
	if l != nil && l.CallTimeout != 0 {
		return l.CallTimeout
	}
	return DefaultCallTimeout
}

// Cell is a single loaded WASM module with the three required Pulp exports.
type cellCapabilityBinding struct {
	capability Capability
	retired    bool
}

type Cell struct {
	capabilityBindings []cellCapabilityBinding
	name               string
	scope              ext.Scope
	runtime            wazero.Runtime
	module             api.Module
	// closeModule owns this cell's module lifetime. Legacy loads close their
	// private runtime; cache-aware loads close only their module-cache lease so
	// sibling instances can keep using the shared compilation runtime.
	closeModule func(context.Context) error

	initFn     api.Function
	stepFn     api.Function
	shutdownFn api.Function
	// Lazily resolved per-instance handles. ExportedFunction creates a fresh
	// wazero call engine and stack; allocator calls must reuse their handles.
	// Access is serialized by mu, just like the lifecycle and provider handles.
	allocFn api.Function
	freeFn  api.Function
	// initErrorPtrFn/initErrorLenFn are optional failure-only diagnostics from
	// Fiber cells. Normal guest stdout/stderr remains discarded.
	initErrorPtrFn api.Function
	initErrorLenFn api.Function
	callErrorPtrFn api.Function
	callErrorLenFn api.Function
	// snapshotFn/restoreFn are the optional live-migration ABI. They must be
	// exported as a complete, signature-valid pair; loaders reject partial or
	// malformed implementations before the cell becomes visible.
	snapshotFn         api.Function
	restoreFn          api.Function
	snapshotErrorPtrFn api.Function
	snapshotErrorLenFn api.Function
	restoreErrorPtrFn  api.Function
	restoreErrorLenFn  api.Function

	// onCallFn is the optional pulp_on_call export. Cells that
	// declare `provides = [...]` in their manifest must export this;
	// cells that only consume do not need it. Resolved at Load time.
	onCallFn api.Function

	// postReturnFn is the OPTIONAL pulp_post_return export. A cell exports it
	// only when it returns a canonical-ABI (witcell) pointer-tree response that
	// the host must tree-free after lifting. It is resolved at Load time but is
	// NOT a required export: legacy msgpack cells (Evolution, Sessions-Gene,
	// minecraft-resolver, …) do not export it and stay on the opaque Call path
	// entirely unchanged. Its presence is the sole gate for CallTyped — see
	// ExportsPostReturn / CallTyped.
	postReturnFn api.Function

	// idleInputPtr is a host-owned reusable StepEnvelope buffer for idle
	// polling. Idle envelopes are always the fixed header size, and no guest
	// code receives a payload from them, so the same allocation is safe to
	// overwrite after pulp_step returns. Keeping it avoids growing guest linear
	// memory on every no-work scheduler tick.
	idleInputPtr  uint32
	idleInputSize uint32

	// mu serializes entry points that execute WASM code. wazero modules
	// are not goroutine-safe, and sibling calls can enter the cell
	// concurrently with its own step loop — the mutex prevents race
	// conditions and re-entrant trap corruption.
	mu cellMutex
	// callWaiters gives synchronous provider calls priority over the idle step
	// loop. Without it, a busy idle loop can reacquire mu indefinitely and make
	// valid sibling work wait behind unnecessary idle ticks.
	callWaiters atomic.Int32

	// callTimeout bounds a single WASM entry point (Init/Step/Call/
	// Shutdown) on the HOST side only: it cancels the call's context but
	// does NOT trap a runaway wasm loop (we deliberately do not set
	// WithCloseOnContextDone — see Load). Bounding a runaway loop needs an
	// out-of-band supervisor; this just propagates host-side cancellation.
	callTimeout time.Duration

	log *slog.Logger
}

// callContext derives a deadline-bounded context for a single WASM call.
// The returned cancel must be called once the call returns. NOTE: this
// bounds only the HOST-side context — the runtime is deliberately NOT built
// WithCloseOnContextDone (see Load), so an elapsed deadline cancels the
// context but does not interrupt a runaway wasm loop.
func (p *Cell) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if p.callTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, p.callTimeout)
}

// lockForCall acquires p.mu for a sibling Call. Calls queue behind an active
// step until their context deadline; converting ordinary provider contention
// into a synthetic loopback error causes durable work to be dropped. A true
// A->B->A cycle is still bounded by the caller's existing call context.
func (p *Cell) lockForCall(ctx context.Context) bool {
	return p.mu.LockContext(ctx)
}

// Load reads the cell's WASM file, binds the host capabilities declared in
// its manifest, instantiates the module, and resolves the three required
// exports. Host capabilities are bound via the [Registry] before the cell
// module is instantiated so its imports resolve correctly.
//
// Passing a nil registry is valid — the cell gets only the WASI imports
// wazero provides by default and no Pulp host imports. Useful for tests.
//
// limits bounds the cell's memory; a nil *Limits applies the Default* values.
// WithMemoryLimitPages caps the cell so it cannot grow memory until it
// OOM-kills the host and every co-located cell.
//
// NOTE: we deliberately do NOT set wazero's WithCloseOnContextDone here. That
// flag closes the whole MODULE when a call's context is Done — fine for a
// one-shot run, but fatal for a long-lived REACTOR cell that we call
// repeatedly (Init→Step→…): the first per-call context's deferred cancel()
// tears the module down, so the next pulp_alloc traps with "module closed
// with exit_code(0)" — total cell death at first use. (Verified: enabling it
// regressed real-cell instantiation; the cell harness traps, plain instantiate
// works.) Bounding a runaway *wasm loop* therefore needs a supervisor that
// kills+restarts the cell out-of-band, not a per-call context close — deferred.
// The per-call callContext below still propagates host-side cancellation.
// wazero compilation cache shared by every cell in this host process. Created once,
// lazily; a failure (unwritable cache dir) leaves it nil and compilation falls back to
// the in-memory path (correct, just not persisted). Override the location with
// PULP_WAZERO_CACHE; default is <user cache>/pulp/wazero (temp dir as a last resort).
var (
	wazeroCacheOnce sync.Once
	wazeroCache     wazero.CompilationCache
)

func sharedWazeroCache() wazero.CompilationCache {
	wazeroCacheOnce.Do(func() {
		dir := os.Getenv("PULP_WAZERO_CACHE")
		if dir == "" {
			if d, err := os.UserCacheDir(); err == nil && d != "" {
				dir = filepath.Join(d, "pulp", "wazero")
			} else {
				dir = filepath.Join(os.TempDir(), "pulp-wazero-cache")
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return
		}
		if c, err := wazero.NewCompilationCacheWithDir(dir); err == nil {
			wazeroCache = c
		}
	})
	return wazeroCache
}

// NewRuntimeWithPersistentCompilationCache creates a runtime backed by the
// same process-wide, on-disk compilation cache used by capability-bearing
// cells. Multi-application hosts use this for their shared import-free-cell
// runtime so fused engines do not pay the full machine-code compilation cost
// on every container cold start. A missing or unwritable cache remains a
// correctness-preserving fallback to an ordinary runtime.
func NewRuntimeWithPersistentCompilationCache(ctx context.Context, config wazero.RuntimeConfig) wazero.Runtime {
	if config == nil {
		config = wazero.NewRuntimeConfig()
	}
	if cache := sharedWazeroCache(); cache != nil {
		config = config.WithCompilationCache(cache)
	}
	return wazero.NewRuntimeWithConfig(ctx, config)
}

// Load constructs a legacy name-scoped cell. New application runtimes should
// use LoadScoped so extensions can isolate mutable resources by application
// and instance as well as cell name.
func Load(ctx context.Context, spec *manifest.CellSpec, registry *Registry, limits *Limits, logger *slog.Logger) (*Cell, error) {
	return LoadScoped(ctx, spec, registry, limits, logger, ext.LegacyScope(spec.Name))
}

// LoadScoped reads a cell's WASM file and constructs it with its immutable
// application/cell placement. The public Load function remains the compatible
// legacy entry point for callers that do not yet have an application scope.
func LoadScoped(ctx context.Context, spec *manifest.CellSpec, registry *Registry, limits *Limits, logger *slog.Logger, scope ext.Scope) (*Cell, error) {
	if err := scope.Validate(); err != nil {
		return nil, fmt.Errorf("cell scope: %w", err)
	}
	memoryDiagnostic(logger, spec.Name, "load", 0)
	wasmBytes, err := os.ReadFile(spec.WASMPath)
	if err != nil {
		return nil, fmt.Errorf("read wasm: %w", err)
	}

	rtCfg := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(limits.maxMemoryPages())
	// Opt-in runaway interruptibility (see Limits.Interruptible). Enabling this
	// makes wazero insert periodic termination checks so a call whose context
	// hits its deadline unwinds instead of hanging — the mechanism the cell
	// Supervisor's runaway guard relies on. Left off by default so the reactor
	// caveat documented below (no WithCloseOnContextDone) holds for every
	// unsupervised cell exactly as before.
	if limits.interruptible() {
		rtCfg = rtCfg.WithCloseOnContextDone(true)
	}
	// Persistent compilation cache: wazero otherwise recompiles the ENTIRE wasm module on
	// every boot (a ~40 MB cell is several seconds of machine-code generation that blocks
	// the cell coming up). The cache keys on module content + wazero version, so the FIRST
	// boot compiles + writes the cache and every boot after loads the precompiled module —
	// turning a multi-second cold start into a near-instant one. Safe across cells/versions
	// (content-addressed); a best-effort nicety, so a cache-dir failure just skips it.
	compilationCache := sharedWazeroCache()
	if compilationCache != nil {
		rtCfg = rtCfg.WithCompilationCache(compilationCache)
	}
	r := wazero.NewRuntimeWithConfig(ctx, rtCfg)
	wasi_snapshot_preview1.MustInstantiate(ctx, r)

	// Compile first so we can inspect exports and decide which start function
	// to invoke (command "_start" vs reactor "_initialize").
	compiled, err := compileWithAdmission(ctx, r, wasmBytes, compileAdmissionConfig{kind: "host-default-runtime-v1", cacheDomain: compilationCache, memoryPages: limits.maxMemoryPages(), interruptible: limits.interruptible()})
	if err != nil {
		r.Close(ctx)
		return nil, fmt.Errorf("compile wasm: %w", err)
	}
	memoryDiagnostic(logger, spec.Name, "compiled", 0)

	p := &Cell{
		name:    spec.Name,
		scope:   scope,
		runtime: r,
		// Explicit compilation is not owned by Runtime.Close when the engine
		// belongs to a shared compilation cache. Release this handle exactly
		// once, after closing our private runtime and its instances.
		closeModule: func(ctx context.Context) error {
			return errors.Join(r.Close(ctx), compiled.Close(ctx))
		},
		callTimeout: limits.callTimeout(),
		log:         logger.With("cell", spec.Name),
	}

	// Bind host capabilities BEFORE instantiating the cell module so the
	// "pulp" host module exists when the cell's imports are resolved.
	if registry != nil {
		if err := registry.bind(ctx, r, spec, p); err != nil {
			return failedCellLoad(p, fmt.Errorf("bind capabilities: %w", err))
		}
	}

	startFn := "_start"
	if _, ok := compiled.ExportedFunctions()["_initialize"]; ok {
		startFn = "_initialize"
	}

	// WithSysWalltime / Nanotime / Nanosleep wire wazero's sys clocks
	// to the host OS. Without these the runtime returns a fixed
	// 2022-01-01 anchor for time.Now() inside cells — a trap that
	// silently corrupts anything involving real timestamps (DB rows,
	// TTLs, JWT exp checks).
	cfg := wazero.NewModuleConfig().
		// Cells must never inherit the host's stdin: a stdio MCP host owns that
		// stream for JSON-RPC, not its guest modules.
		WithStdin(bytes.NewReader(nil)).
		// A cell is never allowed to share a host protocol stream (MCP uses
		// stdout). Host logging remains available through slog; guest stdout is
		// intentionally discarded unless a future explicit per-cell sink exists.
		WithStdout(io.Discard).
		WithStderr(io.Discard).
		WithStartFunctions(startFn).
		WithName(spec.Name).
		WithSysWalltime().
		WithSysNanotime().
		WithSysNanosleep()
	// Forward a narrow, curated subset of host env to the cell so
	// WASIP1 `os.Getenv` works for the values cells expect. We
	// don't pass everything (cells are sandboxed, and arbitrary env
	// leakage is a supply-chain hazard) — just the keys that the
	// current cell ecosystem reads. Expand carefully as needed.
	if limits == nil || !limits.DisableHostEnvironment {
		for _, key := range []string{"HTTP_PORT", "TZ", "PROJX_PROJECT_ROOT", "PROJX_ACTIVE_PROJECT", "PROJX_HOST_EXE", "PROJX_SRC_DIR", "PROJX_WASM_OUT", "PROJX_GOWORK", "PROJX_HOST_OS", "PROJX_HOST_PID", "PROJX_RELAUNCH_SPEC", "PROJX_DESKTOP_EXE", "PROJX_XVFB_DIR", "PROJX_AI_KEY", "PROJX_AI_MODEL", "PROJX_AI_BASE_URL", "PROJX_SMART_CONTEXT", "PROJX_HOST_HOME", "PROJX_ROOT", "PROJX_AGENT", "PROJX_ALLOW_HOST"} {
			if v := os.Getenv(key); v != "" {
				cfg = cfg.WithEnv(key, v)
			}
		}

	}
	mod, err := r.InstantiateModule(withGuestMemoryAllocator(ctx), compiled, guestGoGCForLimits(cfg, limits))
	if err != nil {
		return failedCellLoad(p, fmt.Errorf("instantiate wasm: %w", err))
	}

	p.module = mod
	p.initFn = mod.ExportedFunction("pulp_init")
	p.stepFn = mod.ExportedFunction("pulp_step")
	p.shutdownFn = mod.ExportedFunction("pulp_shutdown")
	p.initErrorPtrFn = mod.ExportedFunction("pulp_init_error_ptr")
	p.initErrorLenFn = mod.ExportedFunction("pulp_init_error_len")
	p.callErrorPtrFn = mod.ExportedFunction("pulp_on_call_error_ptr")
	p.callErrorLenFn = mod.ExportedFunction("pulp_on_call_error_len")
	p.snapshotFn = mod.ExportedFunction("pulp_snapshot")
	p.restoreFn = mod.ExportedFunction("pulp_restore")
	p.snapshotErrorPtrFn = mod.ExportedFunction("pulp_snapshot_error_ptr")
	p.snapshotErrorLenFn = mod.ExportedFunction("pulp_snapshot_error_len")
	p.restoreErrorPtrFn = mod.ExportedFunction("pulp_restore_error_ptr")
	p.restoreErrorLenFn = mod.ExportedFunction("pulp_restore_error_len")
	p.onCallFn = mod.ExportedFunction("pulp_on_call")
	// Optional canonical-ABI tree-free export. Absent for every legacy msgpack
	// cell, which therefore stays on the unchanged opaque Call path.
	p.postReturnFn = mod.ExportedFunction("pulp_post_return")

	var missing []string
	if p.initFn == nil {
		missing = append(missing, "pulp_init")
	}
	if p.stepFn == nil {
		missing = append(missing, "pulp_step")
	}
	if p.shutdownFn == nil {
		missing = append(missing, "pulp_shutdown")
	}
	if len(missing) > 0 {
		return failedCellLoad(p, fmt.Errorf("missing required exports: %v", missing))
	}
	if err := p.validateSnapshotABI(); err != nil {
		return failedCellLoad(p, err)
	}

	return p, nil
}

// Init calls pulp_init with the given config bytes. Config is written into
// WASM linear memory; the cell receives (ptr, len).
func (p *Cell) Init(ctx context.Context, config []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.initFn == nil {
		return errors.New("cell is closed or not initialized")
	}

	callCtx, cancel, err := p.initContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	ptr, err := p.writeBytes(callCtx, config)
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	defer p.free(callCtx, ptr, uint32(len(config)))

	results, err := p.callGuest(callCtx, p.initFn, uint64(ptr), uint64(len(config)))
	if err != nil {
		return fmt.Errorf("pulp_init trap: %w", err)
	}
	if code := int32(results[0]); code != 0 {
		if diagnostic := p.initDiagnostic(callCtx); diagnostic != "" {
			return fmt.Errorf("pulp_init returned %d: %s", code, diagnostic)
		}
		return fmt.Errorf("pulp_init returned %d", code)
	}
	p.log.Info("init complete")
	if os.Getenv("PULP_MEMORY_DIAGNOSTICS") == "true" {
		var guestBytes uint32
		if memory := p.module.Memory(); memory != nil {
			guestBytes = memory.Size()
		}
		memoryDiagnostic(p.log, p.name, "initialized", guestBytes)
	}
	return nil
}

// Step encodes the envelope, writes it into WASM linear memory, and calls
// pulp_step. Returns the output handle (0 means no output).
func (p *Cell) Step(ctx context.Context, env abi.StepEnvelope) (outputHandle int32, err error) {
	if len(env.Payload) == 0 {
		// Idle ticks must never queue ahead of a provider call. TryLock also
		// closes the race between checking callWaiters and acquiring mu: if a
		// call already owns the cell, the idle tick yields immediately.
		if !p.mu.TryLock() {
			return 0, nil
		}
		if p.callWaiters.Load() > 0 {
			p.mu.Unlock()
			return 0, nil
		}
	} else {
		p.mu.Lock()
	}
	defer p.mu.Unlock()

	if p.stepFn == nil {
		return 0, errors.New("cell is closed")
	}

	callCtx, cancel := p.callContext(ctx)
	defer cancel()

	input := env.Encode()
	if len(input) > DefaultMaxMessageBytes {
		return 0, ErrMessageTooLarge
	}
	var ptr uint32
	if len(env.Payload) == 0 && p.idleInputPtr != 0 && p.idleInputSize >= uint32(len(input)) {
		if !p.module.Memory().Write(p.idleInputPtr, input) {
			return 0, fmt.Errorf("write idle envelope out of range at %d", p.idleInputPtr)
		}
		ptr = p.idleInputPtr
	} else {
		var err error
		ptr, err = p.writeBytes(callCtx, input)
		if err != nil {
			return 0, fmt.Errorf("write envelope: %w", err)
		}
		if len(env.Payload) == 0 {
			p.idleInputPtr = ptr
			p.idleInputSize = uint32(len(input))
		} else {
			defer p.free(callCtx, ptr, uint32(len(input)))
		}
	}

	results, err := p.callGuest(callCtx, p.stepFn, uint64(ptr), uint64(len(input)))
	if err != nil {
		return 0, fmt.Errorf("pulp_step trap: %w", err)
	}
	return int32(results[0]), nil
}

// Call invokes the cell's pulp_on_call export. Used by the sibling
// call path: when cell B calls pulp_call on cell A, the host routes it
// here, serialized against A's own step loop by the module mutex.
//
// Re-entrant cycles are rejected, not deadlocked: if A's step calls into
// B and B calls back into A (A->B->A), or a cell targets itself, the
// re-entry lands here while the same goroutine already holds A's mutex. A
// plain Lock() would hang the host forever; instead Call acquires via
// lockForCall. Waiting uses the caller's context only; a canceled/deadline
// context returns ErrReentrantCall for compatibility. Callers must supply a
// bounded context to bound synchronous sibling-call cycles.
//
// The cell receives (funcName, args) and writes a msgpack-encoded
// response via pulp_alloc. Returns the raw response bytes (copied out
// of WASM memory) or an error on trap / nonzero return code / missing
// export.
//
// HasProvider returns true iff the cell exports pulp_on_call.
func (p *Cell) HasProvider() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.onCallFn != nil
}

// ErrReentrantCall is the compatibility error for a provider call whose caller
// context expires while waiting for the cell. The lock cannot distinguish a
// true sibling cycle from ordinary contention; it adds no synthetic timeout.
var ErrReentrantCall = errors.New("re-entrant / loopback sibling call rejected (cell already executing)")

var ErrMessageTooLarge = fmt.Errorf("cell message exceeds %d-byte limit", DefaultMaxMessageBytes)

func (p *Cell) Call(ctx context.Context, funcName string, args []byte) ([]byte, error) {
	p.callWaiters.Add(1)
	defer p.callWaiters.Add(-1)
	// FIFO waiting is cancellable by the caller's context. Derive the existing
	// guest execution timeout only after acquiring the cell, as before.
	if !p.lockForCall(ctx) {
		return nil, ErrReentrantCall
	}
	defer p.mu.Unlock()

	if p.onCallFn == nil {
		return nil, fmt.Errorf("cell %q does not export pulp_on_call (or is closed)", p.name)
	}
	if len(funcName) > DefaultMaxMessageBytes || len(args) > DefaultMaxMessageBytes {
		return nil, ErrMessageTooLarge
	}

	callCtx, cancel := p.callContext(ctx)
	defer cancel()

	nameBytes := []byte(funcName)
	namePtr, err := p.writeBytes(callCtx, nameBytes)
	if err != nil {
		return nil, fmt.Errorf("write name: %w", err)
	}
	defer p.free(callCtx, namePtr, uint32(len(nameBytes)))

	var argsPtr uint32
	if len(args) > 0 {
		argsPtr, err = p.writeBytes(callCtx, args)
		if err != nil {
			return nil, fmt.Errorf("write args: %w", err)
		}
		defer p.free(callCtx, argsPtr, uint32(len(args)))
	}

	// Allocate 8 bytes for (respPtr, respLen) out-params.
	outPtr, err := p.alloc(callCtx, 8)
	if err != nil {
		return nil, fmt.Errorf("alloc out-params: %w", err)
	}
	defer p.free(callCtx, outPtr, 8)

	results, err := p.callGuest(callCtx, p.onCallFn,
		uint64(namePtr), uint64(len(nameBytes)),
		uint64(argsPtr), uint64(len(args)),
		uint64(outPtr), uint64(outPtr+4),
	)
	if err != nil {
		return nil, fmt.Errorf("pulp_on_call trap: %w", err)
	}
	if code := uint32(results[0]); code != 0 {
		if diagnostic := p.callDiagnostic(callCtx); diagnostic != "" {
			return nil, fmt.Errorf("pulp_on_call returned %d: %s", code, diagnostic)
		}
		return nil, fmt.Errorf("pulp_on_call returned %d", code)
	}

	respPtr, ok := p.module.Memory().ReadUint32Le(outPtr)
	if !ok {
		return nil, errors.New("read respPtr failed")
	}
	respLen, ok := p.module.Memory().ReadUint32Le(outPtr + 4)
	if !ok {
		return nil, errors.New("read respLen failed")
	}
	if respLen == 0 {
		return nil, nil
	}
	if respLen > DefaultMaxMessageBytes {
		return nil, ErrMessageTooLarge
	}
	resp, ok := p.module.Memory().Read(respPtr, respLen)
	if !ok {
		return nil, errors.New("read response bytes failed")
	}
	out := make([]byte, len(resp))
	copy(out, resp)
	// Fiber's legacy sibling dispatcher pins this response in the same
	// allocTable as pulp_alloc specifically until the host has copied it.
	// Release it now: retaining it leaks one guest buffer per successful
	// cross-cell call and eventually exhausts the fixed WASM memory cap.
	p.free(callCtx, respPtr, respLen)
	return out, nil
}

// ErrNoPostReturn is returned by CallTyped when the target cell does not
// export pulp_post_return. Such cells are not canonical-ABI (witcell) cells;
// use the opaque Call path for them instead.
var ErrNoPostReturn = errors.New("cell does not export pulp_post_return (use Call for the opaque []byte path)")

// ExportsPostReturn reports whether the cell exports pulp_post_return, i.e.
// whether it participates in the canonical-ABI (witcell) response path. This
// is the ONE gate that distinguishes the two paths: callers route a cell to
// CallTyped when this is true and to Call when it is false. Every legacy
// msgpack cell returns false here, so it is impossible for one to be pulled
// onto the new path — its opaque []byte contract is preserved exactly.
func (p *Cell) ExportsPostReturn() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.postReturnFn != nil
}

// CallTyped is the canonical-ABI (witcell) sibling-call path — ADDITIVE to,
// and independent of, Call. Where Call copies the response out as an opaque
// []byte and leaves the cell to clean up (which, for a pointer-tree response,
// would leak every string/list sub-buffer hung off the top record), CallTyped
// is for cells that export pulp_post_return:
//
//  1. it invokes pulp_on_call exactly like Call;
//  2. WHILE the response pointer tree is still PINNED in the cell's alloc
//     table, it hands (memory, respPtr, respLen) to the caller's lift
//     callback, which reads the typed value via its witcell-generated
//     static-layout reader;
//  3. only after lift returns does it call pulp_post_return(respPtr, respLen)
//     to tree-free the WHOLE response (top record + every sub-buffer),
//     leaving zero leaked pins.
//
// The request is written from args exactly as Call writes it (the caller
// pre-lowers the flat request record). Returns ErrNoPostReturn if the cell
// does not export pulp_post_return, ErrReentrantCall on a loopback, or any
// trap / nonzero on-call code. Re-entrancy, timeouts, and locking match Call.
func (p *Cell) CallTyped(ctx context.Context, funcName string, args []byte,
	lift func(mem api.Memory, respPtr, respLen uint32) error) error {

	if !p.lockForCall(ctx) {
		return ErrReentrantCall
	}
	defer p.mu.Unlock()

	if p.onCallFn == nil {
		return fmt.Errorf("cell %q does not export pulp_on_call (or is closed)", p.name)
	}
	if p.postReturnFn == nil {
		return ErrNoPostReturn
	}
	if len(funcName) > DefaultMaxMessageBytes || len(args) > DefaultMaxMessageBytes {
		return ErrMessageTooLarge
	}

	callCtx, cancel := p.callContext(ctx)
	defer cancel()

	nameBytes := []byte(funcName)
	namePtr, err := p.writeBytes(callCtx, nameBytes)
	if err != nil {
		return fmt.Errorf("write name: %w", err)
	}
	defer p.free(callCtx, namePtr, uint32(len(nameBytes)))

	var argsPtr uint32
	if len(args) > 0 {
		argsPtr, err = p.writeBytes(callCtx, args)
		if err != nil {
			return fmt.Errorf("write args: %w", err)
		}
		defer p.free(callCtx, argsPtr, uint32(len(args)))
	}

	// Allocate 8 bytes for (respPtr, respLen) out-params.
	outPtr, err := p.alloc(callCtx, 8)
	if err != nil {
		return fmt.Errorf("alloc out-params: %w", err)
	}
	defer p.free(callCtx, outPtr, 8)

	results, err := p.callGuest(callCtx, p.onCallFn,
		uint64(namePtr), uint64(len(nameBytes)),
		uint64(argsPtr), uint64(len(args)),
		uint64(outPtr), uint64(outPtr+4),
	)
	if err != nil {
		return fmt.Errorf("pulp_on_call trap: %w", err)
	}
	if code := uint32(results[0]); code != 0 {
		return fmt.Errorf("pulp_on_call returned %d", code)
	}

	respPtr, ok := p.module.Memory().ReadUint32Le(outPtr)
	if !ok {
		return errors.New("read respPtr failed")
	}
	respLen, ok := p.module.Memory().ReadUint32Le(outPtr + 4)
	if !ok {
		return errors.New("read respLen failed")
	}
	if respLen > DefaultMaxMessageBytes {
		return ErrMessageTooLarge
	}

	// Lift the typed value while the tree is still pinned (pulp_post_return has
	// NOT run yet), then tree-free. Even if lift fails we still post_return so
	// the cell never leaks the response tree.
	var liftErr error
	if lift != nil {
		liftErr = lift(p.module.Memory(), respPtr, respLen)
	}
	if respPtr != 0 {
		if _, perr := p.callGuest(callCtx, p.postReturnFn, uint64(respPtr), uint64(respLen)); perr != nil {
			liftErr = errors.Join(liftErr, fmt.Errorf("pulp_post_return trap: %w", perr))
		}
	}
	return liftErr
}

// Shutdown calls pulp_shutdown. Error if the cell returns nonzero or traps.
// Serialized against Init, Step, and Call via the module mutex so wazero
// never sees concurrent calls into the same module.
func (p *Cell) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.shutdownFn == nil {
		// Close already tore the module down; nothing left to shut down.
		return nil
	}

	callCtx, cancel := p.callContext(ctx)
	defer cancel()

	results, err := p.callGuest(callCtx, p.shutdownFn)
	if err != nil {
		return fmt.Errorf("pulp_shutdown trap: %w", err)
	}
	if code := int32(results[0]); code != 0 {
		return fmt.Errorf("pulp_shutdown returned %d", code)
	}
	p.log.Info("shutdown complete")
	return nil
}

// ProbeLastCall reads the cell's probe_last_call export if present.
// Diagnostic only — returns ok=false if the cell does not expose it.
func (p *Cell) ProbeLastCall(ctx context.Context) (uint64, bool) {
	return p.probeUint64(ctx, "probe_last_call")
}

// ProbeConfigMarker reads the cell's probe_config_marker export if present.
// Diagnostic only — used by the integration test to verify the manifest
// [config] table round-tripped through MessagePack into the cell.
func (p *Cell) ProbeConfigMarker(ctx context.Context) (int64, bool) {
	v, ok := p.probeUint64(ctx, "probe_config_marker")
	return int64(v), ok
}

func (p *Cell) probeUint64(ctx context.Context, name string) (uint64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.module == nil {
		return 0, false
	}
	fn := p.module.ExportedFunction(name)
	if fn == nil {
		return 0, false
	}
	results, err := p.callGuest(ctx, fn)
	if err != nil || len(results) == 0 {
		return 0, false
	}
	return results[0], true
}

// Close tears down the wazero runtime and releases all cell resources.
// Serialized against every other entry point via the module mutex so a
// concurrent Step / Call / Shutdown never races with runtime teardown.
// Safe to call more than once; later calls return nil.
func (p *Cell) Close(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.runtime != nil {
		closer := p.closeModule
		if closer == nil {
			closer = p.runtime.Close
		}
		// Never retire native imports while their guest module remains live.
		if err := closer(ctx); err != nil {
			return err
		}
		p.runtime = nil
		p.module = nil
		p.closeModule = nil
		p.initFn = nil
		p.stepFn = nil
		p.shutdownFn = nil
		p.allocFn = nil
		p.freeFn = nil
		p.initErrorPtrFn = nil
		p.initErrorLenFn = nil
		p.callErrorPtrFn = nil
		p.callErrorLenFn = nil
		p.snapshotFn = nil
		p.restoreFn = nil
		p.snapshotErrorPtrFn = nil
		p.snapshotErrorLenFn = nil
		p.restoreErrorPtrFn = nil
		p.restoreErrorLenFn = nil
		p.onCallFn = nil
		p.postReturnFn = nil
	}
	var failures []error
	for i := len(p.capabilityBindings) - 1; i >= 0; i-- {
		binding := &p.capabilityBindings[i]
		if binding.retired {
			continue
		}
		c := binding.capability
		// TeardownScope may own an ENTIRE application (HTTP/SQLite); it is not
		// a cell cleanup fallback. Only this exact routing-ID hook is admissible.
		if c.TeardownCell != nil {
			if err := c.TeardownCell(ctx, ext.CellIDOf(p)); err != nil {
				failures = append(failures, fmt.Errorf("teardown bound capability %s: %w", c.Name, err))
				continue
			}
		}
		binding.retired = true
	}
	return errors.Join(failures...)
}

// initDiagnostic reads Fiber's optional, bounded failure-only init message.
// It is called only after a non-zero pulp_init result, never captures guest
// streams, and tolerates absent or malformed exports from older/foreign cells.
func (p *Cell) initDiagnostic(ctx context.Context) string {
	return p.diagnostic(ctx, p.initErrorPtrFn, p.initErrorLenFn)
}

func (p *Cell) callDiagnostic(ctx context.Context) string {
	return p.diagnostic(ctx, p.callErrorPtrFn, p.callErrorLenFn)
}

func (p *Cell) diagnostic(ctx context.Context, ptrFn, lenFn api.Function) string {
	if ptrFn == nil || lenFn == nil || p.module == nil {
		return ""
	}
	ptrResult, err := p.callGuest(ctx, ptrFn)
	if err != nil || len(ptrResult) == 0 {
		return ""
	}
	lenResult, err := p.callGuest(ctx, lenFn)
	if err != nil || len(lenResult) == 0 {
		return ""
	}
	ptr, length := uint32(ptrResult[0]), uint32(lenResult[0])
	if ptr == 0 || length == 0 || length > 4096 {
		return ""
	}
	b, ok := p.module.Memory().Read(ptr, length)
	if !ok {
		return ""
	}
	return string(b)
}

// writeBytes allocates space in the cell's linear memory via its exported
// malloc (if present) or a fallback scratch region, and writes the bytes.
// For v0.1 we use the cell's exported malloc to keep memory layout honest.
func (p *Cell) writeBytes(ctx context.Context, data []byte) (uint32, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if p.allocFn == nil && p.module != nil {
		p.allocFn = p.module.ExportedFunction("pulp_alloc")
	}
	malloc := p.allocFn
	if malloc == nil {
		return 0, errors.New("cell does not export pulp_alloc")
	}
	results, err := p.callGuest(ctx, malloc, uint64(len(data)))
	if err != nil {
		return 0, fmt.Errorf("pulp_alloc trap: %w", err)
	}
	ptr := uint32(results[0])
	if ptr == 0 {
		return 0, errors.New("pulp_alloc returned null")
	}
	if !p.module.Memory().Write(ptr, data) {
		return 0, fmt.Errorf("memory write out of range at %d", ptr)
	}
	return ptr, nil
}

// alloc calls the cell's pulp_alloc to reserve size bytes in WASM
// linear memory. Returns the allocated pointer.
func (p *Cell) alloc(ctx context.Context, size uint32) (uint32, error) {
	if size == 0 {
		return 0, nil
	}
	if p.allocFn == nil && p.module != nil {
		p.allocFn = p.module.ExportedFunction("pulp_alloc")
	}
	malloc := p.allocFn
	if malloc == nil {
		return 0, errors.New("cell does not export pulp_alloc")
	}
	results, err := p.callGuest(ctx, malloc, uint64(size))
	if err != nil {
		return 0, fmt.Errorf("pulp_alloc trap: %w", err)
	}
	ptr := uint32(results[0])
	if ptr == 0 {
		return 0, errors.New("pulp_alloc returned null")
	}
	return ptr, nil
}

// free calls the cell's pulp_free if exported. Silently skips if absent.
func (p *Cell) free(ctx context.Context, ptr, size uint32) {
	if ptr == 0 {
		return
	}
	if p.freeFn == nil && p.module != nil {
		p.freeFn = p.module.ExportedFunction("pulp_free")
	}
	free := p.freeFn
	if free == nil {
		return
	}
	_, _ = p.callGuest(ctx, free, uint64(ptr), uint64(size))
}

// callGuest is called under the cell mutex. Cancellation and guest exits may
// close wazero's module without clearing Cell's cached function handles. Never
// re-enter those handles: a closed module's mapped memory is already released.
func (p *Cell) callGuest(ctx context.Context, fn api.Function, args ...uint64) ([]uint64, error) {
	if p.module == nil || p.module.IsClosed() {
		return nil, errors.New("cell module is closed")
	}
	return fn.Call(ctx, args...)
}

func guestGoGCForLimits(cfg wazero.ModuleConfig, limits *Limits) wazero.ModuleConfig {
	if limits != nil && limits.DisableHostEnvironment {
		return cfg
	}
	return withGuestGoGC(cfg)
}

// Failed loaders normally return nil; an unresolved cleanup returns the exact
// partial Cell alongside its error so the owning host can retry Close.
func failedCellLoad(p *Cell, cause error) (*Cell, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Close(ctx); err != nil {
		return p, errors.Join(cause, err)
	}
	return nil, cause
}
