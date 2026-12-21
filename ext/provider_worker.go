package ext

import (
	"context"
	"errors"
	"sync"
)

// WorkerProviderCaller is host-owned access to one application's initialized
// graph. Implementations must validate the submitting placement's declared
// consumes/dependencies before calling a target; guests cannot install callers.
type WorkerProviderCaller interface {
	CallWorkerProvider(context.Context, Scope, string, string, []byte) ([]byte, error)
}

var workerProviders = struct {
	sync.RWMutex
	entries map[Scope]WorkerProviderCaller
}{entries: make(map[Scope]WorkerProviderCaller)}

// BindWorkerProvider installs an exact placement's authority. It rejects
// replacement so an unrelated application cannot steal an active binding.
func BindWorkerProvider(scope Scope, caller WorkerProviderCaller) (func(), error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if caller == nil {
		return nil, errors.New("worker provider caller is nil")
	}
	workerProviders.Lock()
	defer workerProviders.Unlock()
	if _, exists := workerProviders.entries[scope]; exists {
		return nil, errors.New("worker provider placement already bound")
	}
	workerProviders.entries[scope] = caller
	var once sync.Once
	return func() {
		once.Do(func() { workerProviders.Lock(); delete(workerProviders.entries, scope); workerProviders.Unlock() })
	}, nil
}

// CallWorkerProvider fails closed without a host-installed exact binding.
// Revocation prevents new admission; lifecycle owners must cancel/drain jobs
// before revoking their graph. This registry does not persist or replay jobs.
func CallWorkerProvider(ctx context.Context, scope Scope, target, provider string, payload []byte) ([]byte, error) {
	workerProviders.RLock()
	caller := workerProviders.entries[scope]
	workerProviders.RUnlock()
	if caller == nil {
		return nil, errors.New("worker provider placement is not bound")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return caller.CallWorkerProvider(ctx, scope, target, provider, append([]byte(nil), payload...))
}
