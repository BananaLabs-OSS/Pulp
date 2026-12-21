package perf

import (
	"github.com/BananaLabs-OSS/Pulp/internal/memorymetrics"
	"testing"
)

func TestOSMemoryAdapterPreservesAvailabilityAndAllFields(t *testing.T) {
	zero, value := uint64(0), uint64(123)
	var s MemorySnapshot
	applyOSMemory(&s, memorymetrics.Snapshot{ProcessRSSBytes: &zero, CgroupCurrentBytes: &value, CgroupPeakBytes: &value, CgroupMaxBytes: nil, CgroupAnonBytes: &zero, CgroupFileBytes: &value})
	if s.ProcessRSSBytes != &zero || s.CgroupCurrentBytes != &value || s.CgroupPeakBytes != &value || s.CgroupMaxBytes != nil || s.CgroupAnonBytes != &zero || s.CgroupFileBytes != &value {
		t.Fatal("OS observation mapping changed")
	}
	applyOSMemory(&s, memorymetrics.Snapshot{})
	if s.ProcessRSSBytes != nil || s.CgroupCurrentBytes != nil || s.CgroupPeakBytes != nil || s.CgroupMaxBytes != nil || s.CgroupAnonBytes != nil || s.CgroupFileBytes != nil {
		t.Fatal("stale observation retained")
	}
}
