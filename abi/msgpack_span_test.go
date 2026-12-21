package abi

import (
	"bytes"
	"github.com/vmihailenco/msgpack/v5"
	"testing"
)

func TestMessagePackSpanFamiliesAndMalformedFrames(t *testing.T) {
	valid := [][]byte{{0}, {0xff}, {0xc0}, {0xc2}, {0xc3}, {0xca, 0, 0, 0, 0}, {0xcb, 0, 0, 0, 0, 0, 0, 0, 0}, {0xcc, 1}, {0xcd, 0, 1}, {0xce, 0, 0, 0, 1}, {0xcf, 0, 0, 0, 0, 0, 0, 0, 1}, {0xd0, 1}, {0xd1, 0, 1}, {0xd2, 0, 0, 0, 1}, {0xd3, 0, 0, 0, 0, 0, 0, 0, 1}, {0xa1, 'x'}, {0xd9, 1, 'x'}, {0xda, 0, 1, 'x'}, {0xdb, 0, 0, 0, 1, 'x'}, {0xc4, 1, 1}, {0xc5, 0, 1, 1}, {0xc6, 0, 0, 0, 1, 1}, {0x91, 0xc0}, {0xdc, 0, 1, 0xc0}, {0xdd, 0, 0, 0, 1, 0xc0}, {0x81, 0xc0, 0xc0}, {0xde, 0, 1, 0xc0, 0xc0}, {0xdf, 0, 0, 0, 1, 0xc0, 0xc0}, {0xc7, 1, 1, 2}, {0xc8, 0, 1, 1, 2}, {0xc9, 0, 0, 0, 1, 1, 2}}
	for _, n := range []int{1, 2, 4, 8, 16} {
		code := byte(0xd4)
		switch n {
		case 2:
			code = 0xd5
		case 4:
			code = 0xd6
		case 8:
			code = 0xd7
		case 16:
			code = 0xd8
		}
		valid = append(valid, append([]byte{code}, make([]byte, n+1)...))
	}
	for _, wire := range valid {
		if err := ValidateMessagePackFrame(wire); err != nil {
			t.Fatalf("valid %x: %v", wire, err)
		}
		combined := append(append([]byte{}, wire...), 0xc0)
		n, err := MessagePackValueSpan(combined)
		if err != nil || n != len(wire) {
			t.Fatal("span did not stop after first value")
		}
		if ValidateMessagePackFrame(combined) == nil {
			t.Fatal("trailing value accepted")
		}
		if len(wire) > 1 && ValidateMessagePackFrame(wire[:len(wire)-1]) == nil {
			t.Fatalf("truncated %x accepted", wire)
		}
	}
	for _, wire := range [][]byte{nil, {0xc1}, {0xdf, 0xff, 0xff, 0xff, 0xff}, {0xdd, 0xff, 0xff, 0xff, 0xff}, {0xdb, 0xff, 0xff, 0xff, 0xff}, {0xc6, 0xff, 0xff, 0xff, 0xff}, {0xc9, 0xff, 0xff, 0xff, 0xff}, {0x81, 0xa1, 'x'}, {0xc7, 0}, {0xde, 0}, {0xdc, 0}, {0x92, 0xc0}} {
		if ValidateMessagePackFrame(wire) == nil {
			t.Fatalf("malformed %x accepted", wire)
		}
	}
}
func TestMessagePackSpanDeepUnknownConstantSpace(t *testing.T) {
	deep := append(bytes.Repeat([]byte{0x91}, 100000), 0xc0)
	if err := ValidateMessagePackFrame(deep); err != nil {
		t.Fatal(err)
	}
	if err := ValidateMessagePackFrame(deep[:len(deep)-1]); err == nil {
		t.Fatal("deep truncation accepted")
	}
	malformed := []byte{0xdf, 0xff, 0xff, 0xff, 0xff}
	if allocations := testing.AllocsPerRun(100, func() { _ = ValidateMessagePackFrame(malformed) }); allocations != 0 {
		t.Fatal("malformed container allocated", allocations)
	}
}
func BenchmarkMessagePackSpan(b *testing.B) {
	for _, kind := range []string{"MalformedTinyMap", "Valid2MiBBinary", "DeepUnknown"} {
		b.Run(kind, func(b *testing.B) {
			wire := []byte{0xdf, 0xff, 0xff, 0xff, 0xff}
			if kind == "Valid2MiBBinary" {
				wire, _ = msgpack.Marshal(make([]byte, 2<<20))
			}
			if kind == "DeepUnknown" {
				wire = append(bytes.Repeat([]byte{0x91}, 16384), 0xc0)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(wire)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_ = ValidateMessagePackFrame(wire)
			}
		})
	}
}
func FuzzMessagePackSpan(f *testing.F) {
	for _, seed := range [][]byte{{0xc0}, {0x81, 0xa1, 'x', 0x91, 0xc0}, {0xdf, 0xff, 0xff, 0xff, 0xff}, {0xc7, 1, 0, 1}, {0xa1, 'x'}, {0x92, 0xc0}} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, wire []byte) {
		if len(wire) > 1<<20 {
			t.Skip()
		}
		n, err := MessagePackValueSpan(wire)
		if err == nil && (n < 1 || n > len(wire)) {
			t.Fatal("invalid span")
		}
		if ValidateMessagePackFrame(wire) == nil && (err != nil || n != len(wire)) {
			t.Fatal("frame/span disagree")
		}
	})
}
