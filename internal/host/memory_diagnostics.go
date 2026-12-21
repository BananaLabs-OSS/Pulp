package host

import (
	"log/slog"
	"os"
	"runtime"

	"github.com/BananaLabs-OSS/Pulp/internal/memorymetrics"
)

// memoryDiagnostic reports numeric counters and availability flags. It never inspects
// guest memory, configuration, capability arguments, or environment values.
// It is opt-in because startup normally needs only lifecycle messages.
func memoryDiagnostic(logger *slog.Logger, cell, stage string, guestBytes uint32) {
	if os.Getenv("PULP_MEMORY_DIAGNOSTICS") != "true" {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	osMemory := memorymetrics.Capture()
	logger.Info("pulp memory diagnostic", "cell", cell, "stage", stage,
		"guest_memory_bytes", guestBytes,
		"heap_alloc_bytes", stats.HeapAlloc,
		"heap_sys_bytes", stats.HeapSys,
		"heap_released_bytes", stats.HeapReleased,
		"go_sys_bytes", stats.Sys,
		"gc_cycles", stats.NumGC,
		"rss_bytes", counterOrZero(osMemory.ProcessRSSBytes),
		"cgroup_memory_bytes", counterOrZero(osMemory.CgroupCurrentBytes),
		"cgroup_peak_bytes", counterOrZero(osMemory.CgroupPeakBytes),
		"rss_available", osMemory.ProcessRSSBytes != nil,
		"cgroup_memory_available", osMemory.CgroupCurrentBytes != nil,
		"cgroup_peak_available", osMemory.CgroupPeakBytes != nil,
		"cgroup_anon_bytes", counterOrZero(osMemory.CgroupAnonBytes),
		"cgroup_file_bytes", counterOrZero(osMemory.CgroupFileBytes),
		"cgroup_max_bytes", counterOrZero(osMemory.CgroupMaxBytes),
		"cgroup_anon_available", osMemory.CgroupAnonBytes != nil,
		"cgroup_file_available", osMemory.CgroupFileBytes != nil,
		"cgroup_max_available", osMemory.CgroupMaxBytes != nil)
}

// Legacy numeric fields retain zero on missing counters; availability flags
// distinguish unavailable/unlimited values from an observed zero.
func counterOrZero(p *uint64) uint64 {
	if p == nil {
		return 0
	}
	return *p
}
