package ext

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
)

// SourceEffectGuard is an operator/extension-owned recovery floor. It contains
// no application policy and must not perform model or network operations.
type SourceEffectGuard func() error
type sourceEffectRoot struct {
	tickets []*sourceEffectTicket
	guards  map[uint64]SourceEffectGuard
}
type sourceEffectTicket struct {
	ready   chan struct{}
	granted bool
}

var sourceEffects = struct {
	sync.Mutex
	roots map[string]*sourceEffectRoot
	next  uint64
}{roots: map[string]*sourceEffectRoot{}}

func sourceEffectCanonical(root string) (string, error) {
	if !filepath.IsAbs(root) {
		return "", errors.New("source effect root must be absolute")
	}
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	return filepath.Clean(physical), nil
}

// RegisterSourceEffectGuard registers a trusted floor for all cells/capabilities
// sharing a physical source root. Scope is validated for lifecycle attribution.
// Removal refuses to discard an unresolved recovery floor.
func RegisterSourceEffectGuard(scope Scope, root string, guard SourceEffectGuard) (func() error, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if guard == nil {
		return nil, errors.New("source effect guard required")
	}
	canonical, err := sourceEffectCanonical(root)
	if err != nil {
		return nil, err
	}
	sourceEffects.Lock()
	r := sourceEffects.roots[canonical]
	if r == nil {
		r = &sourceEffectRoot{guards: map[uint64]SourceEffectGuard{}}
		sourceEffects.roots[canonical] = r
	}
	sourceEffects.next++
	id := sourceEffects.next
	r.guards[id] = guard
	sourceEffects.Unlock()
	var once sync.Once
	return func() error {
		if err := guard(); err != nil {
			return err
		}
		once.Do(func() {
			sourceEffects.Lock()
			defer sourceEffects.Unlock()
			r := sourceEffects.roots[canonical]
			if r != nil {
				delete(r.guards, id)
				if len(r.guards) == 0 && len(r.tickets) == 0 {
					delete(sourceEffects.roots, canonical)
				}
			}
		})
		return nil
	}, nil
}

// AcquireSourceEffect serializes host effects across canonical aliases and
// evaluates every registered uncertainty floor after admission. It grants no
// filesystem or process authority: callers must separately enforce placement.
func AcquireSourceEffect(ctx context.Context, root string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	canonical, err := sourceEffectCanonical(root)
	if err != nil {
		return nil, err
	}
	ticket := &sourceEffectTicket{ready: make(chan struct{})}
	sourceEffects.Lock()
	r := sourceEffects.roots[canonical]
	if r == nil {
		r = &sourceEffectRoot{guards: map[uint64]SourceEffectGuard{}}
		sourceEffects.roots[canonical] = r
	}
	r.tickets = append(r.tickets, ticket)
	if len(r.tickets) == 1 {
		ticket.granted = true
		close(ticket.ready)
	}
	sourceEffects.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			sourceEffects.Lock()
			defer sourceEffects.Unlock()
			r := sourceEffects.roots[canonical]
			if r == nil {
				return
			}
			for i, t := range r.tickets {
				if t == ticket {
					first := i == 0
					r.tickets = append(r.tickets[:i], r.tickets[i+1:]...)
					if len(r.tickets) == 0 {
						if len(r.guards) == 0 {
							delete(sourceEffects.roots, canonical)
						}
					} else if first && !r.tickets[0].granted {
						r.tickets[0].granted = true
						close(r.tickets[0].ready)
					}
					break
				}
			}
		})
	}
	select {
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	case <-ticket.ready:
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	sourceEffects.Lock()
	guards := []SourceEffectGuard{}
	for _, g := range sourceEffects.roots[canonical].guards {
		guards = append(guards, g)
	}
	sourceEffects.Unlock()
	for _, guard := range guards {
		if err := guard(); err != nil {
			release()
			return nil, errors.New("source effects blocked by recovery floor")
		}
	}
	return release, nil
}
