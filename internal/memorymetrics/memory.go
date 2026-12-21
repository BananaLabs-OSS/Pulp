// Package memorymetrics reads bounded numeric OS memory metadata only.
package memorymetrics

// Snapshot contains overlapping OS counters; these must not be summed. Nil
// means unavailable (or unlimited for Max), while a non-nil zero is observed.
// Cgroup counters include other members and file cache. Peak is historical;
// Max is the local group limit, not the minimum of all ancestors.
type Snapshot struct {
	ProcessRSSBytes    *uint64
	CgroupCurrentBytes *uint64
	CgroupPeakBytes    *uint64
	CgroupMaxBytes     *uint64
	CgroupAnonBytes    *uint64
	CgroupFileBytes    *uint64
}

// Capture reads fixed process metadata and its resolved memory-cgroup counters.
// Reads are bounded and sequential, not an atomic sample. No paths or contents
// are returned; no application data or environment variables are inspected.
func Capture() Snapshot {
	var s Snapshot
	captureOSMemory(&s)
	return s
}
