package abi

import (
	"github.com/BananaLabs-OSS/Fiber/pulp/msgpackframe"
	"testing"
)

func TestSharedMessagePackFrameCompatibility(t *testing.T) {
	if ErrInvalidMessagePackFrame != msgpackframe.ErrInvalidMessagePackFrame {
		t.Fatal("error identity changed")
	}
	for _, wire := range [][]byte{{0xc0}, {0x91, 0xc0}, {0x81, 0xa1, 'a', 0x01}, {0x91}, {0xc0, 0xc0}} {
		oldSpan, oldErr := MessagePackValueSpan(wire)
		sharedSpan, sharedErr := msgpackframe.MessagePackValueSpan(wire)
		if oldSpan != sharedSpan || oldErr != sharedErr || ValidateMessagePackFrame(wire) != msgpackframe.ValidateMessagePackFrame(wire) {
			t.Fatal("ABI compatibility changed")
		}
	}
}
