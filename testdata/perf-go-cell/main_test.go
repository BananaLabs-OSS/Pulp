package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"runtime/debug"
	"testing"
)

func TestConfigRejectsMissingMalformedOverflowAndOutOfBounds(t *testing.T) {
	for _, raw := range []string{"", `{}`, `{"state_bytes":null,"payload_bytes":1}`, `{"state_bytes":-1,"payload_bytes":1}`, `{"state_bytes":4294967296,"payload_bytes":1}`, `{"state_bytes":33554433,"payload_bytes":1}`, `{"state_bytes":0,"payload_bytes":1048577}`, `{"state_bytes":0,"payload_bytes":0,"gc_percent":-2}`, `{"state_bytes":0,"payload_bytes":0,"gc_percent":1001}`, `{"state_bytes":0,"payload_bytes":0,"secret":"not-allowed"}`, `{"state_bytes":0,"payload_bytes":0} {}`} {
		if _, err := decodeConfig([]byte(raw)); err == nil {
			t.Fatal("invalid config accepted", raw)
		}
	}
	if _, err := decodeConfig(bytes.Repeat([]byte(" "), maxConfigBytes+1)); err == nil {
		t.Fatal("unbounded config")
	}
	for _, raw := range []string{`{"state_bytes":0,"payload_bytes":0}`, `{"state_bytes":33554432,"payload_bytes":1048576,"gc_percent":-1}`} {
		if _, err := decodeConfig([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
}
func TestStateCounterEchoCopiesAndStats(t *testing.T) {
	prior := debug.SetGCPercent(100)
	defer debug.SetGCPercent(prior)
	if err := initialize([]byte(`{"state_bytes":1024,"payload_bytes":64,"gc_percent":20}`)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(state, bytes.Repeat([]byte{0x5a}, 1024)) {
		t.Fatal("state not touched")
	}
	input := []byte("hello")
	out, err := respond("perf.echo", input, 0)
	if err != nil {
		t.Fatal(err)
	}
	input[0] = 'x'
	if string(out) != "hello" {
		t.Fatal("response aliases input")
	}
	for i := uint32(1); i <= 2; i++ {
		out, err = respond("perf.counter", nil, 0)
		if err != nil || binary.LittleEndian.Uint32(out) != i {
			t.Fatal("counter", out, err)
		}
	}
	out, err = respond("perf.stats", nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	var stats statistics
	if err = json.Unmarshal(out, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.SchemaVersion != 1 || stats.StateBytes != 1024 || stats.GOGCPercent != 20 || stats.RetainedBuffers != 2 {
		t.Fatal(stats)
	}
	if _, err = respond("perf.echo", make([]byte, 65), 0); err == nil {
		t.Fatal("oversize")
	}
	if _, err = respond("unknown", nil, 0); err == nil {
		t.Fatal("unknown")
	}
	if err = initialize([]byte(`{"state_bytes":0,"payload_bytes":0}`)); err != nil {
		t.Fatal(err)
	}
	out, err = respond("perf.counter", nil, 0)
	if err != nil || binary.LittleEndian.Uint32(out) != 1 || gcPercent != 100 {
		t.Fatal("reinit/default GC")
	}
}
