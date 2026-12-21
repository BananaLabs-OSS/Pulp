package ext

import (
	"context"
	"testing"
)

type testWorkerCaller struct{}

func (*testWorkerCaller) CallWorkerProvider(context.Context, Scope, string, string, []byte) ([]byte, error) {
	return []byte("ok"), nil
}

func TestWorkerProviderRevocationCannotRemoveReplacement(t *testing.T) {
	scope, err := NewScope("ext-test", "instance", "caller", "primary")
	if err != nil {
		t.Fatal(err)
	}
	revoke, err := BindWorkerProvider(scope, &testWorkerCaller{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := BindWorkerProvider(scope, &testWorkerCaller{}); err == nil {
		t.Fatal("replaced live authority")
	}
	revoke()
	revoke2, err := BindWorkerProvider(scope, &testWorkerCaller{})
	if err != nil {
		t.Fatal(err)
	}
	defer revoke2()
	revoke()
	if _, err := CallWorkerProvider(context.Background(), scope, "callee", "provider", nil); err != nil {
		t.Fatal("old revoke removed new authority")
	}
}
