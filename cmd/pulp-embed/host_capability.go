package main

/*
#include "pulp_embed.h"

static int32_t pulp_embed_host_dispatch(PulpEmbedHostDispatch dispatch,
	void *context, const void *service, size_t service_len,
	const void *request, size_t request_len,
	PulpEmbedBuffer *response, PulpEmbedBuffer *error) {
	return dispatch(context, service, service_len, request, request_len, response, error);
}

static void pulp_embed_host_release(PulpEmbedHostRelease release,
	void *context, PulpEmbedBuffer *buffer) {
	release(context, buffer);
}

static int32_t pulp_embed_host_dispatch_v2(PulpEmbedHostDispatchV2 dispatch,
	void *context, uint64_t principal_id,
	const void *application_id, size_t application_id_len,
	const void *service, size_t service_len,
	const void *request, size_t request_len,
	PulpEmbedBuffer *response, PulpEmbedBuffer *error) {
	return dispatch(context, principal_id, application_id, application_id_len,
		service, service_len, request, request_len, response, error);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/BananaLabs-OSS/Pulp/ext"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	engineHostCapability = "engine.host.v1"
	engineHostProvider   = "github.com/BananaLabs-OSS/Pulp/cmd/pulp-embed"
	engineHostImport     = "engine_host_call_v1"
	engineHostDenied     = uint32(99)
)

type nativeHostAPI struct {
	context  unsafe.Pointer
	dispatch C.PulpEmbedHostDispatch
	release  C.PulpEmbedHostRelease
}

type nativeHostAPIV2 struct {
	context  unsafe.Pointer
	dispatch C.PulpEmbedHostDispatchV2
	release  C.PulpEmbedHostRelease
}

var installedHostAPI struct {
	sync.RWMutex
	api   *nativeHostAPI
	apiV2 *nativeHostAPIV2
}

func init() {
	ext.Register(ext.Capability{
		Name: engineHostCapability, Provider: engineHostProvider,
		Register: bindEngineHost, Stub: bindEngineHostStub,
	})
}

func bindEngineHost(builder wazero.HostModuleBuilder, _ ext.Cell) error {
	builder.NewFunctionBuilder().WithFunc(engineHostCall).Export(engineHostImport)
	return nil
}

func bindEngineHostStub(builder wazero.HostModuleBuilder, _ ext.Cell) error {
	builder.NewFunctionBuilder().WithFunc(func(context.Context, api.Module,
		uint32, uint32, uint32, uint32, uint32, uint32, uint32, uint32) uint32 {
		return engineHostDenied
	}).Export(engineHostImport)
	return nil
}

func engineHostCall(ctx context.Context, module api.Module,
	servicePtr, serviceLen, requestPtr, requestLen,
	responsePtrOut, responseLenOut, errorPtrOut, errorLenOut uint32) uint32 {
	if serviceLen == 0 || serviceLen > maxNameBytes || requestLen > maxRequestBytes {
		return 2
	}
	memory := module.Memory()
	service, ok := memory.Read(servicePtr, serviceLen)
	if !ok {
		return 2
	}
	request, ok := memory.Read(requestPtr, requestLen)
	if !ok {
		return 2
	}
	response, diagnostic, status := dispatchEngineHost(ctx,
		append([]byte(nil), service...), append([]byte(nil), request...))
	if len(response) > maxResponseBytes || len(diagnostic) > maxErrorBytes {
		return 3
	}
	if code := writeGuestBuffer(ctx, module, response, responsePtrOut, responseLenOut); code != 0 {
		return code
	}
	if code := writeGuestBuffer(ctx, module, diagnostic, errorPtrOut, errorLenOut); code != 0 {
		return code
	}
	return status
}

func dispatchEngineHost(ctx context.Context, service, request []byte) ([]byte, []byte, uint32) {
	installedHostAPI.RLock()
	host := installedHostAPI.api
	hostV2 := installedHostAPI.apiV2
	installedHostAPI.RUnlock()
	if hostV2 != nil && hostV2.dispatch != nil {
		principal, principalOK := ctx.Value(embedPrincipalContextKey{}).(uint64)
		applicationID, applicationOK := ctx.Value(embedApplicationIDContextKey{}).(string)
		if !principalOK || principal == 0 || !applicationOK {
			return nil, []byte("native engine caller identity is unavailable"), 4
		}
		var response, diagnostic C.PulpEmbedBuffer
		status := C.pulp_embed_host_dispatch_v2(hostV2.dispatch, hostV2.context,
			C.uint64_t(principal), unsafe.Pointer(unsafe.StringData(applicationID)), C.size_t(len(applicationID)),
			unsafe.Pointer(unsafe.SliceData(service)), C.size_t(len(service)),
			unsafe.Pointer(unsafe.SliceData(request)), C.size_t(len(request)), &response, &diagnostic)
		defer releaseNativeBufferV2(hostV2, &response)
		defer releaseNativeBufferV2(hostV2, &diagnostic)
		responseBytes, err := copyNativeBuffer(response, maxResponseBytes, "native engine response")
		if err != nil {
			return nil, []byte(err.Error()), 3
		}
		diagnosticBytes, err := copyNativeBuffer(diagnostic, maxErrorBytes, "native engine diagnostic")
		if err != nil {
			return nil, []byte(err.Error()), 3
		}
		return responseBytes, diagnosticBytes, uint32(status)
	}
	if host == nil || host.dispatch == nil {
		return nil, []byte("native engine host API is not installed"), 4
	}
	var response, diagnostic C.PulpEmbedBuffer
	status := C.pulp_embed_host_dispatch(host.dispatch, host.context,
		unsafe.Pointer(unsafe.SliceData(service)), C.size_t(len(service)),
		unsafe.Pointer(unsafe.SliceData(request)), C.size_t(len(request)),
		&response, &diagnostic)
	defer releaseNativeBuffer(host, &response)
	defer releaseNativeBuffer(host, &diagnostic)
	responseBytes, err := copyNativeBuffer(response, maxResponseBytes, "native engine response")
	if err != nil {
		return nil, []byte(err.Error()), 3
	}
	diagnosticBytes, err := copyNativeBuffer(diagnostic, maxErrorBytes, "native engine diagnostic")
	if err != nil {
		return nil, []byte(err.Error()), 3
	}
	return responseBytes, diagnosticBytes, uint32(status)
}

func releaseNativeBufferV2(host *nativeHostAPIV2, buffer *C.PulpEmbedBuffer) {
	if host.release != nil && (buffer.data != nil || buffer.len != 0) {
		C.pulp_embed_host_release(host.release, host.context, buffer)
	}
}

func copyNativeBuffer(buffer C.PulpEmbedBuffer, limit int, label string) ([]byte, error) {
	if uint64(buffer.len) > uint64(limit) {
		return nil, fmt.Errorf("%s exceeds its embedding limit", label)
	}
	if buffer.len == 0 {
		return nil, nil
	}
	if buffer.data == nil {
		return nil, errors.New(label + " pointer is null")
	}
	return C.GoBytes(buffer.data, C.int(buffer.len)), nil
}

//export PulpEmbedSetHostApiV2
func PulpEmbedSetHostApiV2(host *C.PulpEmbedHostApiV2, errorOut *C.PulpEmbedBuffer) C.int32_t {
	clearBuffer(errorOut)
	if host == nil {
		if embeddedApps.active() != 0 {
			return putError(errorOut, errors.New("host API cannot be cleared while Pulp applications are active"))
		}
		installedHostAPI.Lock()
		installedHostAPI.apiV2 = nil
		installedHostAPI.Unlock()
		return 0
	}
	if uint64(host.struct_size) < uint64(C.sizeof_PulpEmbedHostApiV2) {
		return putError(errorOut, errors.New("host API v2 structure is too small"))
	}
	if host.abi_version != C.PULP_EMBED_HOST_ABI_VERSION_V2 {
		return putError(errorOut, fmt.Errorf("unsupported host API v2 version %d", uint32(host.abi_version)))
	}
	if host.dispatch == nil || host.release == nil {
		return putError(errorOut, errors.New("host API v2 dispatch and release callbacks are required"))
	}
	if embeddedApps.active() != 0 {
		return putError(errorOut, errors.New("host API cannot be replaced while Pulp applications are active"))
	}
	installedHostAPI.Lock()
	installedHostAPI.apiV2 = &nativeHostAPIV2{context: host.context, dispatch: host.dispatch, release: host.release}
	installedHostAPI.Unlock()
	return 0
}

func releaseNativeBuffer(host *nativeHostAPI, buffer *C.PulpEmbedBuffer) {
	if host.release != nil && (buffer.data != nil || buffer.len != 0) {
		C.pulp_embed_host_release(host.release, host.context, buffer)
	}
}

func writeGuestBuffer(ctx context.Context, module api.Module, value []byte, pointerOut, lengthOut uint32) uint32 {
	var pointer uint32
	if len(value) != 0 {
		allocate := module.ExportedFunction("pulp_alloc")
		if allocate == nil {
			return 7
		}
		results, err := allocate.Call(ctx, uint64(len(value)))
		if err != nil || len(results) == 0 {
			return 7
		}
		pointer = uint32(results[0])
		if pointer == 0 || !module.Memory().Write(pointer, value) {
			return 8
		}
	}
	if !module.Memory().WriteUint32Le(pointerOut, pointer) ||
		!module.Memory().WriteUint32Le(lengthOut, uint32(len(value))) {
		return 8
	}
	return 0
}

//export PulpEmbedSetHostApi
func PulpEmbedSetHostApi(host *C.PulpEmbedHostApi, errorOut *C.PulpEmbedBuffer) C.int32_t {
	clearBuffer(errorOut)
	if host == nil {
		if embeddedApps.active() != 0 {
			return putError(errorOut, errors.New("host API cannot be cleared while Pulp applications are active"))
		}
		installedHostAPI.Lock()
		installedHostAPI.api = nil
		installedHostAPI.Unlock()
		return 0
	}
	if uint64(host.struct_size) < uint64(C.sizeof_PulpEmbedHostApi) {
		return putError(errorOut, errors.New("host API structure is too small"))
	}
	if host.abi_version != C.PULP_EMBED_HOST_ABI_VERSION {
		return putError(errorOut, fmt.Errorf("unsupported host API version %d", uint32(host.abi_version)))
	}
	if host.dispatch == nil || host.release == nil {
		return putError(errorOut, errors.New("host API dispatch and release callbacks are required"))
	}
	if embeddedApps.active() != 0 {
		return putError(errorOut, errors.New("host API cannot be replaced while Pulp applications are active"))
	}
	installedHostAPI.Lock()
	installedHostAPI.api = &nativeHostAPI{context: host.context, dispatch: host.dispatch, release: host.release}
	installedHostAPI.Unlock()
	return 0
}
