# Pulp native embedding bridge

`pulp-embed` builds a native shared library around Pulp's direct application
runtime. It is a generic mechanism boundary: application policy remains in
capability-bounded WASM cells and the verified Lua composition.

Build it with the repository's pinned Go version:

```sh
CGO_ENABLED=1 go build -trimpath -buildmode=c-shared \
  -o libpulp_embed.so ./cmd/pulp-embed
```

The Go toolchain emits `libpulp_embed.h` beside the library. Its exported
functions are:

- `PulpEmbedStart`: validate and start one `pulp.app.toml`, returning an opaque
  process-local handle.
- `PulpEmbedCall`: synchronously call one provider declared by one cell.
- `PulpEmbedShutdown`: revoke the handle, wait for any active call, and stop
  that application only.
- `PulpEmbedBufferFree`: release and clear a response or error buffer allocated
  by the bridge.
- `PulpEmbedSetHostApi`: install the native engine-service dispatcher before
  any application starts.

Status `0` is success, `1` is a bounded diagnostic error, and `2` means even
the diagnostic buffer could not be allocated. Every returned buffer must be
released exactly once. Empty successful responses have a null data pointer and
zero length.

Manifest and storage paths must be absolute. The bridge starts Pulp with an
empty inherited host environment and grants no additional capabilities.
Request and response bodies are opaque bytes, normally MessagePack, and are
limited to 8 MiB each. Names, paths, errors, and call durations are also
bounded. Timeout `0` selects 30 seconds; nonzero timeouts may not exceed ten
minutes.

Calls for one application handle are serialized because a Pulp cell is a
single-threaded reactor. Different handles may progress concurrently. A
shutdown first revokes its handle, then waits for an active call before
stopping the runtime.

## Native engine services

Cells declaring `engine.host.v1` can call the
`pulp.engine_host_call_v1` WASM import. Services have independently versioned
names such as `physics.character.step.v1` and `render.submit.v1`; requests,
responses, and diagnostics are opaque MessagePack bytes.

The engine owns callback output buffers. Pulp calls the installed `release`
callback exactly once for every non-empty output. The host API is copied when
installed and cannot be replaced while an application is active. It contains
no Filament, Jolt, Luanti, or gameplay types, so providers remain replaceable.
Passing a null API clears the dispatcher after all applications have stopped.
