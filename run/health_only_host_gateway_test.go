package run

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHostedHealthOnlyGatewayLifecycle(t *testing.T) {
	t.Setenv("PULP_HTTP_AUTH", "")
	t.Setenv("PULP_WAZERO_CACHE", t.TempDir())
	for _, test := range []struct {
		name       string
		healthPath string
		port       string
		wantError  bool
	}{
		{name: "declared-health", healthPath: "/health", port: "127.0.0.1:0"},
		{name: "undeclared-headless"},
		{name: "declared-health-needs-listener", healthPath: "/health", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(name, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			script := "return true\n"
			write("app.lua", script)
			write("lua.cell.toml", "name=\"lua\"\nversion=\"1\"\n")
			write("pulp.app.toml", fmt.Sprintf("name=\"worker\"\nversion=\"1\"\ncells=[\"lua.cell.toml\"]\n[orchestrator]\nmanifest=\"lua.cell.toml\"\nscript=\"app.lua\"\nsha256=\"%x\"\n", sha256.Sum256([]byte(script))))
			write("pulp.host.toml", fmt.Sprintf("schema_version=1\nname=\"health-only\"\nhealth_path=%q\n[[applications]]\nid=\"worker\"\nmanifest=\"pulp.app.toml\"\nstorage_namespace=\"worker\"\nevent_namespace=\"worker\"\n", test.healthPath))
			// Exercise real host startup/listener ownership without loading guest
			// code: HTTP health must not require an application's HTTP routes.
			loader := HostManifestLoaderFunc(func(context.Context, string) ([]HostedApplication, error) {
				return nil, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			hosted, err := startHostedApplications(ctx, filepath.Join(root, "pulp.host.toml"), HostRuntimeOptions{
				HTTPPort: test.port, DisableHostEnvironment: true,
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}, loader)
			if test.wantError {
				if err == nil {
					_ = hosted.Shutdown(context.Background())
					t.Fatal("declared health endpoint silently ignored without a listener address")
				}
				if !strings.Contains(err.Error(), "-http-port") {
					t.Fatalf("unrelated startup error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer hosted.Shutdown(context.Background())
			if test.healthPath == "" {
				if hosted.gateway != nil {
					t.Fatal("undeclared headless host acquired an HTTP gateway")
				}
				return
			}
			if hosted.gateway == nil {
				t.Fatal("declared health-only host did not start its HTTP gateway")
			}
			transport := &http.Transport{Proxy: nil}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
			base := "http://" + hosted.gateway.Addr()
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				request, err := http.NewRequest(method, base+"/health", nil)
				if err != nil {
					t.Fatal(err)
				}
				response, err := client.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				body, readErr := io.ReadAll(response.Body)
				response.Body.Close()
				if readErr != nil || response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("%s health status=%d body=%q err=%v", method, response.StatusCode, body, readErr)
				}
				if method == http.MethodHead && len(body) != 0 {
					t.Fatal("HEAD health response included a body")
				}
			}
			for _, path := range []string{"/", "/application-private"} {
				response, err := client.Get(base + path)
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != http.StatusNotFound {
					t.Fatalf("undeclared path %s status=%d", path, response.StatusCode)
				}
			}
			if err := hosted.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if response, err := client.Get(base + "/health"); err == nil {
				response.Body.Close()
				t.Fatal("health listener survived host shutdown")
			}
		})
	}
}
