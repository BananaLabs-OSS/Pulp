package run

import (
	"fmt"
	"strconv"
)

// applicationInitParallelism preserves unbounded initialization by default.
// Constrained hosts can bound simultaneous compilation and guest allocation
// without changing dependency order or runtime request concurrency.
func applicationInitParallelism(value string) (int, error) {
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("PULP_INIT_PARALLELISM must be a non-negative integer")
	}
	return n, nil
}
