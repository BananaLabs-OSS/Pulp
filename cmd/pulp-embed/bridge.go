package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BananaLabs-OSS/Pulp/run"
)

const (
	maxPathBytes     = 4096
	maxNameBytes     = 256
	maxRequestBytes  = 8 << 20
	maxResponseBytes = 8 << 20
	maxCallDuration  = 10 * time.Minute
	defaultDuration  = 30 * time.Second
)

type directRuntimeFactory func(string, run.DirectApplicationOptions) (run.DirectApplicationRuntime, error)

type providerCapture struct {
	mu     sync.RWMutex
	access run.ApplicationProviderAccess
}

func (c *providerCapture) AfterApplicationStart(context.Context, run.ApplicationIdentity) error {
	return nil
}

func (c *providerCapture) AfterApplicationStartWithProvider(_ context.Context, _ run.ApplicationIdentity, access run.ApplicationProviderAccess) error {
	if access == nil {
		return errors.New("Pulp embedding provider access is unavailable")
	}
	c.mu.Lock()
	c.access = access
	c.mu.Unlock()
	return nil
}

func (c *providerCapture) BeforeApplicationShutdown(context.Context, run.ApplicationIdentity) error {
	c.mu.Lock()
	c.access = nil
	c.mu.Unlock()
	return nil
}

func (c *providerCapture) get() run.ApplicationProviderAccess {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.access
}

type embeddedApplication struct {
	mu         sync.Mutex
	runtime    run.DirectApplicationRuntime
	capture    *providerCapture
	closed     bool
	instanceID string
}

type embedPrincipalContextKey struct{}
type embedApplicationIDContextKey struct{}

type bridgeRegistry struct {
	mu      sync.Mutex
	next    uint64
	entries map[uint64]*embeddedApplication
	factory directRuntimeFactory
}

func newBridgeRegistry(factory directRuntimeFactory) *bridgeRegistry {
	return &bridgeRegistry{next: 1, entries: make(map[uint64]*embeddedApplication), factory: factory}
}

var embeddedApps = newBridgeRegistry(run.NewDirectApplicationRuntime)

func (r *bridgeRegistry) active() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

func boundedDuration(milliseconds uint32) (time.Duration, error) {
	if milliseconds == 0 {
		return defaultDuration, nil
	}
	d := time.Duration(milliseconds) * time.Millisecond
	if d <= 0 || d > maxCallDuration {
		return 0, fmt.Errorf("timeout must be between 1ms and %s", maxCallDuration)
	}
	return d, nil
}

func validateBoundedText(label, value string, max int, empty bool) error {
	if (!empty && value == "") || len(value) > max || strings.IndexByte(value, 0) >= 0 {
		return fmt.Errorf("%s is invalid", label)
	}
	return nil
}

func (r *bridgeRegistry) start(appPath, storageRoot, instanceID string, timeoutMS uint32) (uint64, error) {
	if err := validateBoundedText("application manifest path", appPath, maxPathBytes, false); err != nil {
		return 0, err
	}
	if err := validateBoundedText("storage root", storageRoot, maxPathBytes, false); err != nil {
		return 0, err
	}
	if err := validateBoundedText("instance ID", instanceID, maxNameBytes, true); err != nil {
		return 0, err
	}
	if !filepath.IsAbs(appPath) || !filepath.IsAbs(storageRoot) {
		return 0, errors.New("application manifest path and storage root must be absolute")
	}
	duration, err := boundedDuration(timeoutMS)
	if err != nil {
		return 0, err
	}
	capture := &providerCapture{}
	runtime, err := r.factory(appPath, run.DirectApplicationOptions{
		DisableHostEnvironment: true,
		StorageRoot:            storageRoot,
		InstanceID:             instanceID,
		Lifecycle:              capture,
	})
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	err = runtime.Start(ctx)
	cancel()
	if err != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = runtime.Shutdown(shutdownCtx)
		shutdownCancel()
		return 0, err
	}
	if capture.get() == nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = runtime.Shutdown(shutdownCtx)
		shutdownCancel()
		return 0, errors.New("Pulp application started without provider access")
	}

	r.mu.Lock()
	handle := r.next
	r.next++
	if handle == 0 {
		handle = r.next
		r.next++
	}
	r.entries[handle] = &embeddedApplication{runtime: runtime, capture: capture, instanceID: instanceID}
	r.mu.Unlock()
	return handle, nil
}

func (r *bridgeRegistry) acquire(handle uint64) (*embeddedApplication, error) {
	if handle == 0 {
		return nil, errors.New("Pulp application handle is invalid")
	}
	r.mu.Lock()
	entry := r.entries[handle]
	r.mu.Unlock()
	if entry == nil {
		return nil, errors.New("Pulp application handle is not active")
	}
	entry.mu.Lock()
	if entry.closed {
		entry.mu.Unlock()
		return nil, errors.New("Pulp application handle is closed")
	}
	return entry, nil
}

func (r *bridgeRegistry) call(handle uint64, cell, provider string, request []byte, timeoutMS uint32) ([]byte, error) {
	if err := validateBoundedText("cell name", cell, maxNameBytes, false); err != nil {
		return nil, err
	}
	if err := validateBoundedText("provider name", provider, maxNameBytes, false); err != nil {
		return nil, err
	}
	if len(request) > maxRequestBytes {
		return nil, errors.New("provider request exceeds the 8 MiB embedding limit")
	}
	duration, err := boundedDuration(timeoutMS)
	if err != nil {
		return nil, err
	}
	entry, err := r.acquire(handle)
	if err != nil {
		return nil, err
	}
	defer entry.mu.Unlock()
	access := entry.capture.get()
	if access == nil {
		return nil, errors.New("Pulp application provider access is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	ctx = context.WithValue(ctx, embedPrincipalContextKey{}, handle)
	ctx = context.WithValue(ctx, embedApplicationIDContextKey{}, entry.instanceID)
	response, err := access.CallProvider(ctx, cell, provider, append([]byte(nil), request...))
	cancel()
	if err != nil {
		return nil, err
	}
	if len(response) > maxResponseBytes {
		return nil, errors.New("provider response exceeds the 8 MiB embedding limit")
	}
	return append([]byte(nil), response...), nil
}

func (r *bridgeRegistry) shutdown(handle uint64, timeoutMS uint32) error {
	duration, err := boundedDuration(timeoutMS)
	if err != nil {
		return err
	}
	if handle == 0 {
		return errors.New("Pulp application handle is invalid")
	}
	r.mu.Lock()
	entry := r.entries[handle]
	if entry != nil {
		delete(r.entries, handle)
	}
	r.mu.Unlock()
	if entry == nil {
		return errors.New("Pulp application handle is not active")
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.closed {
		return errors.New("Pulp application handle is closed")
	}
	entry.closed = true
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	err = entry.runtime.Shutdown(ctx)
	cancel()
	return err
}
