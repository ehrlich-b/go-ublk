package ublk

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/ctrl"
)

func TestCapacityValidationBeforeControl(t *testing.T) {
	p := DefaultParams(NewMockBackend(1 << 20))
	for _, tc := range []struct {
		name string
		size int64
		want string
	}{
		{"default", 0, ""}, {"prefix", 512, ""}, {"equal", 1 << 20, ""},
		{"negative", -512, "must not be negative"}, {"past backend", (1 << 20) + 512, "exceeds Backend.Size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := p
			q.Size = tc.size
			err := validateParams(&q)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	calls := 0
	replaceControllerFactory(t, func() (*ctrl.Controller, error) { calls++; return nil, errors.New("unexpected control open") })
	p.Size = 2 << 20
	if _, err := Create(p, nil); err == nil || !strings.Contains(err.Error(), "exceeds Backend.Size") {
		t.Fatalf("Create: %v", err)
	}
	if _, err := CreateAndServe(context.Background(), p, nil); err == nil || !strings.Contains(err.Error(), "exceeds Backend.Size") {
		t.Fatalf("CreateAndServe: %v", err)
	}
	d := &Device{params: p, flags: uint64(FeatureUpdateSize)}
	d.state = DeviceStateRunning
	d.blockSize = 512
	if err := d.Resize(2 << 20); err == nil || !strings.Contains(err.Error(), "exceeds Backend.Size") {
		t.Fatalf("Resize: %v", err)
	}
	if calls != 0 {
		t.Fatalf("opened control %d times", calls)
	}
}
