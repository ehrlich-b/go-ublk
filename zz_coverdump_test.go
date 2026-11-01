package ublk

import "testing"

// TestFeaturesStringAndHas pins the public feature-set helpers, including the
// unknown-bit rendering the control-plane diagnostics rely on.
func TestFeaturesStringAndHas(t *testing.T) {
	for _, tc := range []struct {
		flags Features
		want  string
	}{
		{0, "none"},
		{FeatureUserRecovery, "USER_RECOVERY"},
		{FeatureUserCopy | FeatureZoned, "USER_COPY|ZONED"},
		{Features(1 << 62), "bit62"},
	} {
		if got := tc.flags.String(); got != tc.want {
			t.Errorf("Features(%#x).String() = %q, want %q", uint64(tc.flags), got, tc.want)
		}
	}
	set := FeatureUserCopy | FeatureZoned
	if !set.Has(FeatureUserCopy) || !set.Has(FeatureUserCopy|FeatureZoned) || set.Has(FeatureBatchIO) {
		t.Fatalf("Has is wrong for %s", set)
	}
}
