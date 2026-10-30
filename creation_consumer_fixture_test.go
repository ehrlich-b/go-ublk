package ublk

import (
	"context"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

// ConsumerFixture exposes the existing private fake only to external tests.
type ConsumerFixture struct {
	ledger *cleanupLedger
	Err    error
}

func NewConsumerFixture(t *testing.T, scenario string) *ConsumerFixture {
	t.Helper()
	l := &cleanupLedger{}
	if scenario == "unknown" {
		l.unknown = uapi.UBLK_U_CMD_ADD_DEV
		l.setup(t)
		_, err := CreateContext(context.Background(), DefaultParams(NewMockBackend(1<<20)), nil)
		return &ConsumerFixture{l, err}
	}
	l.blocked = uapi.UBLK_U_CMD_ADD_DEV
	if scenario == "retry" || scenario == "failed" {
		l.blocked = uapi.UBLK_U_CMD_SET_PARAMS
		l.failDel = 1
	}
	if scenario == "failed" {
		l.failDel = 2
	}
	l.failAdd = scenario == "no-device"
	l.entered, l.release = make(chan struct{}), make(chan struct{})
	l.setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := CreateContext(ctx, DefaultParams(NewMockBackend(1<<20)), nil); result <- err }()
	awaitEvent(t, l.entered)
	cancel()
	return &ConsumerFixture{l, <-result}
}

func (f *ConsumerFixture) Release()           { close(f.ledger.release) }
func (f *ConsumerFixture) Counts() (int, int) { n, d, _, _, _ := f.ledger.snapshot(); return n, d }
