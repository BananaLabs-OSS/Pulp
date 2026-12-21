package abi

import "github.com/BananaLabs-OSS/Fiber/pulp/msgpackframe"

// ErrInvalidMessagePackFrame reports malformed, truncated or trailing wire bytes.
var ErrInvalidMessagePackFrame = msgpackframe.ErrInvalidMessagePackFrame

// MessagePackValueSpan returns the byte length of the first complete value.
func MessagePackValueSpan(data []byte) (int, error) {
	return msgpackframe.MessagePackValueSpan(data)
}

// ValidateMessagePackFrame requires exactly one structurally complete value.
func ValidateMessagePackFrame(data []byte) error {
	return msgpackframe.ValidateMessagePackFrame(data)
}
