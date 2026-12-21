package perf_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/host"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"github.com/BananaLabs-OSS/Pulp/perf"
	"github.com/tetratelabs/wazero"
)

func replaceFixtureBody(t *testing.T, wasm []byte, index int, body []byte) []byte {
	t.Helper()
	out := append([]byte(nil), wasm[:8]...)
	appendSize := func(b []byte, n uint64) []byte {
		var scratch [10]byte
		k := binary.PutUvarint(scratch[:], n)
		return append(b, scratch[:k]...)
	}
	for offset := 8; offset < len(wasm); {
		id := wasm[offset]
		offset++
		size, n := binary.Uvarint(wasm[offset:])
		if n <= 0 || size > uint64(len(wasm)) {
			t.Fatal("bad fixture section")
		}
		offset += n
		payload := wasm[offset : offset+int(size)]
		offset += int(size)
		if id == 10 {
			count, n := binary.Uvarint(payload)
			pos := n
			rewritten := appendSize(nil, count)
			for i := 0; i < int(count); i++ {
				size, n := binary.Uvarint(payload[pos:])
				pos += n
				function := payload[pos : pos+int(size)]
				pos += int(size)
				if i == index {
					function = body
				}
				rewritten = appendSize(rewritten, uint64(len(function)))
				rewritten = append(rewritten, function...)
			}
			payload = rewritten
		}
		out = append(out, id)
		out = appendSize(out, uint64(len(payload)))
		out = append(out, payload...)
	}
	return out
}
func TestAllocatorHandlesPreserveMissingNullTrapAndCloseSemantics(t *testing.T) {
	base, e := perf.SyntheticModule(0, 64)
	if e != nil {
		t.Fatal(e)
	}
	tests := []struct {
		name string
		wasm []byte
		want string
	}{
		{"missing_alloc", bytes.Replace(base, []byte("pulp_alloc"), []byte("xxxx_alloc"), 1), "does not export pulp_alloc"},
		{"alloc_null", replaceFixtureBody(t, base, 4, []byte{0, 0x41, 0, 0x0b}), "pulp_alloc returned null"},
		{"alloc_trap", replaceFixtureBody(t, base, 4, []byte{0, 0, 0x0b}), "pulp_alloc trap"},
		{"missing_free", bytes.Replace(base, []byte("pulp_free"), []byte("xxxx_free"), 1), ""},
		{"free_trap", replaceFixtureBody(t, base, 5, []byte{0, 0, 0x0b}), ""},
		{"ordinary", base, ""},
	}
	for _, cached := range []bool{false, true} {
		for _, tt := range tests {
			mode := "isolated"
			if cached {
				mode = "cached"
			}
			t.Run(mode+"/"+tt.name, func(t *testing.T) {
				ctx := context.Background()
				path := filepath.Join(t.TempDir(), "fixture.wasm")
				if e := os.WriteFile(path, tt.wasm, 0600); e != nil {
					t.Fatal(e)
				}
				logger := slog.New(slog.NewTextHandler(io.Discard, nil))
				spec := &manifest.CellSpec{Name: "fixture", WASMPath: path}
				limits := &host.Limits{DisableHostEnvironment: true, Interruptible: true}
				var c *host.Cell
				var e error
				if cached {
					runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCloseOnContextDone(true))
					defer runtime.Close(ctx)
					cache := host.NewModuleCache()
					defer cache.Close(ctx)
					scope, err := cache.NewScope(runtime, host.ModuleRuntimeConfig{Fingerprint: "alloc-compat"})
					if err != nil {
						t.Fatal(err)
					}
					c, e = host.LoadScopedCached(ctx, spec, nil, limits, logger, fixtureScope(t, "alloc"), scope)
				} else {
					c, e = host.LoadScoped(ctx, spec, nil, limits, logger, fixtureScope(t, "alloc"))
				}
				if e != nil {
					t.Fatal(e)
				}
				defer c.Close(ctx)
				if e = c.Init(ctx, nil); e != nil {
					t.Fatal(e)
				}
				for i := 0; i < 3; i++ {
					got, e := c.Call(ctx, "perf.echo", []byte("test"))
					if tt.want != "" {
						if e == nil || !strings.Contains(e.Error(), tt.want) {
							t.Fatalf("got %v want %s", e, tt.want)
						}
					} else if e != nil || string(got) != "test" {
						t.Fatalf("echo=%q err=%v", got, e)
					}
				}
				if tt.name == "ordinary" {
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					if _, err := c.Call(cancelled, "perf.echo", []byte("test")); err == nil {
						t.Fatal("cancelled call succeeded")
					}
					if _, err := c.Call(ctx, "perf.echo", []byte("test")); err == nil {
						t.Fatal("closed module reused cached allocator handle")
					}
				}
				if e = c.Close(ctx); e != nil {
					t.Fatal(e)
				}
				if _, e = c.Call(ctx, "perf.echo", []byte("test")); e == nil {
					t.Fatal("closed cell accepted call")
				}
				if e = c.Close(ctx); e != nil {
					t.Fatal("close not idempotent", e)
				}
			})
		}
	}
}
