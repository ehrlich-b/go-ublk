//go:build integrationtest

package ublk

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/ehrlich-b/go-ublk/internal/queue"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
)

type recoveryIntegrityBackend struct{ *recoveryBackend }

func (b recoveryIntegrityBackend) ReadIntegrity([]byte, int64) error {
	*b.calls = append(*b.calls, "read meta")
	return nil
}
func (b recoveryIntegrityBackend) WriteIntegrity([]byte, int64) error {
	*b.calls = append(*b.calls, "write meta")
	return nil
}

type recoveryPairBackend struct {
	recoveryIntegrityBackend
	err error
}

func (b *recoveryPairBackend) WriteAtFUAWithIntegrity(p, m []byte, _ int64) (int, error) {
	label := "pair metadata"
	if m == nil {
		label = "pair nil"
	}
	*b.calls = append(*b.calls, label)
	return len(p), b.err
}

func TestRecoveryFUAIntegration(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		backendSize, deviceSize, requested int64
		combined, advertised               bool
		endErr                             bool
		wantErr                            string
	}{
		{"shrink", 3584, 4096, 4096, true, true, false, "exceeds Backend.Size"},
		{"mismatch", 8192, 4096, 0, true, true, false, "does not match device"},
		{"combined recovery", 8192, 4096, 4096, true, true, false, ""},
		{"unsupported recovery", 4096, 4096, 0, false, false, false, ""},
		{"unsupported advertised", 4096, 4096, 0, false, true, false, "advertises FUA"},
		{"end recovery error", 4096, 4096, 0, true, true, true, "end failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, c, calls, started := recoveryFixture(t, tc.backendSize, tc.deviceSize)
			c.info.Flags |= uapi.UBLK_F_INTEGRITY | uapi.UBLK_F_USER_COPY
			c.params.Basic.Attrs = uapi.UBLK_ATTR_VOLATILE_CACHE
			if tc.advertised {
				c.params.Basic.Attrs |= uapi.UBLK_ATTR_FUA
			}
			c.params.Integrity = uapi.UblkParamIntegrity{IntervalExp: 9, MetadataSize: 8}
			legacy := recoveryIntegrityBackend{raw}
			pair := &recoveryPairBackend{recoveryIntegrityBackend: legacy}
			var backend Backend = legacy
			if tc.combined {
				backend = pair
			}
			p := DefaultParams(backend)
			p.Size = tc.requested
			p.EnableFUA = !tc.advertised
			cause := errors.New("end failure")
			if tc.endErr {
				c.endErr = cause
			}
			d, err := Recover(context.Background(), 42, p, nil)
			if tc.wantErr != "" {
				if d != nil || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Recover=%v, %v", d, err)
				}
				want := []string{"open", "info:42", "params:42", "control close"}
				if tc.endErr {
					want = []string{"open", "info:42", "params:42", "start:42", "queues start", "end:42", "queues abandon", "control close"}
					if !errors.Is(err, cause) {
						t.Fatal(err)
					}
				} else if *started != nil {
					t.Fatal("started after invalid geometry")
				}
				if got := withoutSizes(*calls); !reflect.DeepEqual(got, want) {
					t.Fatalf("calls=%v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer close(d.unwatch)
			if d != *started || d.params.Integrity == nil || d.params.Integrity.MetadataSize != 8 {
				t.Fatal("recovered geometry/handler missing")
			}
			if got := convertToCtrlParams(d.params).EnableFUA; got != tc.advertised {
				t.Fatalf("FUA capability=%v", got)
			}
			*calls = nil
			for _, metadata := range [][]byte{nil, {}, {1, 2, 3, 4, 5, 6, 7, 8}} {
				result, done := queue.IntegrationTestDispatch(d.handler, make([]byte, 512), metadata)
				want := int32(512)
				if !tc.combined {
					if metadata == nil {
						want = -int32(syscall.EIO)
					} else {
						want = -int32(syscall.EOPNOTSUPP)
					}
				}
				if result != want || !done {
					t.Fatalf("metadata=%v result=%d done=%v want=%d", metadata, result, done, want)
				}
			}
			wantCalls := []string{"pair nil", "pair metadata", "pair metadata"}
			if !tc.combined {
				wantCalls = []string{"write"}
			}
			if !reflect.DeepEqual(*calls, wantCalls) {
				t.Fatalf("calls=%v want=%v", *calls, wantCalls)
			}
			if tc.combined {
				*calls = nil
				pair.err = fmt.Errorf("wrapped: %w", syscall.ENOSPC)
				result, done := queue.IntegrationTestDispatch(d.handler, make([]byte, 512), []byte{1})
				if result != -int32(syscall.ENOSPC) || !done || !reflect.DeepEqual(*calls, []string{"pair metadata"}) {
					t.Fatalf("failure result=%d calls=%v", result, *calls)
				}
			}
		})
	}
}

type recoveryPlainFUA struct{ *recoveryBackend }

func (b recoveryPlainFUA) WriteAtFUA(p []byte, _ int64) (int, error) {
	*b.calls = append(*b.calls, "plain fua")
	return len(p), nil
}

func TestRecoveryFUAPlainAndHandler(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		advertised bool
		wantError  bool
	}{
		{"plain advertised", "plain", true, true},
		{"plain emulated", "plain", false, false},
		{"fua advertised", "fua", true, false},
		{"handler advertised", "handler", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, c, calls, started := recoveryFixture(t, 4096, 4096)
			c.params.Basic.Attrs = uapi.UBLK_ATTR_VOLATILE_CACHE
			if tc.advertised {
				c.params.Basic.Attrs |= uapi.UBLK_ATTR_FUA
			}
			p := DefaultParams(b)
			switch tc.mode {
			case "fua":
				p.Backend = recoveryPlainFUA{b}
			case "handler":
				p.Backend = nil
				p.Size = 4096
				p.Handler = HandlerFunc(func(r *Request) { r.Complete(nil) })
			}
			p.EnableFUA = !tc.advertised
			d, err := Recover(context.Background(), 42, p, nil)
			if tc.wantError {
				if d != nil || err == nil || !strings.Contains(err.Error(), "advertises FUA") || *started != nil {
					t.Fatalf("Recover=%v, %v", d, err)
				}
				if got := withoutSizes(*calls); !reflect.DeepEqual(got, []string{"open", "info:42", "params:42", "control close"}) {
					t.Fatalf("calls=%v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer close(d.unwatch)
			if d.params.EnableFUA != tc.advertised {
				t.Fatalf("recovered FUA=%v", d.params.EnableFUA)
			}
			if tc.mode == "fua" {
				*calls = nil
				result, done := queue.IntegrationTestDispatch(d.handler, make([]byte, 512), nil)
				if result != 512 || !done || !reflect.DeepEqual(*calls, []string{"plain fua"}) {
					t.Fatalf("result=%d, calls=%v", result, *calls)
				}
			}
		})
	}
}
