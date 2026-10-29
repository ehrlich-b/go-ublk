package ublk

import "testing"

type integrityOnly struct{ *MockBackend }

func (integrityOnly) ReadIntegrity([]byte, int64) error  { return nil }
func (integrityOnly) WriteIntegrity([]byte, int64) error { return nil }

type separateFUA struct{ integrityOnly }

func (separateFUA) WriteAtFUA(p []byte, _ int64) (int, error) { return len(p), nil }

type combinedFUA struct{ integrityOnly }

func (combinedFUA) WriteAtFUAWithIntegrity(p, m []byte, off int64) (int, error) { return len(p), nil }

func TestIntegrityFUANegotiation(t *testing.T) {
	base := NewMockBackend(1 << 20)
	ip := &IntegrityParams{IntervalSize: 512, MetadataSize: 8}
	cases := []struct {
		name      string
		backend   Backend
		integrity *IntegrityParams
		handler   Handler
		enabled   bool
		want      bool
	}{
		{"payload", fuaMock{base}, nil, nil, true, true},
		{"integrity-only", integrityOnly{base}, ip, nil, true, false},
		{"separate", separateFUA{integrityOnly{base}}, ip, nil, true, false},
		{"combined", combinedFUA{integrityOnly{base}}, ip, nil, true, true},
		{"disabled", combinedFUA{integrityOnly{base}}, ip, nil, false, false},
		{"handler", nil, ip, HandlerFunc(func(*Request) {}), true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := DeviceParams{Backend: c.backend, Handler: c.handler, Integrity: c.integrity, EnableFUA: c.enabled, VolatileCache: true}
			got := convertToCtrlParams(p)
			if got.EnableFUA != c.want {
				t.Fatalf("converted EnableFUA=%v want %v", got.EnableFUA, c.want)
			}
			if c.integrity != nil && got.Integrity == nil {
				t.Fatal("integrity parameters lost")
			}
		})
	}
}
