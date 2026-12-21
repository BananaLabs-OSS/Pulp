package host

import (
	"context"
	"crypto/sha256"
	"os"
	"runtime"
	"runtime/metrics"
	"testing"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// Only whitelisted boolean/runtime counters are logged; no inherited environment
// or host configuration values are dumped. This runs outside timed child loops.
func benchmarkModuleCacheEnvironment(b *testing.B) {
	samples := []metrics.Sample{{Name: "/gc/gogc:percent"}, {Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
		b.Logf("runtime_environment: PULP_LINEAR_MEMORY_MMAP=%t GOMAXPROCS=%d native_gc_metrics=unavailable", os.Getenv("PULP_LINEAR_MEMORY_MMAP") == "true", runtime.GOMAXPROCS(0))
		return
	}
	b.Logf("runtime_environment: PULP_LINEAR_MEMORY_MMAP=%t GOMAXPROCS=%d GOGC_percent=%d GOMEMLIMIT_bytes=%d", os.Getenv("PULP_LINEAR_MEMORY_MMAP") == "true", runtime.GOMAXPROCS(0), samples[0].Value.Uint64(), samples[1].Value.Uint64())
}

// These benchmarks use only counterWASM from modulecache_test.go. A custom
// section changes byte hashing/decoding cost without adding guest work, imports,
// memory, application fixtures, secrets, files, or a disk compilation cache.
func benchmarkModuleCacheBlob(customBytes int) []byte {
	blob := append([]byte(nil), counterWASM...)
	if customBytes == 0 {
		return blob
	}
	payload := make([]byte, customBytes+2)
	payload[0], payload[1] = 1, 'p' // One-byte custom-section name, then inert padding.
	blob = append(blob, 0)
	n := len(payload)
	for n >= 128 {
		blob = append(blob, byte(n&127)|128)
		n >>= 7
	}
	blob = append(blob, byte(n))
	return append(blob, payload...)
}

func benchmarkModuleCacheScope(b *testing.B, runtime wazero.Runtime, cache *ModuleCache, fingerprint string, blob []byte) *ModuleCacheScope {
	b.Helper()
	scope, err := cache.NewScope(runtime, ModuleRuntimeConfig{Fingerprint: fingerprint})
	if err != nil {
		b.Fatal(err)
	}
	lease, err := scope.Acquire(context.Background(), blob)
	if err != nil {
		b.Fatal(err)
	}
	if err = lease.Close(context.Background()); err != nil {
		b.Fatal(err)
	}
	return scope
}

func benchmarkModuleCachePrivateCounter(b *testing.B, ctx context.Context, module api.Module) {
	b.Helper()
	value, err := module.ExportedFunction("inc").Call(ctx)
	if err != nil || len(value) != 1 || value[0] != 1 {
		b.Fatalf("fresh private global: %v, %v", value, err)
	}
}

func BenchmarkModuleCacheAcquire(b *testing.B) {
	benchmarkModuleCacheEnvironment(b)
	for _, fixture := range []struct {
		name string
		size int
	}{{"Counter", 0}, {"CustomSection1MiB", 1 << 20}} {
		blob := benchmarkModuleCacheBlob(fixture.size)
		b.Run(fixture.name+"/DigestOnly", func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(blob)))
			var digest [sha256.Size]byte
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				digest = sha256.Sum256(blob)
			}
			b.StopTimer()
			if digest == ([sha256.Size]byte{}) {
				b.Fatal("missing digest")
			}
		})
		b.Run(fixture.name+"/WarmLease", func(b *testing.B) {
			ctx := context.Background()
			runtime := wazero.NewRuntime(ctx)
			defer runtime.Close(ctx)
			cache := NewModuleCache()
			defer cache.Close(ctx)
			scope := benchmarkModuleCacheScope(b, runtime, cache, "compiler;private-imports-a", blob)
			b.ReportAllocs()
			b.SetBytes(int64(len(blob)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				lease, err := scope.Acquire(ctx, blob)
				if err != nil {
					b.Fatal(err)
				}
				if err = lease.Close(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if stats := cache.Stats(); stats.Compilations != 1 || stats.Entries != 1 {
				b.Fatalf("warm cache: %+v", stats)
			}
		})
	}
	b.Run("Counter/ParallelWarmLease", func(b *testing.B) {
		ctx := context.Background()
		runtime := wazero.NewRuntime(ctx)
		defer runtime.Close(ctx)
		cache := NewModuleCache()
		defer cache.Close(ctx)
		scope := benchmarkModuleCacheScope(b, runtime, cache, "parallel-private-imports", counterWASM)
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				lease, err := scope.Acquire(ctx, counterWASM)
				if err != nil {
					b.Error(err)
					return
				}
				if err = lease.Close(ctx); err != nil {
					b.Error(err)
					return
				}
			}
		})
		b.StopTimer()
		if stats := cache.Stats(); stats.Compilations != 1 {
			b.Fatalf("warm parallel cache: %+v", stats)
		}
	})
}

