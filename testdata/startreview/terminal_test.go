package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
	"github.com/ehrlich-b/go-ublk/internal/queue"
	"github.com/ehrlich-b/go-ublk/internal/uring"
)

func TestReviewTerminalResultAndDuplicateCompletion(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(fmt.Sprint(success), func(t *testing.T) {
			f := reviewNew(t)
			f.d.options.Logger = f.log
			cleanup := errors.New("terminal production seam unmap")
			f.closeErr = cleanup
			entered, release := make(chan struct{}), make(chan struct{})
			f.start = func(context.Context) (uring.Result, error) {
				close(entered)
				<-release
				if success {
					return reviewResult(0), nil
				}
				return reviewResult(-int32(syscall.EIO)), nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan error, 1)
			go func() { out <- f.d.Start(ctx) }()
			<-entered
			cancel()
			initial := reviewReceive(t, out)
			var pending *ctrl.InFlightError
			if !errors.As(initial, &pending) || !errors.Is(initial, context.Canceled) {
				t.Fatal(initial)
			}
			f.d.mu.Lock()
			token := f.d.startPending
			f.d.mu.Unlock()
			close(release)
			reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
			f.d.resolveStart(pending, token)
			var wg sync.WaitGroup
			for i := 0; i < 12; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := f.d.Close()
					if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
						t.Errorf("Close: %v", err)
					}
					err = f.d.Err()
					if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
						t.Errorf("Err: %v", err)
					}
				}()
			}
			wg.Wait()
			if !f.log.contains(cleanup.Error()) {
				t.Fatal("logger missing terminal error")
			}
			reviewCounts(t, f, map[string]int{"START": 1, "FREE": 1, "DEL": 1})
		})
	}
}

func TestReviewLateStopTerminalResult(t *testing.T) {
	f := reviewNew(t)
	f.d.options.Logger = f.log
	f.d.params.SafeStop = true
	cleanup := errors.New("late TRY_STOP unmap failure")
	f.closeErr = cleanup
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start = func(context.Context) (uring.Result, error) { cancel(); return reviewResult(0), nil }
	entered, release := make(chan struct{}), make(chan struct{})
	f.stop = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		for _, q := range f.qs {
			q.finish()
		}
		return reviewResult(0), nil
	}
	if err := f.d.Start(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-entered
	f.d.mu.Lock()
	token := f.d.stopPending
	f.d.mu.Unlock()
	if err := f.d.Close(); err == nil {
		t.Fatal("pending stop lost ownership")
	}
	close(release)
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	// The queue error survives all Close calls and is published by Err.
	for i := 0; i < 2; i++ {
		if err := f.d.Close(); !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
			t.Fatal(err)
		}
	}
	if err := f.d.Err(); !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
		t.Fatal(err)
	}
	if !f.log.contains(cleanup.Error()) {
		t.Fatal("logger missing cleanup error")
	}
	if token == nil {
		t.Fatal("missing pending stop token")
	}
	reviewCounts(t, f, map[string]int{"TRY_STOP": 1, "STOP": 0, "FREE": 1, "DEL": 1})
}

// The initial cancellation and late START completion use the production
// Controller. A busy TRY_STOP forces queue release into the public Close retry.
func TestReviewRetryRetainsTerminalCleanup(t *testing.T) {
	f := reviewNew(t)
	f.d.options.Logger = f.log
	f.d.params.SafeStop = true
	cleanup := errors.New("independent retry unmap failure")
	f.closeErr = cleanup
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	f.start = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		return reviewResult(0), nil
	}
	f.stop = func(context.Context) (uring.Result, error) {
		return reviewResult(-int32(syscall.EBUSY)), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan error, 1)
	go func() { out <- f.d.Start(ctx) }()
	<-entered
	cancel()
	if err := reviewReceive(t, out); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	reviewWait(t, func() bool {
		f.d.mu.Lock()
		defer f.d.mu.Unlock()
		return f.log.count("TRY_STOP") == 1 && !f.d.startHold && f.d.startNeedsStop
	})
	f.d.mu.Lock()
	f.stop = nil
	f.d.mu.Unlock()
	first := f.d.Close()
	second := f.d.Close()
	terminal := f.d.Err()
	logged := f.log.contains(cleanup.Error())
	t.Logf("first Close=%v; second Close=%v; Err=%v; cleanup logged=%v; FREE=%d TRY_STOP=%d STOP=%d DEL=%d", first, second, terminal, logged, f.log.count("FREE"), f.log.count("TRY_STOP"), f.log.count("STOP"), f.log.count("DEL"))
	if !errors.Is(first, context.Canceled) || !errors.Is(first, cleanup) {
		t.Errorf("first Close must preserve cancellation and concrete cleanup cause: %v", first)
	}
	if !errors.Is(second, context.Canceled) || !errors.Is(second, cleanup) {
		t.Errorf("second Close lost terminal cleanup result: %v", second)
	}
	if !errors.Is(terminal, context.Canceled) || !errors.Is(terminal, cleanup) || !logged {
		t.Error("public terminal Err/logger lost retry cleanup failure")
	}
	reviewCounts(t, f, map[string]int{"START": 1, "TRY_STOP": 2, "STOP": 0, "FREE": 1, "DEL": 1})
}

