package perf

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMemorySnapshotUnavailableIsNullAndZeroRemainsZero(t *testing.T) {
	zero := uint64(0)
	s := MemorySnapshot{ProcessRSSBytes: &zero}
	b, e := json.Marshal(s)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(string(b), `"process_rss_bytes":0`) || !strings.Contains(string(b), `"cgroup_current_bytes":null`) {
		t.Fatal(string(b))
	}
}
func TestCaptureMemoryGoCountersAndTimestamp(t *testing.T) {
	s := CaptureMemory()
	if s.Timestamp.IsZero() || s.GoSysBytes == 0 || s.GoHeapSysBytes == 0 {
		t.Fatalf("missing Go observations: %+v", s)
	}
}
