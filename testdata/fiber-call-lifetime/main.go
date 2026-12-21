package main

import (
	"github.com/BananaLabs-OSS/Fiber/pulp"
	"runtime"
)

func main() {}
func init() {
	pulp.Provide("sibling", func(args []byte) ([]byte, error) { return pulp.Call("target", "echo", args) })
	pulp.Provide("application", func(args []byte) ([]byte, error) { return pulp.AppCall("app", "primary", "target", "echo", args) })
}

//go:noinline
func grow(n int) byte {
	var frame [4096]byte
	for i := range frame {
		frame[i] = byte(i + n)
	}
	if n > 0 {
		frame[n%len(frame)] ^= grow(n - 1)
	}
	runtime.KeepAlive(&frame)
	return frame[n%len(frame)]
}

//go:wasmexport probe_grow
func probeGrow() uint32 { return uint32(grow(40)) }

//go:wasmexport probe_gc
func probeGC() { runtime.GC() }

//go:wasmexport probe_alloc_live
func probeAllocLive() uint32 { return pulp.AllocLive() }
