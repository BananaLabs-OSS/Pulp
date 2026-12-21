# Pulp / cmd

Scope: `cmd/` and descendants. Read the [project instructions](../AGENTS.md) and [project map](../agent-docs/overview.md) first.

Contains executable entry points. Follow each command to its implementation and configuration; command presence does not imply production use.

## Entry points

- [pulp](pulp/)
- [pulp-cache-warm](pulp-cache-warm/)
- [pulp-demo](pulp-demo/)
- [pulp-http-test](pulp-http-test/)
- [pulp-perf](pulp-perf/) — bounded core-WASM and Go/WASI runtime benchmarks; see [performance guidance](../docs/runtime-performance.md).
- [pulp-product](pulp-product/)
- [pulp-registry](pulp-registry/)
- [pulp-seme-function-proof](pulp-seme-function-proof/)
- [pulp-seme-proof](pulp-seme-proof/)

## Verification and impact

Use [project verification guidance](../agent-docs/development.md). Nested modules require their own test invocation; a parent test command may not include them. Trace cross-project consumers in [connections](../agent-docs/connections.md) when changing an exported contract.
