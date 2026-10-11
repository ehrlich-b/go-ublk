//go:build !linux

package ublk

// This file supplies platform declarations for the explicit portable file-list
// target. Lifecycle transitions, queue ownership, release and supervision use
// production lifecycle.go and lifecycle_resources.go. No kernel adapter runs.
import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/completion"
)

type Device struct {
	ID            uint32
	Path          string
	mu            sync.Mutex
	state         DeviceState
	queues        int
	charFd        int
	runners       []deviceQueue
	unwatch       chan struct{}
	leaving       atomic.Bool
	pendingStop   completion.ControlResult
	pendingStart  completion.ControlResult
	pendingDelete completion.ControlResult
	deleteFailure error
	startContext  context.Context
	startFailure  error
	doneOnce      sync.Once
	done          chan struct{}
	err           error
	params        DeviceParams
	options       *Options
	metrics       *Metrics
}

type DeviceParams struct {
	SafeStop    bool
	CPUAffinity []int
}
type Options struct {
	StopTimeout time.Duration
	Logger      interface{ Printf(string, ...any) }
}
type Metrics struct{}

func (*Metrics) Stop() {}

type DeviceState string

const (
	DeviceStateCreated  DeviceState = "created"
	DeviceStateRunning  DeviceState = "running"
	DeviceStateStopped  DeviceState = "stopped"
	DeviceStateClosed   DeviceState = "closed"
	DeviceStateDetached DeviceState = "detached"
)
const startTimeout = 30 * time.Second

func createController() (lifecycleController, error) { return nil, ErrNotImplemented }

func (d *Device) startQueues() error    { return fixtureStartQueues(d) }
func (d *Device) Done() <-chan struct{} { return d.done }
func (d *Device) State() DeviceState    { d.mu.Lock(); defer d.mu.Unlock(); return d.state }
func (d *Device) Err() error {
	select {
	case <-d.done:
		return d.err
	default:
		return nil
	}
}
func (d *Device) Resize(int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopMutationGuardLocked()
}
func (d *Device) Detach() error { d.mu.Lock(); defer d.mu.Unlock(); return d.stopMutationGuardLocked() }
func (d *Device) RegisterSharedMemory([]byte, bool) (uint16, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return 0, d.stopMutationGuardLocked()
}
func (d *Device) UnregisterSharedMemory(uint16) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopMutationGuardLocked()
}
func installLifecyclePlatformFixture(*testing.T, *Device, *lifecycleLedger) {}

func installLifecycleBenchmark(b *testing.B) {
	original := fixtureStartQueues
	fixtureStartQueues = func(d *Device) error {
		return d.startQueueOwners(func(int) (deviceQueue, error) { return &benchmarkLifecycleQueue{done: make(chan struct{})}, nil })
	}
	b.Cleanup(func() { fixtureStartQueues = original })
}
