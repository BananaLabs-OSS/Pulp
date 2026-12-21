# Pulp / composition

Scope: `composition/` and descendants. Read the [project instructions](../AGENTS.md) and [project map](../agent-docs/overview.md) first.

Contains the composed implementation. Follow the application manifest to distinguish policy orchestration, state owners, presentation, and host effects.

## Entry points

- [contracts.go](contracts.go)
- [contracts_test.go](contracts_test.go)

## Verification and impact

Use [project verification guidance](../agent-docs/development.md). Nested modules require their own test invocation; a parent test command may not include them. Trace cross-project consumers in [connections](../agent-docs/connections.md) when changing an exported contract.

## Package responsibility from source

Package composition defines language-neutral contracts used by Lua to wire sealed Pulp modules without giving those modules direct references to one another. Source: [contracts.go](contracts.go).


## Public type entry points

These names are a bounded navigation aid from local Go declarations, not a complete API contract. Read their fields, validation, callers, and tests before changing wire or storage behavior.

- [contracts.go](contracts.go): `Kind`, `Contract`, `Module`, `Catalog`.
