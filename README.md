# Pulp

A modular application runtime: a small Go host, capability-bounded Wasm cells,
Lua-owned composition, immutable module resolution, and optional verified
fusion.

## Standalone products

The CLI assembles either a native-hosted composition or a browser-local
composition. Native products receive a focused executable. Browser-local
products receive the browser Pulp runtime, an immutable execution manifest,
and exact hash-verified capability-free Wasm cells alongside their surface:

```sh
pulp product plan
pulp product package -surface web -output dist/web
pulp product install -assembly dist/web -store .pulp/releases
pulp product activate -store .pulp/releases -digest <digest>
pulp product rollback -store .pulp/releases
pulp product state -store .pulp/releases
```

`pulp-product` remains available as a compatibility alias. New tooling should
use `pulp product`.

A surface selects browser-local execution explicitly. Other surfaces in the
same product can continue using the native host:

```json
{
  "id": "web",
  "kind": "web",
  "root": "public",
  "execution": {
    "mode": "browser-local",
    "cells": [
      {
        "id": "rules",
        "manifest": "rules/pulp.cell.toml",
        "asset": "pulp/rules.wasm"
      }
    ],
    "capabilities": {
      "optional": ["notification.show.v1"]
    }
  }
}
```

Browser-local cells must remain free of native host capabilities. Cells in the
same named execution group may use manifest-authorized synchronous sibling
calls, which supports Lua orchestration without widening either cell's
contract. Unrelated groups remain isolated. Optional browser/native
integrations are surface capabilities rather than ambient Wasm imports. The
generated `pulp/pulp.browser.json` records exact cell identities, providers,
dependencies, configuration, limits, artifact locations, and SHA-256 digests.
Each execution group runs in a module worker. Initialization and provider calls
use a bounded deadline (five seconds when unspecified); a runaway group is
terminated without blocking the product surface.

## Status

Pulp is active pre-1.0 infrastructure. The current implementation includes
application manifests, dependency-ordered parallel initialization, capability
isolation, HTTP/WebSocket/SSE transport, scoped storage, cross-application
calls, deterministic Lua composition, immutable registry locks, snapshots,
live reconciliation, placement planning, and verified fusion activation.

The architecture and its supporting repositories are mapped in
[`docs/PUBLIC_PLATFORM.md`](docs/PUBLIC_PLATFORM.md). A fresh auditor can clone
the complete sibling workspace with `scripts/bootstrap-public-workspace.sh`.

```sh
git clone https://github.com/BananaLabs-OSS/Pulp.git
Pulp/scripts/bootstrap-public-workspace.sh pulp-platform
Pulp/scripts/audit-public-workspace.sh pulp-platform
```

## Running

```sh
go build -o pulp ./cmd/pulp
./pulp -manifest path/to/pulp.cell.toml
./pulp -manifest path/to/pulp.cell.toml -http-port 9090
./pulp -app path/to/pulp.app.toml
```

Send `SIGINT` (Ctrl+C) or `SIGTERM` to shut down. On Windows, `Ctrl+Break` works (the runtime listens for `SIGBREAK` too).

Flags:

- `-manifest` — path to `pulp.cell.toml`. May be repeated or comma-separated for multi-cell deployments.
- `-app` — path to one `pulp.app.toml` application composition. Cannot be combined with `-manifest`.
- `-http-port` — HTTP / WS / SSE listener port (default `8080`). Used only when the cell declares an inbound transport capability. Overridden by `HTTP_PORT` env var.
- `-storage-root` — root directory for cell-scoped storage (default `./data`). Each cell gets `{root}/{cell_name}/`.

TLS is controlled by `HTTP_CERT` and `HTTP_KEY` environment variables (paths to PEM files), read by `Pulp-ext-http` during Setup — not by command-line flags.

`PULP_INIT_TIMEOUT_MS` gives `pulp_init` a separate, finite startup budget
(1–900000 milliseconds) for restoring durable state. If omitted, initialization
uses the cell's normal call timeout. Parent cancellation and shorter parent
deadlines still apply. This setting does not extend step, provider, or shutdown
calls; invalid values reject initialization before entering the guest.

Cells that need a deployment secret can opt into individual host environment
values without inheriting the host environment. Map a config key to an
environment variable in the cell manifest; an unset variable leaves the
regular `[config]` value unchanged:

```toml
[config]
service_token = ""

[config_env]
service_token = "SERVICE_TOKEN"
```

Nested configuration uses a quoted dotted key, for example
`"values.service_token" = "SERVICE_TOKEN"`.

## Application manifests

`pulp.app.toml` makes a named application from cell manifests plus one verified
Lua orchestration script:

```toml
schema_version = 1
name = "evolution"
version = "2026.7.25"
cells = [
  "cells/sessions/pulp.cell.toml",
  "cells/lua-orchestrator/pulp.cell.toml",
  "cells/evolution/pulp.cell.toml",
]

[orchestrator]
manifest = "cells/lua-orchestrator/pulp.cell.toml"
script = "evolution.lua"
sha256 = "64-lower-or-uppercase-hex-characters"
```

Every path must be relative to `pulp.app.toml`. The orchestrator manifest must
also appear in `cells`. Pulp verifies the script SHA-256, injects its bytes as
the orchestrator cell's `config.script`, then performs the same duplicate,
dependency, and cycle validation used by repeated `-manifest` flags.

## Cell contract

A valid cell ships with a `pulp.cell.toml` next to a WASM module. The TOML declares identity, dependencies, capabilities, and a free-form `[config]` table:

