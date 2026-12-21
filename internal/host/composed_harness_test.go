package host

import (
	"context"
	"log/slog"
	"runtime/debug"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// composedHarnessRuntime is one loaded cell in a composed test harness.
type composedHarnessRuntime struct {
	spec *manifest.CellSpec
	cell *Cell
}

// composedHarnessSiblingCapability routes pulp_call between loaded harness
// cells, allowing only calls the caller consumes and the target provides.
func composedHarnessSiblingCapability(runtimes map[string]*composedHarnessRuntime) ext.Capability {
	bind := func(builder wazero.HostModuleBuilder, callerCell ext.Cell) error {
		caller := callerCell.Name()
		builder.NewFunctionBuilder().
			WithFunc(func(ctx context.Context, module api.Module,
				targetPtr, targetLen,
				functionPtr, functionLen,
				argsPtr, argsLen,
				responsePtrOut, responseLenOut uint32,
			) (result uint32) {
				defer func() {
					if recovered := recover(); recovered != nil {
						slog.Default().Error(
							"composed harness sibling call panic",
							"caller", caller,
							"panic", recovered,
							"stack", string(debug.Stack()),
						)
						result = 99
					}
				}()
				targetBytes, ok := module.Memory().Read(targetPtr, targetLen)
				if !ok {
					return 2
				}
				functionBytes, ok := module.Memory().Read(functionPtr, functionLen)
				if !ok {
					return 2
				}
				target := string(targetBytes)
				function := string(functionBytes)
				if !composedHarnessCallAllowed(runtimes, caller, target, function) {
					return 11
				}
				var args []byte
				if argsLen != 0 {
					value, ok := module.Memory().Read(argsPtr, argsLen)
					if !ok {
						return 2
					}
					args = append([]byte(nil), value...)
				}
				targetRuntime := runtimes[target]
				if targetRuntime == nil || targetRuntime.cell == nil {
					return 4
				}
				response, err := targetRuntime.cell.Call(ctx, function, args)
				if err != nil {
					slog.Default().Error("local fixture provider failed", "caller", caller, "target", target, "provider", function, "error", err)
					return 4
				}
				return writeComposedHarnessSiblingResponse(ctx, module, response, responsePtrOut, responseLenOut)
			}).
			Export("pulp_call")
		return nil
	}
	return ext.Capability{Name: "pulp.sibling", Register: bind, Stub: bind}
}

func composedHarnessCallAllowed(runtimes map[string]*composedHarnessRuntime, caller, target, function string) bool {
	callerRuntime := runtimes[caller]
	targetRuntime := runtimes[target]
	if callerRuntime == nil || targetRuntime == nil {
		return false
	}
	return composedHarnessContains(callerRuntime.spec.Consumes, function) &&
		composedHarnessContains(targetRuntime.spec.Provides, function)
}

func composedHarnessContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func writeComposedHarnessSiblingResponse(
	ctx context.Context,
	module api.Module,
	response []byte,
	responsePtrOut, responseLenOut uint32,
) uint32 {
	var pointer uint32
	if len(response) != 0 {
		allocate := module.ExportedFunction("pulp_alloc")
		if allocate == nil {
			return 7
		}
		results, err := allocate.Call(ctx, uint64(len(response)))
		if err != nil || len(results) == 0 {
			return 7
		}
		pointer = uint32(results[0])
		if pointer == 0 || !module.Memory().Write(pointer, response) {
			return 8
		}
	}
	if !module.Memory().WriteUint32Le(responsePtrOut, pointer) ||
		!module.Memory().WriteUint32Le(responseLenOut, uint32(len(response))) {
		return 8
	}
	return 0
}
