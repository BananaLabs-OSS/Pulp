// Package lifecycle contains transport-neutral signed workload identity and receipts.
package lifecycle

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

type Binding struct {
	Application      string `json:"application"`
	Instance         string `json:"instance"`
	Cell             string `json:"cell"`
	Owner            string `json:"owner"`
	Project          string `json:"project"`
	Workspace        string `json:"workspace"`
	PermissionDigest string `json:"permission_digest"`
	Assignment       string `json:"assignment"`
	Generation       uint64 `json:"generation"`
	Intent           string `json:"intent"`
	Placement        string `json:"placement"`
}
type Record struct {
	Mechanism        string             `json:"mechanism,omitempty"`
	Binding          Binding            `json:"binding"`
	ProfileDigest    string             `json:"profile_digest"`
	ContainerID      string             `json:"container_id"`
	EndpointIdentity string             `json:"endpoint_identity,omitempty"`
	Signature        []byte             `json:"signature"`
	NativeInstance   string             `json:"native_instance,omitempty"`
	Namespace        *NamespaceIdentity `json:"namespace,omitempty"`
}

// NamespaceIdentity identifies a Linux namespace's directly supervised PID 1.
// Boot and start identities distinguish PID reuse; no command or output is kept.
type NamespaceIdentity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	BootID     string `json:"boot_id"`
	Namespace  string `json:"namespace"`
}
type Receipt struct {
	Record    Record    `json:"record"`
	StoppedAt time.Time `json:"stopped_at"`
	Signature []byte    `json:"signature"`
}

func payload(v any) []byte { b, _ := json.Marshal(v); return b }
func RecordBytes(r Record) []byte {
	r.Signature = nil
	if r.Mechanism == NativeNamespace {
		return append([]byte("pulp-native-namespace-record-v1\x00"), payload(r)...)
	}
	return append([]byte("pulp-oci-record-v1\x00"), payload(r)...)
}
func ReceiptBytes(r Receipt) []byte {
	r.Signature = nil
	if r.Record.Mechanism == NativeNamespace {
		return append([]byte("pulp-native-namespace-stopped-v1\x00"), payload(r)...)
	}
	return append([]byte("pulp-oci-stopped-v1\x00"), payload(r)...)
}

var token = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@/-]{0,255}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

const NativeNamespace = "native-pid-namespace-v1"

func NamespaceDigest(n NamespaceIdentity) string {
	h := sha256.Sum256(payload(n))
	return hex.EncodeToString(h[:])
}

var bootID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var pidNamespace = regexp.MustCompile(`^pid:\[[0-9]+\]$`)

func ValidateBinding(b Binding) error {
	if b.Generation == 0 {
		return errors.New("invalid placement binding")
	}
	for _, v := range []string{b.Application, b.Instance, b.Cell, b.Owner, b.Project, b.Workspace, b.PermissionDigest, b.Assignment, b.Intent, b.Placement} {
		if !token.MatchString(v) {
			return errors.New("invalid placement binding")
		}
	}
	return nil
}
func VerifyRecord(key ed25519.PublicKey, r Record, expected Binding, profile string) bool {
	identity := r.Mechanism == "" && r.NativeInstance == "" && r.Namespace == nil && digest.MatchString(r.ContainerID)
	if r.Mechanism == NativeNamespace {
		identity = r.Namespace != nil && r.Namespace.PID > 1 && r.Namespace.StartTicks > 0 && bootID.MatchString(r.Namespace.BootID) && pidNamespace.MatchString(r.Namespace.Namespace) && r.ContainerID == "" && r.NativeInstance == NamespaceDigest(*r.Namespace)
	}
	return identity && len(key) == ed25519.PublicKeySize && ValidateBinding(expected) == nil && digest.MatchString(profile) && r.Binding == expected && r.ProfileDigest == profile && ed25519.Verify(key, RecordBytes(r), r.Signature)
}

// VerifyReceipt requires an exact expected binding and operator-pinned profile.
func VerifyReceipt(key ed25519.PublicKey, r Receipt, expected Binding, profile string) bool {
	return VerifyRecord(key, r.Record, expected, profile) && !r.StoppedAt.IsZero() && ed25519.Verify(key, ReceiptBytes(r), r.Signature)
}
