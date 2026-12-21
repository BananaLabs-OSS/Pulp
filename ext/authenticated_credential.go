package ext

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
)

// AuthenticatedCredentialHandoffHeader is an internal, one-use reference for
// same-host HTTP forwarding. Public edges must discard caller-supplied values.
// It carries no credential bytes and must never be delivered to a guest.
const AuthenticatedCredentialHandoffHeader = "X-Pulp-Credential-Handoff"

// AuthenticatedCredential is host-only authentication evidence. It is not a
// guest identity assertion or a grant. Only an existing native authenticator
// should install it after checking transport, identity, origin and CSRF.
type AuthenticatedCredential struct {
	Principal     string          `json:"-"`
	Origin        string          `json:"-"`
	Issuer        string          `json:"-"`
	Authorization string          `json:"-"`
	Lifetime      context.Context `json:"-"`
}

func (AuthenticatedCredential) String() string { return "authenticated credential [redacted]" }

type authenticatedCredentialKey struct{}

func WithAuthenticatedCredential(ctx context.Context, value AuthenticatedCredential) context.Context {
	if ctx == nil || value.Principal == "" || value.Origin == "" || value.Issuer == "" || len(value.Authorization) > 8192 || !strings.HasPrefix(value.Authorization, "Bearer ") || strings.TrimPrefix(value.Authorization, "Bearer ") == "" {
		return ctx
	}
	if value.Lifetime == nil {
		value.Lifetime = ctx
	}
	return context.WithValue(ctx, authenticatedCredentialKey{}, value)
}
func AuthenticatedCredentialFromContext(ctx context.Context) (AuthenticatedCredential, bool) {
	if ctx == nil {
		return AuthenticatedCredential{}, false
	}
	value, ok := ctx.Value(authenticatedCredentialKey{}).(AuthenticatedCredential)
	return value, ok && value.Lifetime != nil && value.Lifetime.Err() == nil
}

var credentialHandoffs = struct {
	sync.Mutex
	entries map[string]AuthenticatedCredential
}{entries: map[string]AuthenticatedCredential{}}

// LeaseAuthenticatedCredential exports one opaque native-hop reference. Releasing
// the lease invalidates both an unconsumed reference and evidence already consumed
// by a destination. Nothing survives the authenticated outer HTTP request.
func LeaseAuthenticatedCredential(ctx context.Context) (string, func(), error) {
	value, ok := AuthenticatedCredentialFromContext(ctx)
	if !ok {
		return "", func() {}, nil
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return "", nil, errors.New("credential handoff unavailable")
	}
	reference := base64.RawURLEncoding.EncodeToString(random)
	lifetime, cancel := context.WithCancel(value.Lifetime)
	value.Lifetime = lifetime
	credentialHandoffs.Lock()
	if len(credentialHandoffs.entries) >= 4096 {
		credentialHandoffs.Unlock()
		cancel()
		return "", nil, errors.New("credential handoff capacity reached")
	}
	credentialHandoffs.entries[reference] = value
	credentialHandoffs.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			credentialHandoffs.Lock()
			delete(credentialHandoffs.entries, reference)
			credentialHandoffs.Unlock()
			cancel()
		})
	}
	return reference, release, nil
}

// ConsumeAuthenticatedCredentialHandoff is native-only and binds the one-use
// reference to the already verified private-hop principal.
func ConsumeAuthenticatedCredentialHandoff(reference, principal string) (AuthenticatedCredential, bool) {
	if len(reference) != 32 || principal == "" {
		return AuthenticatedCredential{}, false
	}
	credentialHandoffs.Lock()
	defer credentialHandoffs.Unlock()
	value, ok := credentialHandoffs.entries[reference]
	if !ok || value.Principal != principal || value.Lifetime.Err() != nil {
		return AuthenticatedCredential{}, false
	}
	delete(credentialHandoffs.entries, reference)
	return value, true
}
