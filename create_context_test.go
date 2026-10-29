package ublk

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
)

func TestCreateAndServeCancelled(t *testing.T) {
	sentinel := errors.New("factory reached")
	original := createController
	calls := 0
	createController = func() (*ctrl.Controller, error) { calls++; return nil, sentinel }
	t.Cleanup(func() { createController = original })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, expire := context.WithDeadline(context.Background(), time.Time{})
	defer expire()
	cases := []struct {
		name    string
		ctx     context.Context
		options *Options
		params  DeviceParams
		want    error
		factory bool
	}{
		{"cancelled", cancelled, nil, DefaultParams(NewMockBackend(1 << 20)), context.Canceled, false},
		{"deadline", expired, nil, DefaultParams(NewMockBackend(1 << 20)), context.DeadlineExceeded, false},
		{"override cancelled", context.Background(), &Options{Context: cancelled}, DefaultParams(NewMockBackend(1 << 20)), context.Canceled, false},
		{"override active", cancelled, &Options{Context: context.Background()}, DefaultParams(NewMockBackend(1 << 20)), sentinel, true},
		{"nil context", nil, nil, DefaultParams(NewMockBackend(1 << 20)), sentinel, true},
		{"invalid before cancellation", cancelled, nil, DefaultParams(nil), nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := calls
			_, err := CreateAndServe(tc.ctx, tc.params, tc.options)
			if tc.want == nil {
				if err == nil || errors.Is(err, context.Canceled) {
					t.Fatalf("expected validation error, got %v", err)
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if got := calls != before; got != tc.factory {
				t.Fatalf("factory called = %v, want %v", got, tc.factory)
			}
		})
	}
}

// cancelOnSize reproduces cancellation during validation without timing races.
type cancelOnSize struct {
	*MockBackend
	cancel context.CancelFunc
}

func (b *cancelOnSize) Size() int64 {
	b.cancel()
	return b.MockBackend.Size()
}

func TestCreateAndServeCancelledDuringValidation(t *testing.T) {
	original := createController
	calls := 0
	createController = func() (*ctrl.Controller, error) {
		calls++
		return nil, errors.New("factory reached")
	}
	t.Cleanup(func() { createController = original })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backend := &cancelOnSize{MockBackend: NewMockBackend(1 << 20), cancel: cancel}
	_, err := CreateAndServe(ctx, DefaultParams(backend), nil)
	if !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("got error %v and %d controller calls", err, calls)
	}
}
