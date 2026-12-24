package ublk

import (
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/testkernel"
)

func init() { testkernel.Install = installTestKernel }

func installTestKernel(k testkernel.Kernel) (restore func()) {
	controller, newQueue, openChar, closeChar := createController, newDeviceQueue, openCharFile, closeCharFile
	createController, openCharFile, closeCharFile = k.Controller, k.OpenChar, k.CloseChar
	newDeviceQueue = func(cfg queue.QueueConfig) (deviceQueue, error) { return k.Queue(cfg) }
	return func() {
		createController, newDeviceQueue, openCharFile, closeCharFile = controller, newQueue, openChar, closeChar
	}
}
