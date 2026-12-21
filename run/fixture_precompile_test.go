package run

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// fixtureWASIBuildCache shares only the Go build cache. Every fixture still
// builds its own Wasm output; no previously accepted binary is substituted.
func fixtureWASIBuildCache(fallback string) (string, error) {
	cache := fallback
	if shared := os.Getenv("PULP_FIXTURE_GO_CACHE"); shared != "" {
		cache = shared
	}
	if !filepath.IsAbs(cache) {
		return "", fmt.Errorf("fixture Go cache must be an absolute path")
	}
	if err := os.MkdirAll(cache, 0700); err != nil {
		return "", fmt.Errorf("create fixture Go cache: %w", err)
	}
	return cache, nil
}

func fixtureWASICommand(ctx context.Context, source, output, cache string) *exec.Cmd {
	command := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-buildmode=c-shared", "-o", output, ".")
	command.WaitDelay = 2 * time.Second
	command.Dir = source
	// Replace inherited native settings once, rather than relying on duplicate
	// environment-variable handling in the child process.
	overrides := map[string]string{"GOOS": "wasip1", "GOARCH": "wasm", "CGO_ENABLED": "0", "GOCACHE": cache}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if _, replaced := overrides[key]; !replaced {
			command.Env = append(command.Env, item)
		}
	}
	for _, key := range []string{"GOOS", "GOARCH", "CGO_ENABLED", "GOCACHE"} {
		command.Env = append(command.Env, key+"="+overrides[key])
	}
	return command
}
