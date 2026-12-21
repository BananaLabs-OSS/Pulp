package ext

import (
	"context"
	"testing"
	"time"
)

func TestSourceReservationScopeAndBorrowedLifetime(t *testing.T) {
	root := t.TempDir()
	scope, err := NewScope("app", "instance", "command", "primary")
	if err != nil {
		t.Fatal(err)
	}
	token, finish, err := ReserveSourceEffect(context.Background(), scope, root)
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := NewScope("app", "instance", "other", "primary")
	if _, err := BorrowSourceEffect(foreign, root, token); err == nil {
		t.Fatal("foreign cell borrowed reservation")
	}
	borrowed, err := BorrowSourceEffect(scope, root, token)
	if err != nil {
		t.Fatal(err)
	}
	finish()
	if _, err := BorrowSourceEffect(scope, root, token); err == nil {
		t.Fatal("closed reservation accepted borrower")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if release, err := AcquireSourceEffect(ctx, root); err == nil {
		release()
		t.Fatal("outer release discarded active borrower")
	}
	borrowed()
	release, err := AcquireSourceEffect(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := BorrowSourceEffect(scope, root, token); err == nil {
		t.Fatal("expired reservation reused")
	}
}
