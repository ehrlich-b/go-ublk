package ctrl

import (
	"context"
	"errors"
	"sync"
)

// CleanupState distinguishes an unresolved mutation or deletion from an
// attempt which failed and can safely be retried.
type CleanupState uint8

const (
	CleanupPending CleanupState = iota
	CleanupNoDevice
	CleanupDeleted
	CleanupFailed
)

// CleanupResult reports the latest cleanup outcome. Err preserves the ADD or
// deletion cause. A pending result never claims the device was deleted.
type CleanupResult struct {
	State CleanupState
	Err   error
}

// AddCleanupError retains the receipt when transport lost the ADD completion
// before the caller could observe its outcome. The outcome is unknown and no
// deletion can safely be issued without reconciliation.
type AddCleanupError struct {
	Err     error
	Cleanup *AddCleanup
}

func (e *AddCleanupError) Error() string { return e.Err.Error() }
func (e *AddCleanupError) Unwrap() error { return e.Err }

// AddCleanup owns an abandoned ADD and, if it succeeds, the orphan until
// deletion succeeds. Failed attempts retain the controller for Retry. An
// unobservable transport outcome remains pending and is not retried: doing so
// could race a still executing mutation.
type AddCleanup struct {
	c          *Controller
	mu         sync.Mutex
	state      CleanupState
	err        error
	changed    chan struct{}
	id         uint32
	released   bool
	completion sync.Once
}

type cleanupContextKey struct{}

func (c *Controller) newAddCleanup() (*AddCleanup, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	c.owners++
	a := &AddCleanup{c: c, changed: make(chan struct{})}
	if c.addOwners == nil {
		c.addOwners = make(map[*AddCleanup]struct{})
	}
	c.addOwners[a] = struct{}{}
	return a, nil
}

func (a *AddCleanup) release() {
	a.mu.Lock()
	if a.released {
		a.mu.Unlock()
		return
	}
	a.released = true
	a.mu.Unlock()
	c := a.c
	c.mu.Lock()
	c.owners--
	delete(c.addOwners, a)
	var idle []*slot
	if c.closed && c.owners == 0 {
		idle, c.idle = c.idle, nil
	}
	c.mu.Unlock()
	for _, s := range idle {
		_ = s.close()
	}
}

func (a *AddCleanup) set(state CleanupState, err error) {
	a.mu.Lock()
	a.state, a.err = state, err
	close(a.changed)
	a.changed = make(chan struct{})
	a.mu.Unlock()
}

func (a *AddCleanup) addFinished(id uint32, err error, unknown bool) {
	a.completion.Do(func() {
		if unknown {
			a.set(CleanupPending, err)
			return
		}
		if err != nil {
			a.release()
			a.set(CleanupNoDevice, err)
			return
		}
		a.id = id
		go a.start()
	})
}

func (a *AddCleanup) attempt() {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), cleanupContextKey{}, a.c), a.c.cleanupTimeout)
	err := a.c.DelDev(ctx, a.id)
	cancel()
	var flight *InFlightError
	if errors.As(err, &flight) {
		// A timed-out deletion must be reaped before any retry; its success
		// means no second DEL is sent. A timed-out privilege probe did not
		// submit DEL, so its completion only makes a retry safe.
		<-flight.Done()
		if flight.Op == "DEL_DEV" && flight.unknown {
			a.set(CleanupPending, flight.Result())
			return
		}
		if flight.Op == "DEL_DEV" {
			err = flight.Result()
		}
	}
	var ce *Error
	if errors.As(err, &ce) && ce.Unreaped {
		a.set(CleanupPending, err)
		return
	}
	if err != nil {
		a.set(CleanupFailed, err)
		return
	}
	a.c.finishCleanup(a.id)
	a.release()
	a.set(CleanupDeleted, nil)
}

// Result is a nonblocking snapshot. Pending may contain a transport error
// when the kernel's outcome cannot be observed.
func (a *AddCleanup) Result() CleanupResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	return CleanupResult{a.state, a.err}
}

// Wait waits for an outcome or the caller's deadline. A deadline does not
// release ownership or cancel a command already submitted to the kernel.
func (a *AddCleanup) Wait(ctx context.Context) (CleanupResult, error) {
	for {
		a.mu.Lock()
		result, changed := CleanupResult{a.state, a.err}, a.changed
		a.mu.Unlock()
		if result.State != CleanupPending {
			return result, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
}

// Retry starts at most one new deletion after a known failed attempt. It does
// not issue another DEL while an earlier mutation remains unresolved.
func (a *AddCleanup) Retry(ctx context.Context) (CleanupResult, error) {
	a.mu.Lock()
	if a.state == CleanupFailed {
		a.state, a.err = CleanupPending, nil
		close(a.changed)
		a.changed = make(chan struct{})
		go a.attempt()
	}
	a.mu.Unlock()
	return a.Wait(ctx)
}

// PendingAddCleanups returns the ADD owners retained by the controller,
// including attempts in progress and failed attempts awaiting retry. The
// caller may inspect each receipt even after Close has been requested.
func (c *Controller) PendingAddCleanups() []*AddCleanup {
	c.mu.Lock()
	defer c.mu.Unlock()
	owners := make([]*AddCleanup, 0, len(c.addOwners))
	for a := range c.addOwners {
		owners = append(owners, a)
	}
	return owners
}

// ErrCleanupInProgress prevents a SET_PARAMS from starting once orphan
// deletion has claimed that device.
var ErrCleanupInProgress = errors.New("orphan cleanup in progress")

func (c *Controller) beginSet(id uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cleaning[id] != 0 {
		return false
	}
	if c.sets == nil {
		c.sets = make(map[uint32]int)
	}
	c.sets[id]++
	return true
}

func (c *Controller) endSet(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sets[id]--
	if c.setsChanged != nil {
		close(c.setsChanged)
		c.setsChanged = nil
	}
}

// start excludes new SETs and waits for every earlier SET to be reaped. A
// lost SET completion leaves the count held, so cleanup remains pending.
func (a *AddCleanup) start() {
	c := a.c
	c.mu.Lock()
	if c.cleaning == nil {
		c.cleaning = make(map[uint32]int)
	}
	c.cleaning[a.id]++
	for c.sets[a.id] != 0 {
		if c.setsChanged == nil {
			c.setsChanged = make(chan struct{})
		}
		ch := c.setsChanged
		c.mu.Unlock()
		<-ch
		c.mu.Lock()
	}
	c.mu.Unlock()
	a.attempt()
}

func (c *Controller) finishCleanup(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleaning[id]--
	if c.cleaning[id] == 0 {
		delete(c.cleaning, id)
	}
}

// CleanupDevice takes ownership of a known device and waits for all submitted
// SET operations before deleting it. The receipt survives controller Close.
func (c *Controller) CleanupDevice(id uint32) (*AddCleanup, error) {
	a, err := c.newAddCleanup()
	if err != nil {
		return nil, err
	}
	a.id = id
	go a.start()
	return a, nil
}
