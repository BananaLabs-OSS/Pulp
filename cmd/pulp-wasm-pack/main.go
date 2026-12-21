// pulp-wasm-pack combines sparse active data segments in validated WASM modules.
// Code and every other section are copied byte-for-byte. Consumers must pin and
// validate the resulting artifact, just as they would a newly linked module.
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

func uint32LEB(r *bytes.Reader) (uint32, error) {
	var n uint32
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		if i == 4 && b > 15 {
			return 0, fmt.Errorf("invalid u32 LEB")
		}
		n |= uint32(b&127) << (7 * i)
		if b < 128 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("invalid u32 LEB")
}

func vector(r *bytes.Reader) ([]byte, error) {
	n, err := uint32LEB(r)
	if err != nil {
		return nil, err
	}
	if uint64(n) > uint64(r.Len()) {
		return nil, io.ErrUnexpectedEOF
	}
	b := make([]byte, n)
	_, err = io.ReadFull(r, b)
	return b, err
}

func appendU32(b []byte, n uint32) []byte {
	for n >= 128 {
		b = append(b, byte(n)|128)
		n >>= 7
	}
	return append(b, byte(n))
}

func appendI32(b []byte, n uint32) []byte {
	for n >= 64 {
		b = append(b, byte(n)|128)
		n >>= 7
	}
	return append(b, byte(n))
}

// Imports may include functions/globals/tables, but never an existing memory:
// filling gaps with zeroes is safe only for a newly allocated local memory.
func checkImports(payload []byte) error {
	r := bytes.NewReader(payload)
	n, err := uint32LEB(r)
	if err != nil {
		return err
	}
	for i := uint32(0); i < n; i++ {
		if _, err = vector(r); err != nil {
			return err
		}
		if _, err = vector(r); err != nil {
			return err
		}
		kind, e := r.ReadByte()
		if e != nil {
			return e
		}
		switch kind {
		case 0:
			_, err = uint32LEB(r)
		case 1:
			_, err = r.ReadByte()
			if err == nil {
				_, err = limits(r)
			}
		case 3:
			_, err = r.ReadByte()
			if err == nil {
				_, err = r.ReadByte()
			}
		default:
			return fmt.Errorf("unsupported import kind %d (imported memory cannot be packed)", kind)
		}
		if err != nil {
			return err
		}
	}
	if r.Len() != 0 {
		return fmt.Errorf("trailing import bytes")
	}
	return nil
}

func limits(r *bytes.Reader) (uint32, error) {
	flags, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	if flags > 1 {
		return 0, fmt.Errorf("shared/extended limits are unsupported")
	}
	min, err := uint32LEB(r)
	if err != nil {
		return 0, err
	}
	if flags == 1 {
		max, e := uint32LEB(r)
		if e != nil {
			return 0, e
		}
		if max < min {
			return 0, fmt.Errorf("maximum below minimum")
		}
	}
	return min, nil
}

