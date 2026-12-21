package abi

import (
	"bytes"
	"github.com/vmihailenco/msgpack/v5"
	"reflect"
	"testing"
)

func TestHTTPFetchBoundedDecodeCompatibility(t *testing.T) {
	request := HTTPFetchRequest{Method: "POST", URL: "https://example.test", Headers: map[string]string{"A": "b"}, Body: []byte{0, 1}, Timeout: 42, NoRedirect: true}
	mapWire, _ := msgpack.Marshal(request)
	arrayWire, _ := msgpack.Marshal([]any{true, "POST", "https://example.test", map[string]string{"A": "b"}, []byte{0, 1}, int64(42)})
	// Duplicate headers fields merge; duplicate values overwrite. Null resets.
	var buf bytes.Buffer
	e := msgpack.NewEncoder(&buf)
	e.EncodeMapLen(4)
	e.EncodeString("headers")
	e.Encode(map[string]string{"A": "first"})
	e.EncodeString("headers")
	e.Encode(map[string]string{"B": "second"})
	e.EncodeString("method")
	e.EncodeString("GET")
	e.EncodeString("method")
	e.EncodeString("POST")
	for _, wire := range [][]byte{mapWire, arrayWire, {0xc0}, {0x90}, {0x80}, buf.Bytes(), {0x81, 0xa7, 'h', 'e', 'a', 'd', 'e', 'r', 's', 0xc0}, {0x81, 0xa4, 'b', 'o', 'd', 'y', 0xa1, 'x'}} {
		var legacy HTTPFetchRequest
		oldErr := msgpack.Unmarshal(wire, &legacy)
		got, err := DecodeHTTPFetchRequest(wire)
		if (oldErr == nil) != (err == nil) || err == nil && !reflect.DeepEqual(got, legacy) {
			t.Fatalf("compatibility mismatch %x got%#v/%v old%#v/%v", wire, got, err, legacy, oldErr)
		}
	}
}
func TestHTTPFetchBoundedDecodeRejectsMalformedBeforeAllocation(t *testing.T) {
	malformed := []byte{0x81, 0xa7, 'h', 'e', 'a', 'd', 'e', 'r', 's', 0xdf, 0xff, 0xff, 0xff, 0xff}
	if allocations := testing.AllocsPerRun(100, func() {
		if _, err := DecodeHTTPFetchRequest(malformed); err == nil {
			t.Fatal("malformed accepted")
		}
	}); allocations > 1 {
		t.Fatal("malformed map preallocated", allocations)
	}
	// Unknown nested values are ignored without recursive library Skip.
	wire := append([]byte{0x81, 0xa1, 'x'}, bytes.Repeat([]byte{0x91}, 100000)...)
	wire = append(wire, 0xc0)
	if _, err := DecodeHTTPFetchRequest(wire); err != nil {
		t.Fatal(err)
	}
	for _, wire := range [][]byte{{0x91, 0xc0}, {0x81, 0xa7, 'h', 'e', 'a', 'd', 'e', 'r', 's', 0x91, 0xc0}, {0x80, 0xc0}} {
		if _, err := DecodeHTTPFetchRequest(wire); err == nil {
			t.Fatal("invalid shape/trailing wire accepted")
		}
	}
}

func TestHTTPFetchRejectsExtensionWrappedContainers(t *testing.T) {
	ext := []byte{0xc7, 6, 0, 0x81, 0xdb, 0xff, 0xff, 0xff, 0xff}
	headers := append([]byte{0x81, 0xa7, 'h', 'e', 'a', 'd', 'e', 'r', 's'}, ext...)
	// Ext payload is opaque and syntactically valid MessagePack; its truncated
	// inner map/string must not be passed to DecodeMapLen/DecodeString.
	for _, wire := range [][]byte{ext, headers} {
		if allocations := testing.AllocsPerRun(100, func() {
			if _, err := DecodeHTTPFetchRequest(wire); err == nil {
				t.Fatal("extension-wrapped typed container accepted")
			}
		}); allocations > 6 {
			t.Fatal("extension wrapper allocation amplification", allocations)
		}
	}
	// The original struct decoder rejected extension roots. The original
	// typed map decoder incidentally accepted extension-wrapped header maps;
	// the canonical SDK header-map contract now rejects that undocumented form.
	emptyWrappedMap := []byte{0xc7, 1, 0, 0x80}
	var oldRoot HTTPFetchRequest
	if msgpack.Unmarshal(emptyWrappedMap, &oldRoot) == nil {
		t.Fatal("legacy root unexpectedly accepted extension")
	}
	wrappedEmptyHeaders := append([]byte{0x81, 0xa7, 'h', 'e', 'a', 'd', 'e', 'r', 's'}, emptyWrappedMap...)
	var oldHeaders HTTPFetchRequest
	if err := msgpack.Unmarshal(wrappedEmptyHeaders, &oldHeaders); err != nil {
		t.Fatal("legacy wrappedheaderfixture invalid", err)
	}
	if _, err := DecodeHTTPFetchRequest(wrappedEmptyHeaders); err == nil {
		t.Fatal("undocumented wrappedheaders shape accepted")
	}
	unknown := append([]byte{0x81, 0xa1, 'x'}, ext...)
	var legacy HTTPFetchRequest
	oldErr := msgpack.Unmarshal(unknown, &legacy)
	got, err := DecodeHTTPFetchRequest(unknown)
	if oldErr != nil || err != nil || !reflect.DeepEqual(got, legacy) {
		t.Fatal("ignored opaque extension compatibility changed", oldErr, err)
	}
}
