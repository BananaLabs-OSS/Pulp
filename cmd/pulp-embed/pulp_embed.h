#ifndef PULP_EMBED_H
#define PULP_EMBED_H

#include <stddef.h>
#include <stdint.h>

#define PULP_EMBED_HOST_ABI_VERSION 1u

typedef struct {
	void *data;
	size_t len;
} PulpEmbedBuffer;

typedef int32_t (*PulpEmbedHostDispatch)(void *context, const void *service,
	size_t service_len, const void *request, size_t request_len,
	PulpEmbedBuffer *response, PulpEmbedBuffer *error);
typedef void (*PulpEmbedHostRelease)(void *context, PulpEmbedBuffer *buffer);

typedef struct {
	size_t struct_size;
	uint32_t abi_version;
	void *context;
	PulpEmbedHostDispatch dispatch;
	PulpEmbedHostRelease release;
} PulpEmbedHostApi;

#endif
