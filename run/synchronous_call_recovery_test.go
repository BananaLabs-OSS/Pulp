package run

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestUnusableModuleCallErrorClassification(t *testing.T) {
	for _, message := range []string{
		"pulp_on_call trap: module closed with context deadline exceeded",
		"write name: pulp_alloc trap: module has already been closed",
		"write name: pulp_alloc trap: wasm error: out of bounds memory access\nwasm stack trace:\n\t.pulp_alloc(i32) i32",
		"write args: pulp_alloc trap: wasm error: out of bounds memory access",
		"alloc out-params: pulp_alloc trap: wasm error: out of bounds memory access",
	} {
		if !unusableModuleCallError(errors.New(message)) {
			t.Fatalf("did not classify %q", message)
		}
	}
	for _, err := range []error{nil, errors.New("pulp_on_call returned 4"), errors.New("out of bounds memory access"), errors.New("pulp_on_call returned 11: application validation failed"), errors.New("pulp_on_call returned 11: downstream write name: pulp_alloc trap: wasm error: out of bounds memory access")} {
		if unusableModuleCallError(err) {
			t.Fatalf("ordinary application error classified as an unusable module: %v", err)
		}
	}
}

func TestSynchronousRecoveryDoesNotReplayFailedCall(t *testing.T) {
	raw, err := os.ReadFile("sibling.go")
	if err != nil {
		t.Fatal(err)
	}
	section := string(raw)
	start := strings.Index(section, "func callRuntimeProvider")
	end := strings.Index(section[start:], "func unusableModuleCallError")
	if start < 0 || end < 0 {
		t.Fatal("synchronous recovery boundary missing")
	}
	section = section[start : start+end]
	if strings.Count(section, ".Call(ctx, provider, args)") != 1 {
		t.Fatal("synchronous recovery must never replay an ambiguous failed call")
	}
}
