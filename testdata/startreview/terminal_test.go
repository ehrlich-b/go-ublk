package ublk

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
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
