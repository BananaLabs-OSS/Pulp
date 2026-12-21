//go:build linux

package perf

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestExplicitFixtureRejectsFIFOBeforeOpening(t *testing.T) {
	name := filepath.Join(t.TempDir(), "not-a-module")
	if err := syscall.Mkfifo(name, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readFixtureModule(name); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted")
		}
	case <-time.After(time.Second):
		// Release an accidentally blocked reader before failing the test.
		f, _ := os.OpenFile(name, os.O_RDWR|syscall.O_NONBLOCK, 0600)
		if f != nil {
			f.Close()
		}
		t.Fatal("fixture reader blocked on FIFO")
	}
}
