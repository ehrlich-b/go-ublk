package ctrl

import (
	"encoding/binary"
	"github.com/ehrlich-b/go-ublk/internal/uapi"
	"testing"
)

func TestIntegrityFUAAttributePayload(t *testing.T) {
	for _, c := range []struct {
		enabled, cache bool
		want           bool
	}{{false, true, false}, {true, true, true}, {true, false, false}} {
		p := deviceUblkParams(&DeviceParams{LogicalBlockSize: 512, MaxIOSize: 4096, Size: 4096, VolatileCache: c.cache, EnableFUA: c.enabled, Integrity: &uapi.UblkParamIntegrity{MetadataSize: 8}})
		payload := uapi.Marshal(p)
		attrs := binary.LittleEndian.Uint32(payload[8:12])
		if (attrs&uapi.UBLK_ATTR_FUA != 0) != c.want {
			t.Fatalf("payload attrs=%#x enabled=%v cache=%v", attrs, c.enabled, c.cache)
		}
	}
}
