package testworkspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootSupportsFlatAndNestedPhysicalLayouts(t *testing.T) {
	t.Setenv("PULP_TEST_WORKSPACE", "")
	for _, layout := range []string{"Pulp/internal/host", "pulp/runtime/internal/host", "pulp/runtime/run", "BananaLabs/pulp/runtime/run"} {
		t.Run(layout, func(t *testing.T) {
			root := t.TempDir()
			for _, marker := range []string{"Pulp/go.mod", "Evolution/pulp-cell/pulp.app.toml", "Sessions-Gene/application/pulp.app.toml"} {
				if layout == "BananaLabs/pulp/runtime/run" && marker == "Pulp/go.mod" {
					marker = "BananaLabs/pulp/runtime/go.mod"
				}
				path := filepath.Join(root, marker)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			start := filepath.Join(root, layout)
			if err := os.MkdirAll(start, 0700); err != nil {
				t.Fatal(err)
			}
			got, err := Root(start)
			if err != nil || got != root {
				t.Fatalf("workspace %q: %q %v", layout, got, err)
			}
		})
	}
}
func TestRootRejectsIncompleteWorkspace(t *testing.T) {
	t.Setenv("PULP_TEST_WORKSPACE", "")
	root := t.TempDir()
	if _, err := Root(root); err == nil {
		t.Fatal("missing declared workspace accepted")
	}
}

func TestRootUsesExplicitFixtureWorkspace(t *testing.T) {
	selected := t.TempDir()
	for _, marker := range []string{"Pulp/go.mod", "Evolution/pulp-cell/pulp.app.toml", "Sessions-Gene/application/pulp.app.toml"} {
		path := filepath.Join(selected, filepath.FromSlash(marker))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PULP_TEST_WORKSPACE", selected)
	if got, err := Root(t.TempDir()); err != nil || got != selected {
		t.Fatalf("workspace = %q, %v; want %q", got, err, selected)
	}

	for _, invalid := range []string{"relative/workspace", t.TempDir()} {
		t.Setenv("PULP_TEST_WORKSPACE", invalid)
		if _, err := Root(selected); err == nil {
			t.Fatalf("invalid explicit workspace %q fell back to discovery", invalid)
		}
	}
}
