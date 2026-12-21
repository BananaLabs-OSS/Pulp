// Package browser embeds Pulp's capability-free browser host so product
// packaging never depends on a neighboring source checkout.
package browser

import _ "embed"

//go:embed runtime.mjs
var Runtime []byte

//go:embed msgpack.mjs
var MessagePack []byte

//go:embed worker.mjs
var Worker []byte
