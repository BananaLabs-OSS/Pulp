//go:build linux && (amd64 || arm64)

package host

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"syscall"

	"github.com/tetratelabs/wazero/experimental"
)

// withGuestMemoryAllocator keeps the default allocator unless explicitly
// selected by the host operator. Each instance owns its own reservation;
// compiled-module caching never shares writable guest memory.
func withGuestMemoryAllocator(ctx context.Context) context.Context {
	if os.Getenv("PULP_LINEAR_MEMORY_MMAP") != "true" {
		return ctx
	}
	return experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(allocateGuestMemory))
}

func allocateGuestMemory(_ uint64, maximum uint64) experimental.LinearMemory {
	if maximum == 0 {
		return &heapGuestMemory{buffer: []byte{}}
	}
	// Wazero validates wasm32 limits before invoking this hook. Reserve address
	// space, not resident pages: the kernel supplies zero pages on first touch.
	// Growth then changes slice bounds without copying the existing guest heap.
	buffer, err := syscall.Mmap(-1, 0, int(maximum), syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		// The allocator hook cannot return an error. A fixed-address heap buffer
		// preserves both ordinary and shared-memory semantics if mmap fails.
		// This fallback can commit the full maximum, so report it explicitly.
		slog.Warn("guest virtual memory reservation unavailable; using heap", "maximum_bytes", maximum, "error", err)
		return &heapGuestMemory{buffer: make([]byte, int(maximum))}
	}
	return &mappedGuestMemory{buffer: buffer}
}

type mappedGuestMemory struct {
	mu     sync.Mutex
	buffer []byte
	closed bool
}

func (m *mappedGuestMemory) Reallocate(size uint64) []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || size > uint64(len(m.buffer)) {
		return nil
	}
	// Do not expose spare capacity beyond the current guest-visible length.
	return m.buffer[:int(size):int(size)]
}

func (m *mappedGuestMemory) Free() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.closed {
		if err := syscall.Munmap(m.buffer); err != nil {
			slog.Error("guest virtual memory release failed", "error", err)
		}
		m.buffer = nil
		m.closed = true
	}
}

type heapGuestMemory struct {
	buffer []byte
	closed bool
}

func (m *heapGuestMemory) Reallocate(size uint64) []byte {
	if m.closed || size > uint64(len(m.buffer)) {
		return nil
	}
	// A fixed backing address also preserves shared-memory semantics.
	return m.buffer[:int(size):int(size)]
}

func (m *heapGuestMemory) Free() { m.buffer, m.closed = nil, true }
