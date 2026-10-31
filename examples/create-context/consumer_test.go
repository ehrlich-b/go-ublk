package consumer_test

import (
	"context"
	"errors"
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
	consumer "ublk.ehrlich.dev/go-ublk/examples/create-context"
)

// These prevalidation paths never open a device.
func TestPreflight(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	valid := ublk.DefaultParams(ublk.NewMockBackend(1 << 20))
	dev, err := ublk.CreateContext(ctx, valid, nil)
	if dev != nil || !errors.Is(consumer.CreationFailure(context.Background(), err), context.Canceled) {
		t.Fatalf("cancelled: device=%v error=%v", dev, err)
	}
	dev, err = ublk.CreateContext(ctx, ublk.DefaultParams(nil), nil)
	if dev != nil || err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("invalid before cancellation: device=%v error=%v", dev, err)
	}
	dev, err = ublk.CreateAndServe(context.Background(), valid, &ublk.Options{Context: ctx})
	if dev != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("option precedence: device=%v error=%v", dev, err)
	}
}
