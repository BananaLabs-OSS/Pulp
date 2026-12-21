package perf

import "github.com/BananaLabs-OSS/Pulp/internal/memorymetrics"

func captureOSMemory(s *MemorySnapshot) { applyOSMemory(s, memorymetrics.Capture()) }
func applyOSMemory(s *MemorySnapshot, m memorymetrics.Snapshot) {
	s.ProcessRSSBytes = m.ProcessRSSBytes
	s.CgroupCurrentBytes = m.CgroupCurrentBytes
	s.CgroupPeakBytes = m.CgroupPeakBytes
	s.CgroupMaxBytes = m.CgroupMaxBytes
	s.CgroupAnonBytes = m.CgroupAnonBytes
	s.CgroupFileBytes = m.CgroupFileBytes
}
