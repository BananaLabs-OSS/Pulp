// Sibling-call capability — enables in-process, direct cell-to-cell
// calls without going over HTTP. Cell B declares `consumes = ["foo"]`,
// cell A declares `provides = ["foo"]` and exports `pulp_on_call`.
// The host routes `pulp_call("A", "foo", args)` from B straight into
// A's pulp_on_call, serialized against A's own step loop via a module
// mutex so wazero never sees concurrent calls into the same module.
//
// The capability is always bound (no manifest declaration required) —
// every cell can call sibling providers only when its manifest declares the
// exact provider/function in `consumes`. `depends_on` is lifecycle ordering
// only; it is never call authority. Enforcement is manifest-level, not
// runtime-gated, so the call is as cheap as a Go function call plus two
// msgpack hops.

package run

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// siblingRegistry is the narrow view of the runtime the sibling-call
// handler needs: lookup a cell by name and verify the caller is allowed to
// invoke an exact manifest-declared provider/function.
type siblingRegistry struct {
	logger         *slog.Logger
	runtimes       map[string]*cellRuntime
	logicalSpecs   map[string]*manifest.CellSpec
	physicalTarget map[string]string
}

func newSiblingRegistry(runtimes map[string]*cellRuntime) *siblingRegistry {
	return &siblingRegistry{runtimes: runtimes}
}

// newPlacedSiblingRegistry keeps public sibling addresses logical while the
// deployment plan may route them to a smaller set of physical runtimes.
func newPlacedSiblingRegistry(runtimes map[string]*cellRuntime, logicalSpecs map[string]*manifest.CellSpec, physicalTarget map[string]string, loggers ...*slog.Logger) *siblingRegistry {
	var logger *slog.Logger
	if len(loggers) > 0 {
		logger = loggers[0]
	}
	return &siblingRegistry{runtimes: runtimes, logicalSpecs: logicalSpecs, physicalTarget: physicalTarget, logger: logger}
}

func (r *siblingRegistry) resolveTarget(target string) string {
	if r != nil && r.physicalTarget != nil {
		if physical := r.physicalTarget[target]; physical != "" {
			return physical
		}
	}
	return target
}

// siblingCapability returns a Capability that binds the pulp_call host
// import. The registry is captured at binding time so every cell
// sees the same view of the cell set.
//
// The host-function body is wrapped in panic recovery so a misbehaving
// target cell can't take down the caller's step goroutine via a trap
// propagated through wazero. A recovered panic surfaces to the caller
// as error code 99 ("host panic") so cell authors can distinguish it
// from a normal error return.
func siblingCapability(reg *siblingRegistry) ext.Capability {
	return siblingCapabilityWithCrossApplication(reg, nil, HostedApplication{})
}

// siblingCapabilityWithCrossApplication binds the normal same-application
// sibling wire and exactly one cross-application implementation into the one
// `pulp` host module. A host module cannot export the same symbol twice, so
// single-app mode gets the fail-closed compatibility stub here while `-host`
// supplies the scoped implementation.
func siblingCapabilityWithCrossApplication(reg *siblingRegistry, crossApplications *crossApplicationRegistry, application HostedApplication) ext.Capability {
	return ext.Capability{
		Name: "pulp.sibling", // always-bound; declaring in manifest is optional
		Register: func(b wazero.HostModuleBuilder, cell ext.Cell) error {
			caller := siblingCallerAddress(reg, cell)
			crossCaller := crossApplicationCaller{application: application, cellAddress: caller}
			if runtime := reg.runtimes[caller]; runtime != nil && runtime.spec != nil {
				crossCaller.hostConsumes = append([]string(nil), runtime.spec.HostConsumes...)
			}
			b.NewFunctionBuilder().
				WithFunc(func(ctx context.Context, m api.Module,
					targetPtr, targetLen,
					namePtr, nameLen,
					argsPtr, argsLen,
					respPtrOut, respLenOut uint32,
				) (rc uint32) {
					defer func() {
						if r := recover(); r != nil {
							reg.effectiveLogger().Error("pulp_call host panic",
								"caller", caller,
								"panic", r,
								"stack", string(debug.Stack()),
							)
							rc = 99
						}
					}()
					if targetLen == 0 || nameLen == 0 {
						return 1
					}
					targetBytes, ok := m.Memory().Read(targetPtr, targetLen)
					if !ok {
						return 2
					}
					nameBytes, ok := m.Memory().Read(namePtr, nameLen)
					if !ok {
						return 2
					}
					var args []byte
					if argsLen > 0 {
						args, ok = m.Memory().Read(argsPtr, argsLen)
						if !ok {
							return 2
						}
						// Copy — we drop the lock on caller's memory before
						// the target is invoked.
						buf := make([]byte, len(args))
						copy(buf, args)
						args = buf
					}
					target := string(targetBytes)
					funcName := string(nameBytes)

					// Permission check against the caller's manifest.
					if !allowedToCall(reg, caller, target, funcName) {
						reg.effectiveLogger().Warn("pulp_call denied by manifest",
							"caller", caller,
							"target", target,
							"provider", funcName,
						)
						return 11 // "not allowed"
					}

					started := time.Now()
					resp, err := reg.callDirect(ctx, caller, target, funcName, args)
					if elapsed := time.Since(started); elapsed >= time.Second {
						// Manifest names and elapsed time only: never log arguments,
						// results, credentials, or application record identifiers.
						reg.effectiveLogger().Info("pulp_call slow provider", "caller", caller,
							"target", target, "provider", funcName, "elapsed_ms", elapsed.Milliseconds())
					}
					if err != nil {
						reg.effectiveLogger().Warn("pulp_call target failed",
							"caller", caller,
							"target", target,
							"provider", funcName,
							"error", err,
						)
						return 4
					}
					return writeSiblingResponse(ctx, m, resp, respPtrOut, respLenOut)
				}).
				Export("pulp_call")
			if crossApplications == nil {
				return registerCrossApplicationUnavailableImport(b)
			}
			return registerCrossApplicationImport(b, crossApplications, crossCaller)
		},
		Stub: func(b wazero.HostModuleBuilder, _ ext.Cell) error {
			b.NewFunctionBuilder().
				WithFunc(func(_ context.Context, _ api.Module, _, _, _, _, _, _, _, _ uint32) uint32 {
					return 99
				}).
				Export("pulp_call")
			return registerCrossApplicationUnavailableImport(b)
		},
	}
}

