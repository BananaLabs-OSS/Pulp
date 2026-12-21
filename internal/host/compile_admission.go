package host

import (
	"context"
	"crypto/sha256"
	"sync"

	"github.com/tetratelabs/wazero"
)

// compileAdmissionConfig partitions direct-host compilation without sharing
// compiled modules. It contains the actual process-local compilation cache and
// all host-controlled runtime settings. Cache domains here are comparable
// wazero cache pointers or nil. ModuleCache's separately coalesced/retirable
// entries deliberately do not use this gate: explicit Evict must be able to
// replace an old in-flight compile without waiting for its retirement.
type compileAdmissionConfig struct {
	kind          string
	cacheDomain   any
	memoryPages   uint32
	interruptible bool
}
type compileAdmissionKey struct {
	digest [sha256.Size]byte
	config compileAdmissionConfig
}
type compileAdmissionGate struct {
	mutex cellMutex
	refs  uint64 // current compiler plus all queued/acquiring callers
}
type compileAdmissionCoordinator struct {
	mu    sync.Mutex
	gates map[compileAdmissionKey]*compileAdmissionGate
}

var processCompileAdmission compileAdmissionCoordinator

// run admits one compile per content/config/domain at a time. EVERY caller
// still invokes its own runtime's CompileModule: the gate caches neither
// results nor failures and never transfers runtime/CompiledModule ownership.
// CPU savings depend on wazero callers actually sharing a compilation cache;
// without one this only serializes work. Unrelated keys can compile together.
// Entries exist only while callers own references; there is no background work.
func (c *compileAdmissionCoordinator) run(ctx context.Context, key compileAdmissionKey, compile func(context.Context) (wazero.CompiledModule, error)) (wazero.CompiledModule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.gates == nil {
		c.gates = make(map[compileAdmissionKey]*compileAdmissionGate)
	}
	gate := c.gates[key]
	if gate == nil {
		gate = &compileAdmissionGate{}
		c.gates[key] = gate
	}
	gate.refs++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		gate.refs--
		if gate.refs == 0 {
			delete(c.gates, key)
		}
		c.mu.Unlock()
	}()
	if !gate.mutex.LockContext(ctx) {
		return nil, ctx.Err()
	}
	defer gate.mutex.Unlock()
	// The cell lock's compatible fast path can acquire an already-canceled free
	// lock; compile admission explicitly rejects that before doing any compile.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return compile(ctx)
}
func compileWithAdmission(ctx context.Context, runtime wazero.Runtime, wasm []byte, config compileAdmissionConfig) (wazero.CompiledModule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := compileAdmissionKey{digest: sha256.Sum256(wasm), config: config}
	return processCompileAdmission.run(ctx, key, func(ctx context.Context) (wazero.CompiledModule, error) {
		return runtime.CompileModule(ctx, wasm)
	})
}
