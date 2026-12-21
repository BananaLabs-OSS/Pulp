// Package testworkspace resolves sibling source checkouts for local test fixtures.
// It is imported only by tests, never by a shipping runtime package.
package testworkspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Root accepts an explicitly selected fixture workspace or discovers one above
// start. Every required marker must be present in the same workspace.
func Root(start string) (string, error) {
	if selected := os.Getenv("PULP_TEST_WORKSPACE"); selected != "" {
		if !filepath.IsAbs(selected) {
			return "", fmt.Errorf("PULP_TEST_WORKSPACE must be an absolute path: %q", selected)
		}
		selected = filepath.Clean(selected)
		if !hasApplicationMarkers(selected) {
			return "", fmt.Errorf("PULP_TEST_WORKSPACE %q lacks the declared Pulp marker", selected)
		}
		return selected, nil
	}

	current, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		if hasApplicationMarkers(current) {
			return current, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("no declared Pulp test workspace above %q", start)
		}
		current = parent
	}
}

func hasApplicationMarkers(root string) bool {
	for _, name := range []string{"Pulp/go.mod"} {
		info, err := os.Stat(Join(root, filepath.FromSlash(name)))
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Path is for existing no-error fixture source helpers; absence fails loudly.
func Path(parts ...string) string {
	root, err := Root(".")
	if err != nil {
		panic(err)
	}
	return Join(root, parts...)
}

// Join resolves declared source names in a canonical or flat fixture workspace.
func Join(root string, parts ...string) string {
	if len(parts) == 0 {
		return root
	}
	canonical := map[string]string{
		"Pulp": "BananaLabs/pulp/runtime", "Pulp-Lua": "BananaLabs/pulp/lua",
		"Fiber": "BananaLabs/pulp/fiber", "pulp-engines": "BananaLabs/pulp/engines",
	}
	name, suffix, _ := strings.Cut(filepath.ToSlash(parts[0]), "/")
	if target, ok := canonical[name]; ok {
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(target))); err == nil && info.IsDir() {
			return filepath.Join(append([]string{root, filepath.FromSlash(target), filepath.FromSlash(suffix)}, parts[1:]...)...)
		}
	}
	return filepath.Join(append([]string{root}, parts...)...)
}
