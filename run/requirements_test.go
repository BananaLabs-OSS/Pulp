package run

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestInspectApplicationRequirementsUsesValidatedComposition(t *testing.T) {
	root := t.TempDir()
	write := func(n, s string) {
		if err := os.WriteFile(filepath.Join(root, n), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := "return true\n"
	write("app.lua", script)
	write("cell.toml", "name='cell'\nversion='1'\ncapabilities=['storage.fs','transport.http.inbound']\n")
	write("pulp.app.toml", fmt.Sprintf("name='app'\nversion='1'\ncells=['cell.toml']\n[orchestrator]\nmanifest='cell.toml'\nscript='app.lua'\nsha256='%x'\n", sha256.Sum256([]byte(script))))
	path := filepath.Join(root, "pulp.app.toml")
	r, e := InspectApplicationRequirements(path)
	if e != nil || !slices.Equal(r.Cells, []string{"cell"}) || !slices.Equal(r.Capabilities, []string{"storage.fs", "transport.http.inbound"}) {
		t.Fatal(r, e)
	}
	id, e := InspectApplicationComposition(path)
	if e != nil || r.Identity != id {
		t.Fatal("requirements have another composition identity")
	}
	write("app.lua", "return false\n")
	if _, e = InspectApplicationRequirements(path); e == nil {
		t.Fatal("unverified script requirements accepted")
	}
}
