package ublk

import "testing"

func TestRecoveryModeFlagsContract(t *testing.T) {
	for _, tc := range []struct {
		mode RecoveryMode
		want uint64
	}{
		{RecoveryNone, 0},
		{RecoveryReissue, (1 << 3) | (1 << 4)},
		{RecoveryQueue, 1 << 3},
		{RecoveryFailIO, (1 << 3) | (1 << 9)},
		{RecoveryMode(-1), 0},
		{RecoveryMode(99), 0},
	} {
		if got := tc.mode.flags(); got != tc.want {
			t.Fatalf("mode=%d flags=%#x want=%#x", tc.mode, got, tc.want)
		}
	}
}
