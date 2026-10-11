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
	openDeviceChar = func(string) (int, error) { return l.fd, nil }
	createDeviceQueue = func(config queue.QueueConfig) (deviceQueue, error) {
		q := &fixtureQueue{l: l, done: make(chan struct{})}
		if int(config.QueueID) == l.failQueue {
			q.startErr = syscall.ENOMEM
		}
		l.owners++
		l.mappedBytes += 4096
		l.queues = append(l.queues, q)
		return q, nil
	}
	t.Cleanup(func() { openDeviceChar = origOpen; createDeviceQueue = origQueue })
}
