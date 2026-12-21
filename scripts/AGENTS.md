# Pulp / scripts

Scope: `scripts/` and descendants. Read the [project instructions](../AGENTS.md) and [project map](../agent-docs/overview.md) first.

Contains developer/operational automation. Read a script before executing it; build, migration, and deployment side effects differ.

## Entry points


## Verification and impact

Use [project verification guidance](../agent-docs/development.md). Nested modules require their own test invocation; a parent test command may not include them. Trace cross-project consumers in [connections](../agent-docs/connections.md) when changing an exported contract.