func siblingCallerAddress(reg *siblingRegistry, cell ext.Cell) string {
	if reg == nil || cell == nil {
		return ""
	}
	scope := ext.ScopeOf(cell)
	if !scope.IsLegacy() {
		for address, runtime := range reg.runtimes {
			if runtime.effectiveScope().RoutingID() == scope.RoutingID() {
				return address
			}
		}
	}
	return cell.Name()
}

// allowedToCall accepts only an exact function/provider declared by both the
// caller and target. A host_consumes import remains valid when deployment
// co-locates that exact provider (monolith or fusion); this preserves one
// module contract across physical topologies without granting any unnamed
// local API. A depends_on edge remains lifecycle-only authority.
func allowedToCall(reg *siblingRegistry, caller, target, funcName string) bool {
	callerRT, ok := reg.runtimes[caller]
	if !ok {
		return false
	}
	targetRT, ok := reg.runtimes[reg.resolveTarget(target)]
	if !ok {
		return false
	}
	targetSpec := targetRT.spec
	if logical := reg.logicalSpecs[target]; logical != nil {
		targetSpec = logical
	}
	declared := containsExact(callerRT.spec.Consumes, funcName) || containsExact(callerRT.spec.HostConsumes, funcName)
	return declared && containsExact(targetSpec.Provides, funcName)
}

func containsExact(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// callDirect bypasses the interface-based siblingRegistry.call path
// and invokes the target cell's Call method directly. Used from the
// pulp_call host-function closure.
func (r *siblingRegistry) callDirect(ctx context.Context, caller, target, funcName string, args []byte) ([]byte, error) {
	physicalTarget := r.resolveTarget(target)
	targetRT, ok := r.runtimes[physicalTarget]
	if !ok {
		return nil, fmt.Errorf("unknown target cell %q", target)
	}
	if targetRT.failed.Load() || targetRT.cell == nil {
		return nil, fmt.Errorf("target cell %q is not running", target)
	}
	_ = caller
	return callRuntimeProvider(ctx, targetRT, funcName, args, r.effectiveLogger())
}

// callRuntimeProvider contains synchronous-call crash recovery. Interruptible
// WASM must be closed to unwind a deadline, but that must not poison every
// later request. An allocator bounds trap also leaves the guest unusable even
// when wazero has not closed its module. Reinstantiate after either failure and
// return the original error without replaying the call: callers may retry a
// read, while mutations retain their own explicit idempotency contract.
func callRuntimeProvider(ctx context.Context, rt *cellRuntime, provider string, args []byte, logger *slog.Logger) ([]byte, error) {
	rt.execution.RLock()
	cell := rt.cell
	if cell == nil {
		rt.execution.RUnlock()
		return nil, fmt.Errorf("target cell %q is not running", rt.spec.Name)
	}
	response, err := cell.Call(ctx, provider, args)
	rt.execution.RUnlock()
	if err == nil || !unusableModuleCallError(err) || rt.ctx.Err() != nil {
		return response, err
	}

	rt.execution.Lock()
	defer rt.execution.Unlock()
	// Another failed caller may already have replaced this exact instance.
	if rt.cell == cell {
		// Initialization can itself fail or exhaust the process budget. Preserve
		// the triggering provider before attempting recovery, without logging
		// request arguments or potentially sensitive guest error text.
		logger.Warn("cell synchronous call trap; re-instantiating", "cell", rt.spec.Name, "provider", provider)
		if reinstantiateCell(rt, logger) {
			logger.Warn("cell RE-INSTANTIATED after synchronous call trap", "cell", rt.spec.Name, "provider", provider)
		} else {
			rt.failed.Store(true)
		}
	}
	return nil, err
}

func unusableModuleCallError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, stage := range []string{"write name: ", "write args: ", "alloc out-params: "} {
		if strings.HasPrefix(text, stage+"pulp_alloc trap: wasm error: out of bounds memory access") {
			return true
		}
	}
	return strings.Contains(text, "module closed") ||
		strings.Contains(text, "module has already been closed")
}

