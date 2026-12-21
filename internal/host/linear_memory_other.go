//go:build !linux || (!amd64 && !arm64)

package host

import "context"

// The optional demand-paged allocator is implemented for 64-bit Linux.
func withGuestMemoryAllocator(ctx context.Context) context.Context { return ctx }
