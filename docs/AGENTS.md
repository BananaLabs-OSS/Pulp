# Pulp / docs

Scope: `docs/` and descendants. Read the [project instructions](../AGENTS.md) and [project map](../agent-docs/overview.md) first.

Contains project references and historical material. Keep plans distinct from current implementation, preserve dates, and link authoritative code.

## Entry points

- [AI_MCP.md](AI_MCP.md)
- [APPLICATION_COMPOSITION_IDENTITY.md](APPLICATION_COMPOSITION_IDENTITY.md)
- [CHECKPOINT_2026-09-08.md](CHECKPOINT_2026-09-08.md)
- [GO_SOURCE_LOCK.md](GO_SOURCE_LOCK.md)
- [MODULE_WORKFLOW.md](MODULE_WORKFLOW.md)
- [PLACEMENT-GRANTS.md](PLACEMENT-GRANTS.md)
- [PUBLIC_PLATFORM.md](PUBLIC_PLATFORM.md)
- [UNIFIED_CLI.md](UNIFIED_CLI.md)
- [headless-timers.md](headless-timers.md)

## Verification and impact

Use [project verification guidance](../agent-docs/development.md). Nested modules require their own test invocation; a parent test command may not include them. Trace cross-project consumers in [connections](../agent-docs/connections.md) when changing an exported contract.
