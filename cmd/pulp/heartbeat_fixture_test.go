package main

import (
	"path/filepath"
	"testing"

	"github.com/BananaLabs-OSS/Pulp/internal/manifest"
)

func TestHeartbeatFixtureDeclaresHeadlessTicks(t *testing.T) {
	spec, err := manifest.Load(filepath.Join("..", "..", "testdata", "heartbeat", "pulp.cell.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !spec.IdleTicks {
		t.Fatal("heartbeat lifecycle fixture requires explicit headless timer steps")
	}
	if len(spec.Capabilities) != 0 {
		t.Fatal("heartbeat timer scheduling must not acquire transport or effect authority")
	}
}
