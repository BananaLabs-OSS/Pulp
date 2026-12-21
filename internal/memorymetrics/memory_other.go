//go:build !linux

package memorymetrics

func captureOSMemory(_ *Snapshot) {}
