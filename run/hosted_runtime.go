package run

import (
	"context"
	"errors"
	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
	"sync"
)

// HostedRuntime owns the same cross-application registry, scoped capabilities,
// activation barrier and pollsters as pulp -host. It is distinct from a direct
// application; constructing two direct applications does not grant federation.
type HostedRuntime struct {
	mu      sync.Mutex
	path    string
	options HostRuntimeOptions
	host    *hostedApplicationHost
	stopped bool
}

// NewHostedRuntime validates the host composition without starting services.
// Lifecycle and endpoint discovery are explicit and instance-local.
func NewHostedRuntime(path string, options HostRuntimeOptions) (*HostedRuntime, error) {
	if _, err := manifest.LoadHost(path); err != nil {
		return nil, err
	}
	return &HostedRuntime{path: path, options: options}, nil
}
func (r *HostedRuntime) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return errors.New("hosted runtime already stopped")
	}
	if r.host != nil {
		return errors.New("hosted runtime already started")
	}
	h, err := startHostedApplications(ctx, r.path, r.options, ManifestHostLoader{})
	if err != nil {
		return err
	}
	r.host = h
	return nil
}
func (r *HostedRuntime) Shutdown(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return nil
	}
	r.stopped = true
	if r.host == nil {
		return nil
	}
	return r.host.Shutdown(ctx)
}
