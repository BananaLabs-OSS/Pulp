package main

import (
	"bytes"
	"testing"
)

func TestEngineHostUnavailableIsBounded(t *testing.T) {
	installedHostAPI.Lock()
	previous := installedHostAPI.api
	installedHostAPI.api = nil
	installedHostAPI.Unlock()
	t.Cleanup(func() {
		installedHostAPI.Lock()
		installedHostAPI.api = previous
		installedHostAPI.Unlock()
	})

	response, diagnostic, status := dispatchEngineHost(
		[]byte("physics.character.step.v1"), []byte{0x80})
	if status != 4 || len(response) != 0 ||
		!bytes.Contains(diagnostic, []byte("not installed")) {
		t.Fatalf("dispatch = status %d, response %x, diagnostic %q",
			status, response, diagnostic)
	}
}

func TestBridgeTracksActiveApplications(t *testing.T) {
	registry := newBridgeRegistry(nil)
	if registry.active() != 0 {
		t.Fatal("new registry reported active applications")
	}
}