func packData(payload []byte, memoryBytes uint64) ([]byte, error) {
	r := bytes.NewReader(payload)
	n, err := uint32LEB(r)
	if err != nil {
		return nil, err
	}
	type segment struct {
		offset uint32
		data   []byte
	}
	var segments []segment
	for i := uint32(0); i < n; i++ {
		flag, e := uint32LEB(r)
		if e != nil {
			return nil, e
		}
		if flag != 0 {
			return nil, fmt.Errorf("only active memory-zero data segments are supported")
		}
		op, e := r.ReadByte()
		if e != nil || op != 0x41 {
			return nil, fmt.Errorf("data offset must be i32.const")
		}
		// For nonnegative i32 offsets, unsigned decoding has the same value.
		// Reject the signed encodings whose last payload sign bit is set.
		before := len(payload) - r.Len()
		offset, e := uint32LEB(r)
		if e != nil {
			return nil, e
		}
		after := len(payload) - r.Len()
		if after <= before || payload[after-1]&0x40 != 0 || offset > 0x7fffffff {
			return nil, fmt.Errorf("negative/overflowed data offset")
		}
		op, e = r.ReadByte()
		if e != nil || op != 0x0b {
			return nil, fmt.Errorf("invalid offset expression")
		}
		data, e := vector(r)
		if e != nil {
			return nil, e
		}
		newEnd := uint64(offset) + uint64(len(data))
		if newEnd > memoryBytes {
			return nil, fmt.Errorf("data exceeds initial memory")
		}
		// Empty segments still require a valid address, but initialize no bytes.
		if len(data) != 0 {
			segments = append(segments, segment{offset, data})
		}
	}
	if r.Len() != 0 {
		return nil, fmt.Errorf("trailing data bytes")
	}
	if len(segments) == 0 {
		return payload, nil
	}
	// Go 1.26 can emit disjoint ranges out of address order. Their writes
	// commute; normalize only our private segment list, never the input bytes.
	// True overlaps remain unsupported: sorting must not change last-write wins.
	sort.Slice(segments, func(i, j int) bool { return segments[i].offset < segments[j].offset })
	first := segments[0].offset
	end := uint64(first)
	var merged []byte
	for _, segment := range segments {
		offset := uint64(segment.offset)
		newEnd := offset + uint64(len(segment.data))
		if offset < end {
			return nil, fmt.Errorf("overlapping data segments")
		}
		if newEnd-uint64(first) > 256<<20 {
			return nil, fmt.Errorf("packed span exceeds 256 MiB safety bound")
		}
		merged = append(merged, make([]byte, offset-end)...)
		merged = append(merged, segment.data...)
		end = newEnd
	}
	out := []byte{1, 0, 0x41}
	out = appendI32(out, first)
	out = append(out, 0x0b)
	out = appendU32(out, uint32(len(merged)))
	return append(out, merged...), nil
}

func pack(wasm []byte) ([]byte, error) {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte{0, 'a', 's', 'm'}) || binary.LittleEndian.Uint32(wasm[4:8]) != 1 {
		return nil, fmt.Errorf("not a WASM v1 module")
	}
	r := bytes.NewReader(wasm[8:])
	out := append([]byte(nil), wasm[:8]...)
	var memoryBytes uint64
	seenMemory, seenData := false, false
	for r.Len() > 0 {
		start := len(wasm) - r.Len()
		id, _ := r.ReadByte()
		payload, err := vector(r)
		if err != nil {
			return nil, err
		}
		switch id {
		case 2:
			if err := checkImports(payload); err != nil {
				return nil, err
			}
		case 5:
			if seenMemory {
				return nil, fmt.Errorf("duplicate memory section")
			}
			m := bytes.NewReader(payload)
			n, e := uint32LEB(m)
			if e != nil || n != 1 {
				return nil, fmt.Errorf("exactly one local memory is required")
			}
			min, e := limits(m)
			if e != nil {
				return nil, e
			}
			if m.Len() != 0 || min > 65536 {
				return nil, fmt.Errorf("invalid memory section")
			}
			memoryBytes, seenMemory = uint64(min)*65536, true
		case 12:
			// A data-count section permits instructions referring to segment
			// indices. Never rewrite those modules, even with active segments.
			return nil, fmt.Errorf("data-count/segment-index instructions are unsupported")
		case 11:
			if !seenMemory || seenData {
				return nil, fmt.Errorf("data needs one preceding local memory")
			}
			packed, e := packData(payload, memoryBytes)
			if e != nil {
				return nil, e
			}
			out = append(out, id)
			out = appendU32(out, uint32(len(packed)))
			out = append(out, packed...)
			seenData = true
			continue
		}
		out = append(out, wasm[start:len(wasm)-r.Len()]...)
	}
	return out, nil
}

func main() {
	input := flag.String("input", "", "validated input WASM")
	output := flag.String("output", "", "output WASM (may equal input; replaced atomically)")
	flag.Parse()
	if *input == "" || *output == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*input, *output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(input, output string) error {
	b, err := os.ReadFile(input)
	if err != nil {
		return err
	}
	packed, err := pack(b)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".wasm-pack-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(packed); err != nil {
		f.Close()
		return err
	}
	if err = f.Chmod(0644); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), output)
}
