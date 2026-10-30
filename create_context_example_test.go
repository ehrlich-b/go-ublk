package ublk_test

import (
	"context"
	ublk "github.com/ehrlich-b/go-ublk"
)

func ExampleCreateContext() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	params := ublk.DefaultParams(ublk.NewMockBackend(1 << 20))
	device, err := ublk.CreateContext(ctx, params, nil)
	if err != nil {
		return
	}
	defer device.Close()
	// Call device.Start(ctx) when ready to serve I/O.
}
