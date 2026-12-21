# Pulp: connections

The runtime's Go dependencies on other public BananaLabs-OSS modules, from
[go.mod](../go.mod). Local development resolves them through `replace`
directives to sibling checkouts in the Pulp workspace.

| Module | Sibling checkout |
| --- | --- |
| `github.com/BananaLabs-OSS/Fiber` | `../fiber` |
| `github.com/BananaLabs-OSS/Pulp-ext-entropy` | `../extensions/entropy` |
| `github.com/BananaLabs-OSS/Pulp-ext-fs` | `../extensions/fs` |
| `github.com/BananaLabs-OSS/Pulp-ext-http` | `../extensions/http` |
| `github.com/BananaLabs-OSS/Pulp-ext-jwt` | `../extensions/jwt` |
| `github.com/BananaLabs-OSS/Pulp-ext-oauth` | `../extensions/oauth` |
| `github.com/BananaLabs-OSS/Pulp-ext-sqlite` | `../extensions/sqlite` |
| `github.com/BananaLabs-OSS/Pulp-ext-tcp` | `../extensions/tcp` |
| `github.com/BananaLabs-OSS/Pulp-ext-udp` | `../extensions/udp` |
| `github.com/BananaLabs-OSS/Pulp-ext-workers` | `../extensions/workers` |

Pulp extensions, engines, the registry and applications built on Pulp consume
this module. Check a consumer's own `go.mod` before changing a public contract.
