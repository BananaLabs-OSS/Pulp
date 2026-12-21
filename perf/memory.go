// Package perf provides opt-in, numeric-only runtime performance observations.
package perf

import (
	"runtime"
	"time"
)

// MemorySnapshot separates overlapping scopes; its fields must not be summed.
// Go counters cover this Go process. RSS covers resident process pages. Cgroup
// counters cover the process's actual memory cgroup (including other members,
// descendants and charged file cache). Nil OS counters serialize as null and
// mean unavailable or unlimited; a non-nil zero is a valid observation.
// The cgroup maximum is the current group's configured limit, not the effective
// minimum of all ancestor limits. On cgroup v1, anon/file use total_rss and
// total_cache (or their local counterparts), whose kernel accounting differs
// from cgroup v2 anon/file. CaptureMemory is sequential, not an atomic sample.
type MemorySnapshot struct {
	Timestamp           time.Time `json:"timestamp"`
	GoHeapAllocBytes    uint64    `json:"go_heap_alloc_bytes"`
	GoHeapSysBytes      uint64    `json:"go_heap_sys_bytes"`
	GoSysBytes          uint64    `json:"go_sys_bytes"`
	GoHeapReleasedBytes uint64    `json:"go_heap_released_bytes"`
	GCCycles            uint64    `json:"gc_cycles"`
	GCPauseTotalNs      uint64    `json:"gc_pause_total_ns"`
	ProcessRSSBytes     *uint64   `json:"process_rss_bytes"`
	CgroupCurrentBytes  *uint64   `json:"cgroup_current_bytes"`
	CgroupPeakBytes     *uint64   `json:"cgroup_peak_bytes"`
	CgroupMaxBytes      *uint64   `json:"cgroup_max_bytes"`
	CgroupAnonBytes     *uint64   `json:"cgroup_anon_bytes"`
	CgroupFileBytes     *uint64   `json:"cgroup_file_bytes"`
}

// CaptureMemory reads Go runtime counters and bounded, fixed OS metadata only.
// It never reads environment values, application data or heap profiles.
func CaptureMemory() MemorySnapshot {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s := MemorySnapshot{Timestamp: time.Now().UTC(), GoHeapAllocBytes: m.HeapAlloc, GoHeapSysBytes: m.HeapSys, GoSysBytes: m.Sys, GoHeapReleasedBytes: m.HeapReleased, GCCycles: uint64(m.NumGC), GCPauseTotalNs: m.PauseTotalNs}
	captureOSMemory(&s)
	return s
}
