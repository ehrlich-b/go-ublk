package ublk_test

import (
	"testing"
	ublk "ublk.ehrlich.dev/go-ublk"
)

func TestExplainFeaturesExternal(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		request, supported          uint64
		known                       bool
		effective, missing, unknown uint64
		conflict                    bool
	}{
		{"empty", 0, 0, true, 64, 0, 0, false},
		{"known missing high bit", 1 << 63, 0, true, 0, 1 << 63, 0, false},
		{"unknown tentative bit", 128, 128, false, 192, 0, 128, false},
		{"unknown high bit", 1 << 63, 0, false, 1<<63 | 64, 0, 1 << 63, false},
		{"conflicting recovery", 8 | 16 | 512, ^uint64(0), true, 0, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ublk.ExplainFeatures(tc.request, tc.supported, tc.known)
			if got.Requested != tc.request || got.Effective != tc.effective || got.Missing != tc.missing || got.Unknown != tc.unknown || (got.Conflict != "") != tc.conflict {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
