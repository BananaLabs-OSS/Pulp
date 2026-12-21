//go:build linux

package memorymetrics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wantCounter(t *testing.T, p *uint64, want uint64) {
	t.Helper()
	if p == nil || *p != want {
		t.Fatalf("got %v want %d", p, want)
	}
}
func TestCounterParsers(t *testing.T) {
	for _, s := range []string{"", "max", "-1", "+1", "1 2", "18446744073709551616", "1e3"} {
		if parseCounter([]byte(s)) != nil {
			t.Fatalf("accepted %q", s)
		}
	}
	wantCounter(t, parseCounter([]byte("0\n")), 0)
	wantCounter(t, parseCounter([]byte("18446744073709551615")), ^uint64(0))
	wantCounter(t, parseRSS([]byte("Name:\tignored\nVmRSS:\t0 kB\n")), 0)
	wantCounter(t, parseRSS([]byte("VmRSS: 12 kB\n")), 12288)
	for _, s := range []string{"VmRSS: 1 MB", "VmRSS: -1 kB", "VmRSS: 18014398509481984 kB", "VmRSS: 0 kB\nVmRSS: 1 kB"} {
		if parseRSS([]byte(s)) != nil {
			t.Fatalf("accepted RSS %q", s)
		}
	}
}
func TestMembershipMountResolution(t *testing.T) {
	tests := []struct {
		name, membership, mounts, want string
		v2                             bool
	}{
		{"v2nested", "0::/tenant/worker", "1 0 0:1 / /sys/fs/cgroup rw - cgroup2 cgroup rw", "/sys/fs/cgroup/tenant/worker", true},
		{"namespacedroot", "0::/", "1 0 0:1 / /sys/fs/cgroup rw - cgroup2 cgroup rw", "/sys/fs/cgroup", true},
		{"submount", "0::/tenant/worker", "1 0 0:1 /tenant /private/cgroup rw - cgroup2 cgroup rw", "/private/cgroup/worker", true},
		{"mostspecific", "0::/tenant/worker", "1 0 0:1 / /cg rw - cgroup2 cgroup rw\n2 0 0:2 /tenant /specific rw - cgroup2 cgroup rw", "/specific/worker", true},
		{"legacy", "5:cpu,cpuacct:/wrong\n8:memory:/x", "1 0 0:1 / /cg/memory rw - cgroup cgroup rw,memory", "/cg/memory/x", false},
		{"escapedmount", "0::/x", "1 0 0:1 / /some\\040mount rw - cgroup2 cgroup rw", "/some mount/x", true},
		{"outside", "0::/tenant2", "1 0 0:1 /tenant /cg rw - cgroup2 cgroup rw", "", false},
		{"traversal", "0::/../escape", "1 0 0:1 / /cg rw - cgroup2 cgroup rw", "", false},
		{"relative", "0::relative", "1 0 0:1 / /cg rw - cgroup2 cgroup rw", "", false},
		{"malformed", "invalid", "bad", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, v2 := resolveMemoryCgroup([]byte(tt.membership), []byte(tt.mounts))
			if got != tt.want || v2 != tt.v2 {
				t.Fatalf("got %q,%v want %q,%v", got, v2, tt.want, tt.v2)
			}
		})
	}
}
func TestCaptureLinuxUsesActualMembershipAndPreservesUnavailable(t *testing.T) {
	files := map[string]string{"/proc/self/status": "VmRSS: 4 kB", "/proc/self/cgroup": "0::/nested/process", "/proc/self/mountinfo": "1 0 0:1 /nested /cg rw - cgroup2 cgroup rw", "/cg/process/memory.current": "0", "/cg/process/memory.peak": "12", "/cg/process/memory.max": "max", "/cg/process/memory.stat": "anon 0\nfile 3\nunknown 999"}
	var paths []string
	reader := func(p string, limit int) ([]byte, error) {
		paths = append(paths, p)
		if limit <= 0 || limit > metadataLimit {
			t.Fatal("unbounded read")
		}
		v, ok := files[p]
		if !ok {
			return nil, errors.New("unavailable")
		}
		return []byte(v), nil
	}
	var s Snapshot
	captureLinuxMemory(&s, reader)
	wantCounter(t, s.ProcessRSSBytes, 4096)
	wantCounter(t, s.CgroupCurrentBytes, 0)
	wantCounter(t, s.CgroupPeakBytes, 12)
	wantCounter(t, s.CgroupAnonBytes, 0)
	wantCounter(t, s.CgroupFileBytes, 3)
	if s.CgroupMaxBytes != nil {
		t.Fatal("unlimited must be null")
	}
	for _, p := range paths {
		if strings.HasPrefix(p, "/cg/") && !strings.HasPrefix(p, "/cg/process/") {
			t.Fatal("read wrong cgroup", p)
		}
	}
	delete(files, "/proc/self/cgroup")
	s = Snapshot{}
	captureLinuxMemory(&s, reader)
	if s.CgroupCurrentBytes != nil {
		t.Fatal("invented missing value")
	}
}
func TestLegacyCountersAndUnlimitedLimit(t *testing.T) {
	files := map[string]string{"/proc/self/cgroup": "5:memory:/worker", "/proc/self/mountinfo": "1 0 0:1 / /cg rw - cgroup memory rw,memory", "/cg/worker/memory.usage_in_bytes": "1", "/cg/worker/memory.max_usage_in_bytes": "2", "/cg/worker/memory.limit_in_bytes": "9223372036854771712", "/cg/worker/memory.stat": "rss 3\ncache 4\ntotal_rss 5\ntotal_cache 6"}
	var s Snapshot
	captureLinuxMemory(&s, func(p string, _ int) ([]byte, error) {
		v, ok := files[p]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	})
	wantCounter(t, s.CgroupCurrentBytes, 1)
	wantCounter(t, s.CgroupPeakBytes, 2)
	wantCounter(t, s.CgroupAnonBytes, 5)
	wantCounter(t, s.CgroupFileBytes, 6)
	if s.CgroupMaxBytes != nil {
		t.Fatal("legacy unlimited")
	}
	if s.ProcessRSSBytes != nil {
		t.Fatal("unavailable RSS")
	}
}
func TestBoundedMetadataRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "metadata")
	if e := os.WriteFile(p, []byte("12345"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := readMetadata(p, 4); e == nil {
		t.Fatal("oversize accepted")
	}
	b, e := readMetadata(p, 5)
	if e != nil || string(b) != "12345" {
		t.Fatal(string(b), e)
	}
}
func TestStatMalformedAndDuplicateDoNotBecomeZero(t *testing.T) {
	m := parseStat([]byte("anon 1\nanon invalid extra\nfile 0\ntotal_rss 1\ntotal_rss 2\ncache 18446744073709551616"))
	if m["anon"] != nil || m["cache"] != nil || m["total_rss"] != nil {
		t.Fatal(m)
	}
	wantCounter(t, m["file"], 0)
}