```toml
name = "echo"
version = "0.1.0"
wasm = "echo.wasm"                # defaults to cell.wasm if omitted

provides = []
consumes = []
capabilities = ["transport.http.inbound"]

shared_memory_groups = []
dedicated_thread = false
snapshotable = false

[config]
```

The WASM module must export:

```
pulp_alloc(size u32) -> u32                      // returns a pointer into the cell's linear memory
pulp_free(ptr u32, size u32)                     // (optional) frees what pulp_alloc returned
pulp_init(cfg_ptr u32, cfg_len u32) -> i32       // receives MessagePack-encoded [config] bytes
pulp_step(in_ptr u32, in_len u32)  -> i32        // returns an arena handle, 0 = no output
pulp_shutdown()                    -> i32
```

The step envelope passed to `pulp_step` is little-endian:

```
call_number  u64
wall_time    u64  (unix nanoseconds)
payload_len  u32
payload      bytes            // MessagePack-encoded StepEvent (see below) or empty
```

When an inbound transport event is pending, the payload is a MessagePack-encoded `StepEvent`:

```
StepEvent {
  kind:    string    // "http.request", "ws.open", "ws.frame", "ws.close"
  payload: bytes     // MessagePack-encoded per-kind struct
}
```

## Transport capabilities (v0.3)

Cells opt into transport by listing capabilities in the manifest and calling the matching host imports (from the `pulp` import module).

### `transport.http.inbound`

Cell calls `http_register` during `pulp_init` to declare routes; incoming requests arrive as `StepEvent{kind:"http.request"}`; cell replies with `http_respond`.

```
http_register(req_ptr, req_len) -> error_code     // req = msgpack {method, path}
http_respond (resp_ptr, resp_len) -> error_code    // resp = msgpack HTTPResponse {id, status, headers, body}
```

Path patterns support `:param` segments (e.g. `/echo/:msg`).

### `transport.http.outbound`

Cell calls `http_fetch` to make an outbound HTTP request. The host performs the call synchronously and writes a MessagePack `HTTPResponse` into the cell's linear memory via `pulp_alloc`.

```
http_fetch(req_ptr, req_len, resp_ptr_out, resp_len_out) -> error_code
// req  = msgpack HTTPFetchRequest {method, url, headers, body}
// resp = msgpack HTTPResponse {status, headers, body}
```

### `transport.ws.inbound`

Cell registers a WebSocket path; the host upgrades matching HTTP requests. Connection events (`ws.open`, `ws.frame`, `ws.close`) are delivered through `StepEvent`. Cell sends frames via `ws_send` and closes via `ws_close`.

```
ws_register(path_ptr, path_len)         -> error_code
ws_send    (req_ptr, req_len)           -> error_code  // msgpack {conn_id, opcode, payload}
ws_close   (req_ptr, req_len)           -> error_code  // msgpack {conn_id, code, reason}
```

### `transport.sse`

Cell registers an SSE path; clients that GET the path receive a long-poll event stream. Cell pushes events to every subscriber on that path via `sse_emit`. A 15-second keepalive comment is written automatically.

```
sse_register(path_ptr, path_len) -> error_code
sse_emit    (req_ptr, req_len)   -> error_code  // msgpack {path, id?, event?, data}
```

All four capabilities share a single listener (`-http-port`). The dispatcher routes WS upgrades and SSE long-polls before falling back to HTTP route matching.

## Storage capabilities (v0.4)

Both capabilities confine the cell to `{-storage-root}/{cell_name}/`.

### `storage.fs`

Per-cell scoped filesystem. Absolute paths, `..`, and null bytes are rejected at the host boundary.

```
fs_read  (path_ptr, path_len, data_ptr_out, data_len_out) -> error_code
         // host allocates the result buffer via pulp_alloc and stores (ptr, len) at the out-addresses
fs_write (path_ptr, path_len, data_ptr, data_len)          -> error_code
fs_delete(path_ptr, path_len)                              -> error_code
```

### `storage.sqlite`

Per-cell SQLite database (`{-storage-root}/{cell_name}/data.db`), backed by `modernc.org/sqlite` — pure Go, no CGo.

```
sqlite_exec (query_ptr, query_len, params_ptr, params_len)                             -> error_code
sqlite_query(query_ptr, query_len, params_ptr, params_len, rows_ptr_out, rows_len_out) -> error_code
// params = msgpack []any (empty when no parameters)
// rows   = msgpack [][]any — outer slice is rows, inner slice is column values in declaration order
```

The `[config]` table is encoded to MessagePack (`github.com/vmihailenco/msgpack/v5`) before delivery, so cells in any language can decode it with any MessagePack library.

## Test cells

- `testdata/heartbeat/` — minimal cell for lifecycle / envelope / config verification.
- `testdata/echo/` — HTTP demo cell. Declares `transport.http.inbound`, registers `GET /echo/:msg` and `POST /echo`.

Build either manually:

```sh
cd testdata/echo
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o echo.wasm .
```

The integration tests rebuild them automatically:

```sh
go test ./...
```

## Dependencies

- `github.com/tetratelabs/wazero` — pure-Go WASM runtime.
- `github.com/BurntSushi/toml` — manifest parser.
- `github.com/vmihailenco/msgpack/v5` — envelope and config encoding.
- `github.com/coder/websocket` — inbound WebSocket upgrade and framing.
- `modernc.org/sqlite` — pure-Go SQLite driver (storage.sqlite capability).
