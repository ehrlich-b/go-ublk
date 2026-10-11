package consumer

import (
	"context"
	"testing"
	"time"

	"github.com/ehrlich-b/go-ublk"
)

type backend struct{}

func (*backend) ReadAt(p []byte, _ int64) (int, error)  { clear(p); return len(p), nil }
func (*backend) WriteAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (*backend) Size() int64                            { return 4096 }
func (*backend) Flush() error                           { return nil }
func (*backend) Close() error                           { return nil }

// These fields and the primary interfaces predate v0.3. No device is created.
func TestLegacyKeyedParamsAndInterfaces(t *testing.T) {
	b := &backend{}
	var _ ublk.Backend = b
	p := ublk.DeviceParams{Backend: b, QueueDepth: 8, NumQueues: 1,
		LogicalBlockSize: 512, MaxIOSize: 4096, Inline: false, DeviceID: -1}
	h := ublk.HandlerFunc(func(r *ublk.Request) { r.Complete(nil) })
	p.Handler, p.Backend, p.Size = h, nil, 4096
	if p.Handler == nil || p.Inline || p.Size != 4096 {
		t.Fatal("legacy keyed parameter construction changed")
	}
	defaults := ublk.DefaultParams(b)
	if defaults.Inline || defaults.Backend != b || !defaults.VolatileCache {
		t.Fatal("legacy defaults changed")
	}
}

func TestLegacyLifecycleSignatures(t *testing.T) {
	var _ func(context.Context, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) = ublk.CreateAndServe
	var _ func(context.Context, uint32, ublk.DeviceParams, *ublk.Options) (*ublk.Device, error) = ublk.Recover
	var _ func(*ublk.Device, int64) error = (*ublk.Device).Resize
	var _ func(*ublk.Device) error = (*ublk.Device).Close
	options := ublk.Options{StopTimeout: time.Second}
	if options.StopTimeout != time.Second {
		t.Fatal("legacy keyed Options changed")
	}
}
