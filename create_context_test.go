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
