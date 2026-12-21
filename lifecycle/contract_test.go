package lifecycle

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNativeReceiptCannotMasqueradeAsContainerOrCrossScope(t *testing.T) {
	public, key, _ := ed25519.GenerateKey(rand.Reader)
	b := Binding{Application: "app", Instance: "default", Cell: "worker", Owner: "alice", Project: "project", Workspace: "source", PermissionDigest: strings.Repeat("a", 64), Assignment: "run", Generation: 1, Intent: "intent", Placement: "laptop"}
	r := Record{Mechanism: NativeNamespace, Binding: b, ProfileDigest: strings.Repeat("b", 64), NativeInstance: strings.Repeat("c", 64)}
	r.Namespace = &NamespaceIdentity{PID: 42, StartTicks: 123, BootID: "12345678-1234-1234-1234-123456789abc", Namespace: "pid:[1234]"}
	r.NativeInstance = NamespaceDigest(*r.Namespace)
	r.Signature = ed25519.Sign(key, RecordBytes(r))
	receipt := Receipt{Record: r, StoppedAt: time.Now().UTC()}
	receipt.Signature = ed25519.Sign(key, ReceiptBytes(receipt))
	if !VerifyReceipt(public, receipt, b, r.ProfileDigest) {
		t.Fatal("native receipt rejected")
	}
	foreign := b
	foreign.Owner = "bob"
	if VerifyReceipt(public, receipt, foreign, r.ProfileDigest) {
		t.Fatal("owner boundary lost")
	}
	forged := receipt
	forged.Record.Mechanism = ""
	forged.Record.ContainerID = forged.Record.NativeInstance
	forged.Record.NativeInstance = ""
	if VerifyReceipt(public, forged, b, r.ProfileDigest) {
		t.Fatal("native signature accepted as container")
	}
	unknown := r
	unknown.Mechanism = "unknown"
	unknown.Signature = ed25519.Sign(key, RecordBytes(unknown))
	if VerifyRecord(public, unknown, b, r.ProfileDigest) {
		t.Fatal("unknown mechanism accepted")
	}
	mixed := r
	mixed.ContainerID = strings.Repeat("d", 64)
	mixed.Signature = ed25519.Sign(key, RecordBytes(mixed))
	if VerifyRecord(public, mixed, b, r.ProfileDigest) {
		t.Fatal("mixed identities accepted")
	}
}

func TestLegacyContainerSigningBytesRemainUnchanged(t *testing.T) {
	// This independent legacy wire shape intentionally has no native fields.
	type oldRecord struct {
		Binding          Binding `json:"binding"`
		ProfileDigest    string  `json:"profile_digest"`
		ContainerID      string  `json:"container_id"`
		EndpointIdentity string  `json:"endpoint_identity,omitempty"`
		Signature        []byte  `json:"signature"`
	}
	r := Record{Binding: Binding{Application: "app"}, ProfileDigest: strings.Repeat("a", 64), ContainerID: strings.Repeat("b", 64)}
	old := oldRecord{Binding: r.Binding, ProfileDigest: r.ProfileDigest, ContainerID: r.ContainerID}
	raw, _ := json.Marshal(old)
	if string(RecordBytes(r)) != string(append([]byte("pulp-oci-record-v1\x00"), raw...)) {
		t.Fatal("legacy signatures changed")
	}
}
