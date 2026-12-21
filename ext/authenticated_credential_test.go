package ext

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAuthenticatedCredentialHandoffIsOneUseScopedAndRequestBound(t *testing.T) {
	ctx := WithAuthenticatedCredential(context.Background(), AuthenticatedCredential{Principal: "synthetic-alice", Origin: "https://app.test", Issuer: "https://identity.test", Authorization: "Bearer synthetic-private"})
	reference, release, err := LeaseAuthenticatedCredential(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, ok := ConsumeAuthenticatedCredentialHandoff(reference, "synthetic-bob"); ok {
		t.Fatal("foreign principal consumed evidence")
	}
	proof, ok := ConsumeAuthenticatedCredentialHandoff(reference, "synthetic-alice")
	if !ok {
		t.Fatal("native handoff unavailable")
	}
	if _, ok := ConsumeAuthenticatedCredentialHandoff(reference, "synthetic-alice"); ok {
		t.Fatal("native handoff replayed")
	}
	encoded, _ := json.Marshal(proof)
	if strings.Contains(string(encoded), "synthetic-private") || strings.Contains(fmt.Sprint(proof), "synthetic-private") {
		t.Fatal("native proof leaked through presentation")
	}
	release()
	if proof.Lifetime.Err() == nil {
		t.Fatal("source evidence outlived request")
	}
}

func TestAuthenticatedCredentialLeaseExpiresBeforeConsumption(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	ctx := WithAuthenticatedCredential(parent, AuthenticatedCredential{Principal: "alice", Origin: "https://app.test", Issuer: "https://identity.test", Authorization: "Bearer synthetic"})
	ref, release, err := LeaseAuthenticatedCredential(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cancel()
	if _, ok := ConsumeAuthenticatedCredentialHandoff(ref, "alice"); ok {
		t.Fatal("expired request admitted")
	}
	if ref, release, err := LeaseAuthenticatedCredential(context.Background()); err != nil || ref != "" {
		t.Fatal("unverified source exported")
	} else {
		release()
	}
}
