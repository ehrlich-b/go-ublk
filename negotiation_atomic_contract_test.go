package ublk

import (
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"math"
	"reflect"
	"testing"
)

func TestNegotiationAtomicContract(t *testing.T) {
	for _, tc := range []struct {
		q, d uint16
		io   uint32
	}{{0, 8, 65536}, {2, 0, 65536}, {2, 8193, 65536}, {2, 8, 0}, {2, 8, 65535}, {2, 8, math.MaxUint32}} {
		t.Run("reject", func(t *testing.T) {
			p := DefaultParams(NewMockBackend(1 << 20))
			p.NumQueues = 1
			p.CPUAffinity = []int{1, 3}
			c := convertToCtrlParams(p)
			beforeP, beforeC := p, c
			info := uapi.UblksrvCtrlDevInfo{NrHwQueues: tc.q, QueueDepth: tc.d, MaxIOBufBytes: tc.io}
			beforeInfo := info
			if e := applyNegotiatedDeviceInfo(&p, &c, &info); e == nil {
				t.Fatal("accepted unusable negotiated geometry")
			}
			if !reflect.DeepEqual(p, beforeP) || !reflect.DeepEqual(c, beforeC) || info != beforeInfo {
				t.Fatal("failed negotiation published partial geometry")
			}
			info = uapi.UblksrvCtrlDevInfo{NrHwQueues: 2, QueueDepth: 16, MaxIOBufBytes: 65536}
			if e := applyNegotiatedDeviceInfo(&p, &c, &info); e != nil {
				t.Fatal(e)
			}
			beforeP.NumQueues, beforeP.QueueDepth, beforeP.MaxIOSize = 2, 16, 65536
			beforeC.NumQueues, beforeC.QueueDepth, beforeC.MaxIOSize = 2, 16, 65536
			if !reflect.DeepEqual(p, beforeP) || !reflect.DeepEqual(c, beforeC) {
				t.Fatal("valid negotiation changed unrelated fields")
			}
		})
	}
	p := DefaultParams(NewMockBackend(4096))
	p.LogicalBlockSize = 3
	c := convertToCtrlParams(p)
	bp, bc := p, c
	info := uapi.UblksrvCtrlDevInfo{NrHwQueues: 2, QueueDepth: 16, MaxIOBufBytes: 65536}
	if e := applyNegotiatedDeviceInfo(&p, &c, &info); e == nil || !reflect.DeepEqual(p, bp) || !reflect.DeepEqual(c, bc) {
		t.Fatal("invalid preexisting option mutated inputs")
	}
}
