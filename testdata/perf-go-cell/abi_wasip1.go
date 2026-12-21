//go:build wasip1 && wasm

package main

import (
	"sync"
	"unsafe"
)

// Keeping every buffer in this map keeps its heap backing array alive until
// the host has copied it and calls pulp_free. Go's current WASM heap is
// non-moving; no address of a stack-local response escapes to the host.
var buffersMu sync.Mutex
var buffers = map[uint32][]byte{}

func retain(buffer []byte) uint32 {
	if len(buffer) == 0 {
		return 0
	}
	ptr := uint32(uintptr(unsafe.Pointer(&buffer[0])))
	buffersMu.Lock()
	buffers[ptr] = buffer
	buffersMu.Unlock()
	return ptr
}
func guestBytes(ptr, size uint32) []byte {
	if size == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), size)
}

//go:wasmexport pulp_alloc
func pulpAlloc(size uint32) uint32 {
	if size == 0 || size > maxAllocationBytes {
		return 0
	}
	return retain(make([]byte, size))
}

//go:wasmexport pulp_free
func pulpFree(ptr, size uint32) {
	_ = size
	buffersMu.Lock()
	delete(buffers, ptr)
	buffersMu.Unlock()
}

//go:wasmexport pulp_init
func pulpInit(ptr, size uint32) uint32 {
	if size > maxConfigBytes {
		return 1
	}
	if err := initialize(guestBytes(ptr, size)); err != nil {
		return 1
	}
	return 0
}

//go:wasmexport pulp_step
func pulpStep(ptr, size uint32) uint32 { _, _ = ptr, size; return 0 }

//go:wasmexport pulp_shutdown
func pulpShutdown() uint32 {
	state = nil
	initialized = false
	counter = 0
	buffersMu.Lock()
	clear(buffers)
	buffersMu.Unlock()
	return 0
}

//go:wasmexport pulp_on_call
func pulpOnCall(namePtr, nameLen, argsPtr, argsLen, respPtrOut, respLenOut uint32) uint32 {
	// Zero out-parameters before any failure, while retaining inputs until return.
	*(*uint32)(unsafe.Pointer(uintptr(respPtrOut))) = 0
	*(*uint32)(unsafe.Pointer(uintptr(respLenOut))) = 0
	if nameLen > 64 || argsLen > maxPayloadBytes || argsLen > payloadLimit {
		return 1
	}
	name := string(guestBytes(namePtr, nameLen))
	buffersMu.Lock()
	live := uint32(len(buffers))
	buffersMu.Unlock()
	response, err := respond(name, guestBytes(argsPtr, argsLen), live)
	if err != nil {
		return 1
	}
	// respond returns a new heap-owned copy. retain publishes that exact array,
	// whose lifetime is independent of the incoming host-owned args allocation.
	pointer := retain(response)
	*(*uint32)(unsafe.Pointer(uintptr(respPtrOut))) = pointer
	*(*uint32)(unsafe.Pointer(uintptr(respLenOut))) = uint32(len(response))
	return 0
}
