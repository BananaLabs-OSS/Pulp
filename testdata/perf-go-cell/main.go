// perf-go-cell is a standalone ordinary-Go WASI reactor benchmark fixture.
// It deliberately imports no Fiber or Pulp capability SDK.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"runtime/debug"
)

const maxStateBytes = 32 << 20
const maxPayloadBytes = 1 << 20
const maxConfigBytes = 4096
const maxAllocationBytes = maxPayloadBytes + 4096

type config struct {
	StateBytes   *uint32 `json:"state_bytes"`
	PayloadBytes *uint32 `json:"payload_bytes"`
	GCPercent    *int    `json:"gc_percent,omitempty"`
}

var state []byte
var payloadLimit uint32
var counter uint32
var gcPercent = 100
var initialized bool

func decodeConfig(input []byte) (config, error) {
	var c config
	if len(input) == 0 || len(input) > maxConfigBytes {
		return c, errors.New("config length invalid")
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return c, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return c, errors.New("trailing JSON")
	}
	if c.StateBytes == nil || c.PayloadBytes == nil || *c.StateBytes > maxStateBytes || *c.PayloadBytes > maxPayloadBytes {
		return c, errors.New("state/payload bound invalid")
	}
	if c.GCPercent != nil && (*c.GCPercent < -1 || *c.GCPercent > 1000) {
		return c, errors.New("gc percent bound invalid")
	}
	return c, nil
}
func initialize(input []byte) error {
	c, err := decodeConfig(input)
	if err != nil {
		return err
	}
	percent := 100
	if c.GCPercent != nil {
		percent = *c.GCPercent
	}
	debug.SetGCPercent(percent)
	next := make([]byte, *c.StateBytes)
	for i := range next {
		next[i] = 0x5a
	}
	state = next
	payloadLimit = *c.PayloadBytes
	counter = 0
	gcPercent = percent
	initialized = true
	return nil
}

type statistics struct {
	SchemaVersion   int    `json:"schema_version"`
	HeapAllocBytes  uint64 `json:"heap_alloc_bytes"`
	HeapSysBytes    uint64 `json:"heap_sys_bytes"`
	SysBytes        uint64 `json:"sys_bytes"`
	GCCycles        uint64 `json:"gc_cycles"`
	GOGCPercent     int    `json:"gogc_percent"`
	StateBytes      uint32 `json:"state_bytes"`
	RetainedBuffers uint32 `json:"retained_buffers"`
}

func respond(name string, args []byte, retained uint32) ([]byte, error) {
	if !initialized {
		return nil, errors.New("fixture not initialized")
	}
	if uint32(len(args)) > payloadLimit {
		return nil, errors.New("payload exceeds configured bound")
	}
	switch name {
	case "perf.echo":
		return append([]byte(nil), args...), nil
	case "perf.counter":
		counter++
		out := make([]byte, 4)
		binary.LittleEndian.PutUint32(out, counter)
		return out, nil
	case "perf.stats":
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return json.Marshal(statistics{1, m.HeapAlloc, m.HeapSys, m.Sys, uint64(m.NumGC), gcPercent, uint32(len(state)), retained})
	default:
		return nil, errors.New("unknown fixture provider")
	}
}
func main() {}
