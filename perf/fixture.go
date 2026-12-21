package perf

import (
	"encoding/binary"
	"fmt"
)

// SyntheticModule returns a deterministic, import-free Pulp lifecycle WASM
// fixture. It measures runtime/placement overhead, not a Go compiler baseline.
// Init touches stateBytes at offset4096; calls echo bounded payloads or return
// a private little-endian uint32 counter. Memory never grows. The allocator is
// an ephemeral call arena, reset after init/step/on_call; free is a no-op.
// Keep calls serialized, as Pulp's loader does. No capabilities are requested.
func SyntheticModule(stateBytes, payloadBytes uint32) ([]byte, error) {
	if stateBytes > 32<<20 || payloadBytes > 1<<20 {
		return nil, fmt.Errorf("synthetic fixture exceeds32MiB state or1MiB payload bound")
	}
	arena := uint32(4096) + stateBytes
	pages := (stateBytes + 2*payloadBytes + 65536 + 65535) / 65536
	capacity := pages * 65536
	b := []byte{0, 97, 115, 109, 1, 0, 0, 0}
	// Types: ()->(), (i32,i32)->i32, ()->i32, (i32)->i32,
	// (i32,i32)->(), (i32 x6)->i32.
	types := []byte{6, 0x60, 0, 0, 0x60, 2, 0x7f, 0x7f, 1, 0x7f, 0x60, 0, 1, 0x7f, 0x60, 1, 0x7f, 1, 0x7f, 0x60, 2, 0x7f, 0x7f, 0, 0x60, 6, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 0x7f, 1, 0x7f}
	b = fixtureSection(b, 1, types)
	b = fixtureSection(b, 3, []byte{7, 0, 1, 1, 2, 3, 4, 5})
	memory := []byte{1, 1}
	memory = fixtureU32(memory, pages)
	memory = fixtureU32(memory, pages)
	b = fixtureSection(b, 5, memory)
	globals := []byte{2, 0x7f, 1}
	globals = fixtureConst(globals, arena)
	globals = append(globals, 0x0b, 0x7f, 1, 0x41, 0, 0x0b)
	b = fixtureSection(b, 6, globals)
	exports := []byte{8}
	for i, name := range []string{"_initialize", "pulp_init", "pulp_step", "pulp_shutdown", "pulp_alloc", "pulp_free", "pulp_on_call"} {
		exports = fixtureName(exports, name)
		exports = append(exports, 0)
		exports = fixtureU32(exports, uint32(i))
	}
	exports = fixtureName(exports, "memory")
	exports = append(exports, 2, 0)
	b = fixtureSection(b, 7, exports)
	reset := func(code []byte) []byte { code = fixtureConst(code, arena); return append(code, 0x24, 0) }
	functions := [][]byte{{0, 0x0b}}
	init := []byte{0, 0x41, 0, 0x24, 1}
	init = fixtureConst(init, 4096)
	init = fixtureConst(init, 0x5a)
	init = fixtureConst(init, stateBytes)
	init = append(init, 0xfc, 0x0b, 0)
	init = reset(init)
	init = append(init, 0x41, 0, 0x0b)
	functions = append(functions, init)
	step := reset([]byte{0})
	step = append(step, 0x41, 0, 0x0b)
	functions = append(functions, step, []byte{0, 0x41, 0, 0x0b})
	// alloc rejects an allocation exceeding remaining capacity before addition.
	alloc := []byte{1, 1, 0x7f, 0x20, 0}
	alloc = fixtureConst(alloc, capacity)
	alloc = append(alloc, 0x23, 0, 0x6b, 0x4b, 0x04, 0x40, 0x41, 0, 0x0f, 0x0b, 0x23, 0, 0x22, 1, 0x20, 0, 0x6a, 0x24, 0, 0x20, 1, 0x0b)
	functions = append(functions, alloc, []byte{0, 0x0b})
	call := []byte{0}
	// Counter branch uses short-circuited length checking before reading names.
	call = append(call, 0x20, 1, 0x41, 12, 0x46, 0x04, 0x40)
	call = fixtureCompareName(call, "perf.counter")
	call = append(call, 0x04, 0x40, 0x23, 1, 0x41, 1, 0x6a, 0x24, 1, 0x41, 0, 0x23, 1, 0x36, 2, 0, 0x20, 4, 0x41, 0, 0x36, 2, 0, 0x20, 5, 0x41, 4, 0x36, 2, 0)
	call = reset(call)
	call = append(call, 0x41, 0, 0x0f, 0x0b, 0x0b)
	call = append(call, 0x20, 1, 0x41, 9, 0x46, 0x04, 0x40)
	call = fixtureCompareName(call, "perf.echo")
	call = append(call, 0x20, 3)
	call = fixtureConst(call, payloadBytes)
	call = append(call, 0x4d, 0x71, 0x04, 0x40, 0x20, 4, 0x20, 2, 0x36, 2, 0, 0x20, 5, 0x20, 3, 0x36, 2, 0)
	call = reset(call)
	call = append(call, 0x41, 0, 0x0f, 0x0b, 0x0b)
	call = reset(call)
	call = append(call, 0x41, 1, 0x0b)
	functions = append(functions, call)
	code := fixtureU32(nil, uint32(len(functions)))
	for _, fn := range functions {
		code = fixtureU32(code, uint32(len(fn)))
		code = append(code, fn...)
	}
	return fixtureSection(b, 10, code), nil
}
func fixtureCompareName(code []byte, name string) []byte {
	// i32.load8_u equality comparisons avoid unaligned multi-byte assumptions.
	for i, c := range []byte(name) {
		code = append(code, 0x20, 0, 0x2d, 0)
		code = fixtureU32(code, uint32(i))
		code = fixtureConst(code, uint32(c))
		code = append(code, 0x46)
		if i > 0 {
			code = append(code, 0x71)
		}
	}
	return code
}
func fixtureConst(b []byte, v uint32) []byte {
	b = append(b, 0x41)
	n := int32(v)
	for {
		c := byte(n & 127)
		n >>= 7
		done := (n == 0 && c&64 == 0) || (n == -1 && c&64 != 0)
		if !done {
			c |= 128
		}
		b = append(b, c)
		if done {
			return b
		}
	}
}
func fixtureU32(b []byte, v uint32) []byte {
	var scratch [5]byte
	n := binary.PutUvarint(scratch[:], uint64(v))
	return append(b, scratch[:n]...)
}
func fixtureName(b []byte, s string) []byte {
	b = fixtureU32(b, uint32(len(s)))
	return append(b, s...)
}
func fixtureSection(b []byte, id byte, payload []byte) []byte {
	b = append(b, id)
	b = fixtureU32(b, uint32(len(payload)))
	return append(b, payload...)
}
