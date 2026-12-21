package host

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestMemoryDiagnosticsAreOptInAndContainOnlyCounters(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, nil))
	t.Setenv("INTERNAL_SECRET", "must-never-be-logged")
	t.Setenv("PULP_MEMORY_DIAGNOSTICS", "")
	memoryDiagnostic(logger, "fixture", "load", 0)
	if output.Len() != 0 {
		t.Fatal("diagnostics enabled by default")
	}
	t.Setenv("PULP_MEMORY_DIAGNOSTICS", "true")
	memoryDiagnostic(logger, "fixture", "initialized", 65536)
	if strings.Contains(output.String(), "must-never-be-logged") {
		t.Fatal("environment leaked")
	}
	var fields map[string]any
	if err := json.Unmarshal(output.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for name, value := range fields {
		switch name {
		case "time", "level", "msg", "cell", "stage":
		default:
			if strings.HasSuffix(name, "_available") {
				if _, ok := value.(bool); !ok {
					t.Fatalf("non-boolean availability %s", name)
				}
				continue
			}
			if _, ok := value.(float64); !ok {
				t.Fatalf("non-numeric diagnostic %s", name)
			}
		}
	}
	for _, name := range []string{"rss_available", "cgroup_memory_available", "cgroup_peak_available", "cgroup_anon_available", "cgroup_file_available", "cgroup_max_available"} {
		if _, ok := fields[name].(bool); !ok {
			t.Fatalf("missing availability %s", name)
		}
	}
	if fields["guest_memory_bytes"] != float64(65536) || fields["cell"] != "fixture" {
		t.Fatal(fields)
	}
}

func TestMemoryDiagnosticLegacyZeroCompatibility(t *testing.T) {
	zero, nonzero := uint64(0), uint64(42)
	if counterOrZero(nil) != 0 || counterOrZero(&zero) != 0 || counterOrZero(&nonzero) != 42 {
		t.Fatal("legacy counter compatibility")
	}
}