// A queue failing to leave in the resolver is still owned. A subsequent
// terminal Close error must be retained when that queue can finally close.
func TestReviewQueueRetryRetainsTerminalCleanup(t *testing.T) {
	f := reviewNew(t)
	f.d.options.Logger = f.log
	cleanup := errors.New("independent owned-queue retry unmap failure")
	entered, release := make(chan struct{}), make(chan struct{})
	f.start = func(context.Context) (uring.Result, error) {
		close(entered)
		<-release
		return reviewResult(-int32(syscall.EINTR)), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan error, 1)
	go func() { out <- f.d.Start(ctx) }()
	<-entered
	cancel()
	if err := reviewReceive(t, out); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Inject the production Queue.Close retry sentinel before resolving START.
	f.d.mu.Lock()
	f.qs[0].closeErr = queue.ErrStillInUse
	f.d.mu.Unlock()
	close(release)
	reviewWait(t, func() bool { return f.log.count("FREE") == 1 })
	f.d.mu.Lock()
	f.qs[0].closeErr = cleanup
	f.d.mu.Unlock()
	first, second := f.d.Close(), f.d.Close()
	terminal := f.d.Err()
	logged := f.log.contains(cleanup.Error())
	t.Logf("first Close=%v; second Close=%v; Err=%v; cleanup logged=%v; FREE=%d DEL=%d", first, second, terminal, logged, f.log.count("FREE"), f.log.count("DEL"))
	if !errors.Is(first, cleanup) || !errors.Is(first, context.Canceled) ||
		!errors.Is(second, cleanup) || !errors.Is(second, context.Canceled) ||
		!errors.Is(terminal, cleanup) || !errors.Is(terminal, context.Canceled) || !logged {
		t.Error("owned-queue retry discarded terminal cleanup error")
	}
	reviewCounts(t, f, map[string]int{"START": 1, "FREE": 2, "DEL": 1})
}

// These regressions exercise Device.Start, the real control command machinery,
// and queue setup using only ordinary files and the fake ring/queue.
func TestReviewPreStartCancellationCleanupHistory(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			f := reviewNew(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.queueStart = cancel
			cleanup := errors.New("pre-start queue unmap")
			f.closeErr = cleanup
			if held {
				f.closeErr = queue.ErrStillInUse
			}
			start := f.d.Start(ctx)
			if !errors.Is(start, context.Canceled) {
				t.Fatal(start)
			}
			if !f.d.startFailed {
				t.Fatal("failed start was not marked")
			}
			if held {
				if !errors.Is(start, queue.ErrStillInUse) {
					t.Fatal(start)
				}
				f.qs[0].closeErr = cleanup
			} else if !errors.Is(start, cleanup) {
				t.Fatal(start)
			}
			for i := 0; i < 2; i++ {
				err := f.d.Close()
				if !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
					t.Fatalf("Close %d: %v", i, err)
				}
			}
			if err := f.d.Err(); !errors.Is(err, context.Canceled) || !errors.Is(err, cleanup) {
				t.Fatalf("Err: %v", err)
			}
			free := 1
			if held {
				free = 2
			}
			reviewCounts(t, f, map[string]int{"START": 0, "STOP": 0, "TRY_STOP": 0, "FREE": free, "DEL": 1})
		})
	}
}

func TestReviewLateStartStopFailureHistory(t *testing.T) {
	for _, lateStop := range []bool{false, true} {
		t.Run(fmt.Sprintf("late-stop=%v", lateStop), func(t *testing.T) {
			f := reviewNew(t)
			f.d.params.SafeStop = true
			entered, release := make(chan struct{}), make(chan struct{})
			stopEntered, stopRelease := make(chan struct{}), make(chan struct{})
			f.start = func(context.Context) (uring.Result, error) { close(entered); <-release; return reviewResult(0), nil }
			f.stop = func(context.Context) (uring.Result, error) {
				if lateStop {
					close(stopEntered)
					<-stopRelease
				}
				return reviewResult(-int32(syscall.EIO)), nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := make(chan error, 1)
			go func() { out <- f.d.Start(ctx) }()
			<-entered
			cancel()
			if err := reviewReceive(t, out); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			close(release)
			if lateStop {
				<-stopEntered
				reviewWait(t, func() bool { f.d.mu.Lock(); defer f.d.mu.Unlock(); return f.d.startHold })
				if err := f.d.Close(); err == nil {
					t.Fatal("pending STOP lost ownership")
				}
				reviewCounts(t, f, map[string]int{"TRY_STOP": 1, "FREE": 0, "DEL": 0})
				close(stopRelease)
			}
			reviewWait(t, func() bool {
				f.d.mu.Lock()
				defer f.d.mu.Unlock()
				return !f.d.startHold && f.d.startNeedsStop && errors.Is(f.d.lateCleanupErr, syscall.EIO)
			})
			f.d.mu.Lock()
			f.stop = nil
			f.d.mu.Unlock()
			for i := 0; i < 2; i++ {
				err := f.d.Close()
				if !errors.Is(err, context.Canceled) || !errors.Is(err, syscall.EIO) {
					t.Fatalf("Close %d: %v", i, err)
				}
			}
			if err := f.d.Err(); !errors.Is(err, context.Canceled) || !errors.Is(err, syscall.EIO) {
				t.Fatalf("Err: %v", err)
			}
			reviewCounts(t, f, map[string]int{"START": 1, "TRY_STOP": 2, "STOP": 0, "FREE": 1, "DEL": 1})
		})
	}
}
