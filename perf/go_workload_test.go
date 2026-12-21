package perf

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGoWorkloadLimitsAndPrivatePath(t *testing.T) {
	base := Config{Workload: "go", ModulePath: "private-fixture-path", Mode: "shared", Instances: 4, Calls: 1, Timeout: time.Second}
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
	if base.memoryPages() != 1024 {
		t.Fatal("Go workload used core memory formula")
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.ModulePath = "" }, func(c *Config) { c.Workload = "other" },
		func(c *Config) { c.MemoryPages = 127 }, func(c *Config) { c.MemoryPages = 2049 },
		func(c *Config) { c.MemoryPages = 1025 }, func(c *Config) { v := -2; c.GuestGOGC = &v },
		func(c *Config) { v := 1001; c.GuestGOGC = &v }, func(c *Config) { c.Workload = "core" },
	} {
		c := base
		change(&c)
		if c.validate() == nil {
			t.Fatalf("accepted invalid Go configuration %+v", c)
		}
	}
	for _, gc := range []int{-1, 0, 20, 100, 1000} {
		c := base
		c.GuestGOGC = &gc
		if err := c.validate(); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), base.ModulePath) {
		t.Fatal("local fixture path leaked into report config")
	}
}

func TestExplicitFixtureFileBounds(t *testing.T) {
	dir := t.TempDir()
	if _, err := readFixtureModule(dir); err == nil {
		t.Fatal("directory accepted")
	}
	p := filepath.Join(dir, "fixture.wasm")
	if err := os.WriteFile(p, []byte("notwasm"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFixtureModule(p); err == nil {
		t.Fatal("non-WASM accepted")
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate((16 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err = readFixtureModule(p); err == nil {
		t.Fatal("oversized WASM accepted")
	}
	want, err := SyntheticModule(0, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, want, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readFixtureModule(p)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("valid core WASM bytes not read intact", err)
	}
}
