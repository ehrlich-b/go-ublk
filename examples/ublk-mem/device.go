package main

import (
	"context"
	"time"

	"ublk.ehrlich.dev/go-ublk"
)

var cleanupTimeout = 15 * time.Second

type deviceLifecycle interface {
	NumQueues() int
	Done() <-chan struct{}
	Err() error
	Close() error
}

type memoryDevice struct {
	Path, CharPath string
	deviceLifecycle
}

func startMemoryDevice(ctx context.Context, params ublk.DeviceParams, options *ublk.Options) (memoryDevice, error) {
	device, err := ublk.CreateAndServe(ctx, params, options)
	if err != nil {
		return memoryDevice{}, err
	}
	return memoryDevice{Path: device.Path, CharPath: device.CharPath, deviceLifecycle: device}, nil
}
