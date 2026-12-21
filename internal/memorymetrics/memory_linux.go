//go:build linux

package memorymetrics

import (
	"io"
	"os"
	"path"
	"strconv"
	"strings"
)

const metadataLimit = 256 * 1024

type metadataReader func(string, int) ([]byte, error)

func readMetadata(name string, limit int) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, io.ErrShortBuffer
	}
	return b, nil
}
func captureOSMemory(s *Snapshot) { captureLinuxMemory(s, readMetadata) }
func captureLinuxMemory(s *Snapshot, read metadataReader) {
	if b, e := read("/proc/self/status", metadataLimit); e == nil {
		s.ProcessRSSBytes = parseRSS(b)
	}
	membership, e := read("/proc/self/cgroup", metadataLimit)
	if e != nil {
		return
	}
	mounts, e := read("/proc/self/mountinfo", metadataLimit)
	if e != nil {
		return
	}
	dir, v2 := resolveMemoryCgroup(membership, mounts)
	if dir == "" {
		return
	}
	scalar := func(name string) *uint64 {
		b, e := read(path.Join(dir, name), 4096)
		if e != nil {
			return nil
		}
		return parseCounter(b)
	}
	if v2 {
		s.CgroupCurrentBytes = scalar("memory.current")
		s.CgroupPeakBytes = scalar("memory.peak")
		s.CgroupMaxBytes = scalar("memory.max")
	} else {
		s.CgroupCurrentBytes = scalar("memory.usage_in_bytes")
		s.CgroupPeakBytes = scalar("memory.max_usage_in_bytes")
		s.CgroupMaxBytes = scalar("memory.limit_in_bytes")
		// Linux v1 encodes unlimited as a page-rounded LONG_MAX, not "max".
		if s.CgroupMaxBytes != nil && *s.CgroupMaxBytes >= 1<<60 {
			s.CgroupMaxBytes = nil
		}
	}
	if b, e := read(path.Join(dir, "memory.stat"), metadataLimit); e == nil {
		values := parseStat(b)
		if v2 {
			s.CgroupAnonBytes = values["anon"]
			s.CgroupFileBytes = values["file"]
		} else {
			s.CgroupAnonBytes = values["total_rss"]
			if _, present := values["total_rss"]; !present {
				s.CgroupAnonBytes = values["rss"]
			}
			s.CgroupFileBytes = values["total_cache"]
			if _, present := values["total_cache"]; !present {
				s.CgroupFileBytes = values["cache"]
			}
		}
	}
}
func parseCounter(b []byte) *uint64 {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return nil
		}
	}
	v, e := strconv.ParseUint(s, 10, 64)
	if e != nil {
		return nil
	}
	return &v
}
func parseRSS(b []byte) *uint64 {
	var result *uint64
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		if result != nil {
			return nil
		}
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" {
			return nil
		}
		n := parseCounter([]byte(f[1]))
		if n == nil || *n > ^uint64(0)/1024 {
			return nil
		}
		v := *n * 1024
		result = &v
	}
	return result
}
func parseStat(b []byte) map[string]*uint64 {
	out := map[string]*uint64{}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "anon", "file", "rss", "cache", "total_rss", "total_cache":
		default:
			continue
		}
		if seen[f[0]] {
			out[f[0]] = nil
			continue
		}
		seen[f[0]] = true
		if len(f) != 2 {
			out[f[0]] = nil
			continue
		}
		out[f[0]] = parseCounter([]byte(f[1]))
	}
	return out
}
func hasController(list, name string) bool {
	for _, s := range strings.Split(list, ",") {
		if s == name {
			return true
		}
	}
	return false
}
func cleanAbsolute(s string) bool {
	return strings.HasPrefix(s, "/") && path.Clean(s) == s && !strings.ContainsAny(s, "\x00\r\n")
}
func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// resolveMemoryCgroup maps actual process membership through mount roots. It
// handles nested/non-root mounts and never guesses a cgroup from its host root.
func resolveMemoryCgroup(membership, mounts []byte) (string, bool) {
	var unified, legacy string
	for _, line := range strings.Split(string(membership), "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 || !cleanAbsolute(f[2]) {
			continue
		}
		if f[0] == "0" && f[1] == "" {
			unified = f[2]
		} else if hasController(f[1], "memory") {
			legacy = f[2]
		}
	}
	for _, v2 := range []bool{true, false} {
		member := legacy
		if v2 {
			member = unified
		}
		if member == "" {
			continue
		}
		best, bestRoot := "", -1
		for _, line := range strings.Split(string(mounts), "\n") {
			halves := strings.SplitN(line, " - ", 2)
			if len(halves) != 2 {
				continue
			}
			a, b := strings.Fields(halves[0]), strings.Fields(halves[1])
			if len(a) < 6 || len(b) < 3 {
				continue
			}
			if (v2 && b[0] != "cgroup2") || (!v2 && (b[0] != "cgroup" || !hasController(b[2], "memory"))) {
				continue
			}
			root, mount := unescapeMount(a[3]), unescapeMount(a[4])
			if !cleanAbsolute(root) || !cleanAbsolute(mount) {
				continue
			}
			suffix := ""
			if root == "/" {
				suffix = strings.TrimPrefix(member, "/")
			} else if member == root {
			} else if strings.HasPrefix(member, root+"/") {
				suffix = strings.TrimPrefix(member, root+"/")
			} else {
				continue
			}
			candidate := path.Join(mount, suffix)
			if len(root) > bestRoot {
				best = candidate
				bestRoot = len(root)
			}
		}
		if best != "" {
			return best, v2
		}
	}
	return "", false
}
