package queue

// Ring is the io_uring an engine drives.
type Ring = ring

// NewFakeQueue is NewQueue with injected rings. It is intended for device-free
// tests.
func NewFakeQueue(cfg QueueConfig, newRing func(entries uint32) (Ring, error)) (*Queue, error) {
	cfg.newRing = newRing
	return NewQueue(cfg)
}