// writeSiblingResponse allocates a buffer in caller-module memory via
// the caller's pulp_alloc, writes resp, and stores (ptr, len) into the
// caller-supplied out-params.
func writeSiblingResponse(ctx context.Context, m api.Module, resp []byte, respPtrOut, respLenOut uint32) uint32 {
	var ptr uint32
	if len(resp) > 0 {
		allocFn := m.ExportedFunction("pulp_alloc")
		if allocFn == nil {
			return 7
		}
		res, err := allocFn.Call(ctx, uint64(len(resp)))
		if err != nil || len(res) == 0 {
			return 7
		}
		ptr = uint32(res[0])
		if ptr == 0 {
			return 7
		}
		if !m.Memory().Write(ptr, resp) {
			return 8
		}
	}
	if !m.Memory().WriteUint32Le(respPtrOut, ptr) {
		return 8
	}
	if !m.Memory().WriteUint32Le(respLenOut, uint32(len(resp))) {
		return 8
	}
	return 0
}

// validateSiblingLinks walks every cell's consumes + depends_on and
// confirms at least one cell in the set provides it (or is named that,
// for depends_on). Returns the list of unsatisfied references — empty
// slice means everything is wired up.
func validateSiblingLinks(runtimes map[string]*cellRuntime) []string {
	// Collect all provides by name → slice of provider cell names.
	provided := map[string]map[string]struct{}{} // provider -> template cell names
	names := map[string]bool{}
	for _, rt := range runtimes {
		names[rt.spec.Name] = true
		for _, p := range rt.spec.Provides {
			if provided[p] == nil {
				provided[p] = map[string]struct{}{}
			}
			provided[p][rt.spec.Name] = struct{}{}
		}
	}
	var missing []string
	for _, rt := range runtimes {
		for _, dep := range rt.spec.DependsOn {
			if !names[dep] {
				missing = append(missing, fmt.Sprintf("%s depends_on %s (no such cell)", rt.spec.Name, dep))
			}
		}
		for _, c := range rt.spec.Consumes {
			providers := provided[c]
			switch len(providers) {
			case 0:
				missing = append(missing, fmt.Sprintf("%s consumes %s (no provider)", rt.spec.Name, c))
			case 1:
				// Runtime also checks the explicitly named target cell against this
				// exact provider, so no implicit provider selection occurs.
			default:
				missing = append(missing, fmt.Sprintf("%s consumes %s (ambiguous provider templates: %v)", rt.spec.Name, c, providers))
			}
		}
	}
	return missing
}

// validatePlacedSiblingLinks validates the author-facing graph rather than the
// reduced execution graph. A fused artifact may serve several logical cells,
// but dependencies and provider ownership still belong to those logical cells.
func validatePlacedSiblingLinks(logical map[string]*manifest.CellSpec) []string {
	provided := map[string]map[string]struct{}{}
	for name, spec := range logical {
		for _, provider := range spec.Provides {
			if provided[provider] == nil {
				provided[provider] = map[string]struct{}{}
			}
			provided[provider][name] = struct{}{}
		}
	}
	var missing []string
	for name, spec := range logical {
		for _, dependency := range spec.DependsOn {
			if logical[dependency] == nil {
				missing = append(missing, fmt.Sprintf("%s depends_on %s (no such logical cell)", name, dependency))
			}
		}
		for _, consumed := range spec.Consumes {
			owners := provided[consumed]
			if len(owners) == 0 {
				missing = append(missing, fmt.Sprintf("%s consumes %s (no logical provider)", name, consumed))
			} else if len(owners) > 1 {
				missing = append(missing, fmt.Sprintf("%s consumes %s (ambiguous logical providers)", name, consumed))
			}
		}
	}
	return missing
}

func (r *siblingRegistry) effectiveLogger() *slog.Logger {
	if r != nil && r.logger != nil {
		return r.logger
	}
	return slog.Default()
}
