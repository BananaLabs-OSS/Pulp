// Command pulp-embed builds a native shared library for trusted applications
// that embed a capability-bounded Pulp composition. The C boundary carries
// opaque MessagePack request and response bytes; game or product policy stays
// in the application's WASM cells and Lua composition.
package main

/*
#include <stdlib.h>
#include "pulp_embed.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

const maxErrorBytes = 4096

func clearBuffer(out *C.PulpEmbedBuffer) {
	if out != nil {
		out.data = nil
		out.len = 0
	}
}

func putBuffer(out *C.PulpEmbedBuffer, value []byte) bool {
	clearBuffer(out)
	if out == nil {
		return false
	}
	if len(value) == 0 {
		return true
	}
	out.data = C.CBytes(value)
	if out.data == nil {
		return false
	}
	out.len = C.size_t(len(value))
	return true
}

func putError(out *C.PulpEmbedBuffer, err error) C.int32_t {
	if err == nil {
		clearBuffer(out)
		return 0
	}
	message := []byte(err.Error())
	if len(message) > maxErrorBytes {
		message = append(message[:maxErrorBytes-3:maxErrorBytes-3], '.', '.', '.')
	}
	if !putBuffer(out, message) {
		return 2
	}
	return 1
}

func copyInput(ptr unsafe.Pointer, size C.size_t, limit int, label string) ([]byte, error) {
	length := uint64(size)
	if length > uint64(limit) {
		return nil, errors.New(label + " exceeds its embedding limit")
	}
	if length == 0 {
		return nil, nil
	}
	if ptr == nil {
		return nil, errors.New(label + " pointer is null")
	}
	return C.GoBytes(ptr, C.int(length)), nil
}

//export PulpEmbedStart
func PulpEmbedStart(appPath unsafe.Pointer, appPathLen C.size_t, storageRoot unsafe.Pointer, storageRootLen C.size_t, instanceID unsafe.Pointer, instanceIDLen C.size_t, timeoutMS C.uint32_t, handleOut *C.uint64_t, errorOut *C.PulpEmbedBuffer) C.int32_t {
	clearBuffer(errorOut)
	if handleOut == nil {
		return putError(errorOut, errors.New("handle output pointer is null"))
	}
	*handleOut = 0
	app, err := copyInput(appPath, appPathLen, maxPathBytes, "application manifest path")
	if err != nil {
		return putError(errorOut, err)
	}
	storage, err := copyInput(storageRoot, storageRootLen, maxPathBytes, "storage root")
	if err != nil {
		return putError(errorOut, err)
	}
	instance, err := copyInput(instanceID, instanceIDLen, maxNameBytes, "instance ID")
	if err != nil {
		return putError(errorOut, err)
	}
	handle, err := embeddedApps.start(string(app), string(storage), string(instance), uint32(timeoutMS))
	if err != nil {
		return putError(errorOut, err)
	}
	*handleOut = C.uint64_t(handle)
	return 0
}

//export PulpEmbedCall
func PulpEmbedCall(handle C.uint64_t, cellName unsafe.Pointer, cellNameLen C.size_t, providerName unsafe.Pointer, providerNameLen C.size_t, request unsafe.Pointer, requestLen C.size_t, timeoutMS C.uint32_t, responseOut *C.PulpEmbedBuffer, errorOut *C.PulpEmbedBuffer) C.int32_t {
	clearBuffer(responseOut)
	clearBuffer(errorOut)
	if responseOut == nil {
		return putError(errorOut, errors.New("response output pointer is null"))
	}
	cell, err := copyInput(cellName, cellNameLen, maxNameBytes, "cell name")
	if err != nil {
		return putError(errorOut, err)
	}
	provider, err := copyInput(providerName, providerNameLen, maxNameBytes, "provider name")
	if err != nil {
		return putError(errorOut, err)
	}
	payload, err := copyInput(request, requestLen, maxRequestBytes, "provider request")
	if err != nil {
		return putError(errorOut, err)
	}
	response, err := embeddedApps.call(uint64(handle), string(cell), string(provider), payload, uint32(timeoutMS))
	if err != nil {
		return putError(errorOut, err)
	}
	if !putBuffer(responseOut, response) {
		return putError(errorOut, errors.New("response allocation failed"))
	}
	return 0
}

//export PulpEmbedShutdown
func PulpEmbedShutdown(handle C.uint64_t, timeoutMS C.uint32_t, errorOut *C.PulpEmbedBuffer) C.int32_t {
	clearBuffer(errorOut)
	return putError(errorOut, embeddedApps.shutdown(uint64(handle), uint32(timeoutMS)))
}

//export PulpEmbedBufferFree
func PulpEmbedBufferFree(buffer *C.PulpEmbedBuffer) {
	if buffer == nil {
		return
	}
	if buffer.data != nil {
		C.free(buffer.data)
	}
	clearBuffer(buffer)
}

func main() {}
