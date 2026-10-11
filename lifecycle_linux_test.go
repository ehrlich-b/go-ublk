//go:build linux

package ublk

import (
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/queue"
)

func installLifecyclePlatformFixture(t *testing.T, d *Device, l *lifecycleLedger) {
	// Exercise the real startQueues adapter with controlled acquisition; avoid
	// the default kernel affinity probe and never open /dev/ublk-control.
	d.params.CPUAffinity = []int{0}
	origOpen, origQueue := openDeviceChar, createDeviceQueue
	openDeviceChar = func(string) (int, error) {
		if l.failOpen {
			return -1, syscall.EACCES
		}
		return l.fd, nil
	}
	createDeviceQueue = func(config queue.QueueConfig) (deviceQueue, error) {
		return l.newQueue(int(config.QueueID))
	}
	t.Cleanup(func() { openDeviceChar = origOpen; createDeviceQueue = origQueue })
}

func installLifecycleBenchmark(b *testing.B) {
	originalOpen, originalQueue := openDeviceChar, createDeviceQueue
	openDeviceChar = func(string) (int, error) { return -1, nil }
	createDeviceQueue = func(queue.QueueConfig) (deviceQueue, error) {
		return &benchmarkLifecycleQueue{done: make(chan struct{})}, nil
	}
	b.Cleanup(func() { openDeviceChar = originalOpen; createDeviceQueue = originalQueue })
}
