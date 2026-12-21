# Pulp: project map

Workspace survey: 2026-09-23. This is a source/navigation snapshot, not proof of a deployed version or passing tests.

A modular application runtime: a small Go host, capability-bounded Wasm cells, Lua-owned composition, immutable module resolution, and optional verified fusion.

## Start here

- [README.md](../README.md) — existing project reference; verify dated claims against source.

## Checkout identity

Local layout: **repository**. Run `git rev-parse --show-toplevel`, `git status --short`, and `git worktree list` in this directory before making changes. Similar names and matching module identities do not prove that two checkouts are interchangeable.

## Component routing

- [cmd](../cmd/AGENTS.md) — scoped entry points and module inventory.
- [composition](../composition/AGENTS.md) — scoped entry points and module inventory.
- [docs](../docs/AGENTS.md) — scoped entry points and module inventory.
- [scripts](../scripts/AGENTS.md) — scoped entry points and module inventory.

## Root source and configuration landmarks

- [abi](../abi/)
- [aicontrol](../aicontrol/)
- [browser](../browser/)
- [cmd](../cmd/)
- [composition](../composition/)
- [docs](../docs/)
- [ext](../ext/)
- [fusion](../fusion/)
- [fusionabi](../fusionabi/)
- [internal](../internal/)
- [product](../product/)
- [registry](../registry/)
- [run](../run/)
- [scripts](../scripts/)
- [ssrfguard](../ssrfguard/)

## Guide maintenance

Keep this overview about responsibilities and entry points. Update [development.md](development.md) for commands, [connections.md](connections.md) for dependencies, and the nearest component guide for local contracts. Do not duplicate entire source files, generated inventories, credentials, or transient deployment state in AGENTS.md.