func BenchmarkModuleCacheIsolation(b *testing.B) {
	benchmarkModuleCacheEnvironment(b)
	for _, differentConfig := range []bool{false, true} {
		label := "DistinctScopesSameConfig"
		if differentConfig {
			label = "DistinctRuntimesIncompatibleConfig"
		}
		b.Run(label, func(b *testing.B) {
			ctx := context.Background()
			first := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(1))
			defer first.Close(ctx)
			second := first
			fingerprint := "compiler;memory-pages=1;imports-a"
			if differentConfig {
				second = wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithMemoryLimitPages(2))
				defer second.Close(ctx)
				fingerprint = "compiler;memory-pages=2;imports-b"
			}
			cache := NewModuleCache()
			defer cache.Close(ctx)
			scopes := []*ModuleCacheScope{benchmarkModuleCacheScope(b, first, cache, "compiler;memory-pages=1;imports-a", counterWASM), benchmarkModuleCacheScope(b, second, cache, fingerprint, counterWASM)}
			a, err := scopes[0].Acquire(ctx, counterWASM)
			if err != nil {
				b.Fatal(err)
			}
			z, err := scopes[1].Acquire(ctx, counterWASM)
			if err != nil {
				b.Fatal(err)
			}
			if a.entry == z.entry {
				b.Fatal("isolated scopes shared a compiled entry")
			}
			if err = a.Close(ctx); err != nil {
				b.Fatal(err)
			}
			if err = z.Close(ctx); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				lease, err := scopes[i%2].Acquire(ctx, counterWASM)
				if err != nil {
					b.Fatal(err)
				}
				if err = lease.Close(ctx); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			if stats := cache.Stats(); stats.Compilations != 2 || stats.Entries != 2 {
				b.Fatalf("scope isolation: %+v", stats)
			}
		})
	}
}

func BenchmarkModuleCacheInstantiate(b *testing.B) {
	benchmarkModuleCacheEnvironment(b)
	ctx := context.Background()
	b.Run("LeasedReuse", func(b *testing.B) {
		runtime := wazero.NewRuntime(ctx)
		defer runtime.Close(ctx)
		cache := NewModuleCache()
		defer cache.Close(ctx)
		scope := benchmarkModuleCacheScope(b, runtime, cache, "compiler;private-imports", counterWASM)
		config := wazero.NewModuleConfig().WithName("")
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			lease, err := scope.Acquire(ctx, counterWASM)
			if err != nil {
				b.Fatal(err)
			}
			instance, err := lease.Instantiate(ctx, config)
			if err != nil {
				b.Fatal(err)
			}
			benchmarkModuleCachePrivateCounter(b, ctx, instance.Module())
			if err = instance.Close(ctx); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		if stats := cache.Stats(); stats.Compilations != 1 {
			b.Fatalf("reuse compilation: %+v", stats)
		}
	})
	b.Run("SameRuntimeUncachedCompile", func(b *testing.B) {
		runtime := wazero.NewRuntime(ctx)
		defer runtime.Close(ctx)
		config := wazero.NewModuleConfig().WithName("")
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			compiled, err := runtime.CompileModule(ctx, counterWASM)
			if err != nil {
				b.Fatal(err)
			}
			instance, err := runtime.InstantiateModule(withGuestMemoryAllocator(ctx), compiled, config)
			if err != nil {
				b.Fatal(err)
			}
			benchmarkModuleCachePrivateCounter(b, ctx, instance)
			if err = instance.Close(ctx); err != nil {
				b.Fatal(err)
			}
			if err = compiled.Close(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("PrivateRuntimeUncachedCompile", func(b *testing.B) {
		config := wazero.NewModuleConfig().WithName("")
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			runtime := wazero.NewRuntime(ctx)
			compiled, err := runtime.CompileModule(ctx, counterWASM)
			if err != nil {
				b.Fatal(err)
			}
			instance, err := runtime.InstantiateModule(withGuestMemoryAllocator(ctx), compiled, config)
			if err != nil {
				b.Fatal(err)
			}
			benchmarkModuleCachePrivateCounter(b, ctx, instance)
			if err = instance.Close(ctx); err != nil {
				b.Fatal(err)
			}
			if err = compiled.Close(ctx); err != nil {
				b.Fatal(err)
			}
			if err = runtime.Close(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
}
