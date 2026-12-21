package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

func section(id byte, payload []byte) []byte {
	b := appendU32([]byte{id}, uint32(len(payload)))
	return append(b, payload...)
}

func tinyModule(data []byte) []byte {
	b := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	b = append(b, section(5, []byte{1, 0, 1})...)
	return append(b, section(11, data)...)
}

func TestRejectUnsafeDataLayouts(t *testing.T) {
	for name, module := range map[string][]byte{
		"passive":           tinyModule([]byte{1, 1, 1, 42}),
		"negative":          tinyModule([]byte{1, 0, 0x41, 0x7f, 0x0b, 1, 42}),
		"global offset":     tinyModule([]byte{1, 0, 0x23, 0, 0x0b, 1, 42}),
		"overlap":           tinyModule([]byte{2, 0, 0x41, 0, 0x0b, 2, 42, 43, 0, 0x41, 1, 0x0b, 1, 44}),
		"unordered overlap": tinyModule([]byte{2, 0, 0x41, 2, 0x0b, 2, 42, 43, 0, 0x41, 1, 0x0b, 2, 44, 45}),
		"truncated":         tinyModule([]byte{1, 0, 0x41, 0, 0x0b, 4, 42}),
		"data count":        append(tinyModule([]byte{0}), section(12, []byte{0})...),
		"imported memory":   append(tinyModule([]byte{0}), section(2, []byte{1, 1, 'm', 1, 'm', 2, 0, 1})...),
		"out of bounds":     tinyModule([]byte{1, 0, 0x41, 0x80, 0x80, 4, 0x0b, 1, 42}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pack(module); err == nil {
				t.Fatal("unsafe module accepted")
			}
		})
	}
}

func TestPackingUnorderedDisjointSegmentsAndEmptyNoOps(t *testing.T) {
	segment := func(offset uint32, data []byte) []byte {
		b := appendI32([]byte{0, 0x41}, offset)
		b = append(b, 0x0b)
		b = appendU32(b, uint32(len(data)))
		return append(b, data...)
	}
	for _, emptyOffset := range []uint32{0, 2, 65536} {
		payload := []byte{3}
		payload = append(payload, segment(4, []byte{42})...)
		payload = append(payload, segment(emptyOffset, nil)...)
		payload = append(payload, segment(1, []byte{43})...)
		original := tinyModule(payload)
		unchanged := append([]byte(nil), original...)
		packed, err := pack(original)
		if err != nil {
			t.Fatalf("empty offset %d: %v", emptyOffset, err)
		}
		want := tinyModule(append([]byte{1}, segment(1, []byte{43, 0, 0, 42})...))
		if !bytes.Equal(packed, want) {
			t.Fatalf("empty offset %d: normalized bytes differ", emptyOffset)
		}
		if !bytes.Equal(original, unchanged) {
			t.Fatal("input bytes changed while sorting segments")
		}
	}
	if _, err := pack(tinyModule(append([]byte{1}, segment(65537, nil)...))); err == nil {
		t.Fatal("empty segment beyond initial memory accepted")
	}
}

func TestPackingPreservesEveryInitialByteAndExecutableSection(t *testing.T) {
	dir := t.TempDir()
	source, artifact := filepath.Join(dir, "main.go"), filepath.Join(dir, "guest.wasm")
	if err := os.WriteFile(source, []byte(`package main
var phrase = "sparse initial memory must be preserved"
var state uint32 = 17
//go:wasmexport exercise
func exercise() uint32 {
 b := make([]byte, 2<<20)
 for i := range b { b[i] = phrase[i % len(phrase)] }
 for _, v := range b { state = state*31 + uint32(v) }
 return state
}
func main() {}
`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-trimpath", "-o", artifact, source)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	original, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := pack(original)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(original, packed) {
		t.Fatal("fixture was not repacked")
	}
	withoutData := func(b []byte) []byte {
		r := bytes.NewReader(b[8:])
		var out []byte
		for r.Len() > 0 {
			start := len(b) - r.Len()
			id, _ := r.ReadByte()
			if _, err := vector(r); err != nil {
				t.Fatal(err)
			}
			if id != 11 {
				out = append(out, b[start:len(b)-r.Len()]...)
			}
		}
		return out
	}
	if !bytes.Equal(withoutData(original), withoutData(packed)) {
		t.Fatal("non-data sections changed")
	}
	ctx := context.Background()
	var initial []byte
	var results []uint64
	for index, b := range [][]byte{original, packed} {
		r := wazero.NewRuntime(ctx)
		defer r.Close(ctx)
		wasi_snapshot_preview1.MustInstantiate(ctx, r)
		compiled, err := r.CompileModule(ctx, b)
		if err != nil {
			t.Fatalf("validate artifact %d: %v", index, err)
		}
		module, err := r.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions())
		if err != nil {
			t.Fatal(err)
		}
		memory, ok := module.Memory().Read(0, module.Memory().Size())
		if !ok {
			t.Fatal("memory read failed")
		}
		if index == 0 {
			initial = append([]byte(nil), memory...)
		} else if !bytes.Equal(initial, memory) {
			t.Fatal("initial memory changed")
		}
		if _, err := module.ExportedFunction("_initialize").Call(ctx); err != nil {
			t.Fatal(err)
		}
		for invocation := 0; invocation < 3; invocation++ {
			value, err := module.ExportedFunction("exercise").Call(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if index == 0 {
				results = append(results, value[0])
			} else if value[0] != results[invocation] {
				t.Fatalf("execution differs: %v vs %d", value, results[invocation])
			}
		}
	}
}

func TestFailedPackingDoesNotReplaceOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.wasm")
	original := []byte("not wasm")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(path, path); err == nil {
		t.Fatal("expected error")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, got) {
		t.Fatal("original changed on failure")
	}
}

func FuzzPack(f *testing.F) {
	f.Add(tinyModule([]byte{2, 0, 0x41, 0, 0x0b, 1, 42, 0, 0x41, 3, 0x0b, 1, 43}))
	f.Add([]byte("invalid"))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = pack(b) })
}
