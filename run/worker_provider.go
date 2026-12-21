package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BananaLabs-OSS/Pulp/ext"
	"io"
	"strings"
)

// workerProviderBinding exposes a single host-approved callee/provider pair,
// retaining the caller declaration boundary used by ordinary sibling calls.
type workerProviderBinding struct {
	access           *applicationProviderAccess
	scope            ext.Scope
	target, provider string
	pairs            map[workerProviderPair]bool
	lifetime         context.Context
}

type workerProviderPair struct {
	Target   string `json:"target"`
	Provider string `json:"provider"`
}

func workerGrantPairs(g ext.PlacementGrant) ([]workerProviderPair, error) {
	if raw := g.Attributes["pairs_json"]; raw != "" {
		if len(raw) > 8192 || g.Attributes["target"] != "" || g.Attributes["provider"] != "" {
			return nil, errors.New("ambiguous or oversized worker pairs")
		}
		var pairs []workerProviderPair
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&pairs) != nil || decoder.Decode(new(any)) != io.EOF || len(pairs) == 0 || len(pairs) > 16 {
			return nil, errors.New("invalid worker provider pairs")
		}
		seen := map[workerProviderPair]bool{}
		for _, p := range pairs {
			if p.Target == "" || p.Provider == "" || len(p.Target) > 256 || len(p.Provider) > 256 || strings.ContainsAny(p.Target+p.Provider, "*\x00\n\r") || seen[p] {
				return nil, errors.New("invalid or duplicate worker provider pair")
			}
			seen[p] = true
		}
		return pairs, nil
	}
	return []workerProviderPair{{Target: g.Attributes["target"], Provider: g.Attributes["provider"]}}, nil
}

func (b *workerProviderBinding) CallWorkerProvider(ctx context.Context, scope ext.Scope, target, provider string, payload []byte) ([]byte, error) {
	if scope != b.scope || !(b.target != "" && b.provider != "" && target == b.target && provider == b.provider || b.pairs[workerProviderPair{target, provider}]) {
		return nil, errors.New("worker provider authority denied")
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(b.lifetime, cancel)
	defer stop()
	defer cancel()
	if err := b.lifetime.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.access.CallProvider(ctx, target, provider, payload)
}

func (r *applicationRuntime) bindWorkerProviders() error {
	if r.config.PlacementGrants == nil {
		return nil
	}
	for _, caller := range r.runtimes {
		scope := caller.effectiveScope()
		grant, ok := r.config.PlacementGrants.ResolvePlacementGrant(scope, "workers")
		if !ok || grant.Resource != "provider-call" {
			continue
		}
		pairs, err := workerGrantPairs(grant)
		if err != nil {
			return err
		}
		allowed := false
		for _, right := range grant.Rights {
			if right == "call" {
				allowed = true
			}
		}
		if !containsExact(caller.spec.Capabilities, "workers") || !allowed {
			return fmt.Errorf("invalid worker provider grant for %s", scope.RoutingID())
		}
		approved := map[workerProviderPair]bool{}
		for _, pair := range pairs {
			targetSpec := r.providerAccess.logicalSpecs[pair.Target]
			if targetSpec == nil {
				if rt := r.runtimes[pair.Target]; rt != nil {
					targetSpec = rt.spec
				}
			}
			if targetSpec == nil || !containsExact(targetSpec.Provides, pair.Provider) || !(containsExact(caller.spec.Consumes, pair.Provider) || containsExact(caller.spec.HostConsumes, pair.Provider)) {
				return fmt.Errorf("worker provider pair undeclared for %s", scope.RoutingID())
			}
			approved[pair] = true
		}
		lifetime, cancel := context.WithCancel(r.ctx)
		revoke, err := ext.BindWorkerProvider(scope, &workerProviderBinding{access: r.providerAccess, scope: scope, pairs: approved, lifetime: lifetime})
		if err != nil {
			cancel()
			return err
		}
		r.workerProviderRevocations = append(r.workerProviderRevocations, func() { revoke(); cancel() })
	}
	return nil
}
