package ext

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSourceEffectsAliasCancellationAndRecoveryFloor(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	first, err := AcquireSourceEffect(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AcquireSourceEffect(ctx, alias); err == nil {
		t.Fatal("cancelled alias admission succeeded")
	}
	first()
	blocked := true
	remove, err := RegisterSourceEffectGuard(LegacyScope("source-test"), root, func() error {
		if blocked {
			return errors.New("uncertain")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireSourceEffect(context.Background(), alias); err == nil {
		t.Fatal("alias bypassed recovery guard")
	}
	if err := remove(); err == nil {
		t.Fatal("uncertain recovery guard discarded")
	}
	blocked = false
	release, err := AcquireSourceEffect(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := remove(); err != nil {
		t.Fatal(err)
	}
}
