# Pulp: development and verification

`run.InspectApplicationRequirements` validates a composition and returns its
canonical identity, cell names, requested native capabilities and host-consumed
services without starting it or approving permissions. Registration hosts can
compare these facts with explicit operator policy. Focused checks:
`go test ./run -run TestInspectApplicationRequirements`.

Commands are derived from checked-in manifests, not executed by the documentation survey. Read the applicable project runbook and scripts before running integration, migration, publishing, or deployment commands.

## Go module boundaries

A root `go test ./...` does not cross nested go.mod boundaries. Run affected package tests from each owning module. Check its Go version, build tags, replacements, platform requirements, and CI before choosing flags; do not create or remove go.work as a documentation-side change. Cell reactor builds may need a different target than native tests.

| Manifest | Module | Go directive |
| --- | --- | --- |
| [go.mod](../go.mod) | `github.com/BananaLabs-OSS/Pulp` | `1.25.13` |

## Change validation

For code changes, run the narrow relevant test first and the owning project gates next. For guide-only changes, verify local links, scope, and preservation of existing instructions; no service launch or production access is needed.

## Historical application fixtures

Some tests in `./run` still require the legacy Evolution, Sessions-Gene,
and Bananauth Pulp application sources, even with `-short`. For those
tests, set `PULP_TEST_WORKSPACE` to the absolute path of a single qualified
fixture workspace containing the matching source checkouts. The resolver
validates the selected workspace and fails if its required markers are
missing. The fixture sources stay in their recovery workspace. For native
Sessions verification, use the current backend and policy checkouts.

Verify fixture discovery before running a historical integration suite:

```sh
PULP_TEST_WORKSPACE=/absolute/path/to/qualified-fixture-workspace \
  go test ./run -run '^TestFixtureDeclaredWorkspaceResolvesApplicationSources$'
```

## Host readiness without application routes

A host manifest declaring `health_path` starts the host gateway even when it
has no application routes. Supply `-http-port` for that listener. The declared
path accepts GET and HEAD; declaring neither routes nor a health path retains
fully headless operation. `TestHostedHealthOnlyGatewayLifecycle` exercises
the listener, unmatched-path rejection, required address, and shutdown.

## Native effect lifecycle ownership

Embedded application shutdown must finish its lifecycle observer's drain before
retiring cells or capability runtimes. A failed drain retains the application for
a later shutdown retry. `HostedEffectTestHostOptions.Lifecycle` supplies that same
explicit observer contract to composed tests, including the V2 provider callback.
Tests with native effect owners must opt in; the helper does not infer native
logical-owner scopes from physical Wasm placements or sweep another host's scopes.
A failed startup cleanup may return a non-nil test host alongside its error so the
caller can retain ownership and retry shutdown.

### Actually bound guest capabilities

[Registry.bind](../internal/host/capability.go) records each actual `Register`
attempt on its concrete `Cell`, including attempts which fail after acquiring
native state. Undeclared stubs and logical members of fused modules do not acquire
cleanup ownership. The immutable loaded cell scope is the extension's actual
binding scope; native owner scopes used by application outbox executors remain a
separate lifecycle responsibility described above.

[Cell.Close](../internal/host/cell.go) serializes against guest entry points,
closes the guest module/runtime (or its own cached-module lease), then invokes
only the recorded capabilities' `TeardownCell` hooks with that cell's exact
routing ID. It never substitutes `TeardownScope`: existing HTTP and SQLite
implementations intentionally use that hook for an entire application instance.
A missing cell hook is not permission to sweep application state. Shared cached
compilation runtimes remain owned by their cache, not by an individual cell.

Failed module or capability cleanup remains retryable. A failed loader can return
a non-nil partial `Cell` with its error when cleanup could not complete; the owner
must retain it and retry `Close`. Runtime and test-host shutdown must not discard
that ownership or proceed to application-wide teardown while cell cleanup fails.
[Control shutdown/reload](../run/ops.go) skips hooks already owned by the actual
guest binding while retaining existing untracked control hooks. Reload and crash
replacement retire the old binding **before** registering another cell at the
same scope, so old cleanup cannot erase new extension state.

Independent applications, instances, and placement IDs have distinct routing
identities. Concurrent hosts using an identical complete scope are unsupported:
extension resource keys do not contain an additional hosting-runtime identity.
Do not infer ownership from a lookalike cell name or use a global registry reset.

Focused checks are `TestBoundGuest*` in
[bound_capability_lifecycle_test.go](../internal/host/bound_capability_lifecycle_test.go)
and `TestActualGuest*` in
[actual_guest_control_lifecycle_test.go](../run/actual_guest_control_lifecycle_test.go).
These cover actual binding, partial failures, cached-runtime isolation, hook
retry, distinct scopes, and replacement ordering. Application SDK tests still
need to demonstrate that their actual guest-bound provider client is retired.
