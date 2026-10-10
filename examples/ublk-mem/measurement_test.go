package main

import "testing"

func TestMeasurementCopy(t *testing.T) {
	for _, c := range []struct {
		mode                        string
		legacy, user, zero, invalid bool
	}{
		{"default", false, false, false, false},
		{"default", true, false, true, false},
		{"user", false, true, false, false},
		{"user", true, false, false, true},
		{"zero", false, false, false, true},
		{"typo", false, false, false, true},
	} {
		user, zero, err := measurementCopy(c.mode, c.legacy)
		if user != c.user || zero != c.zero || (err != nil) != c.invalid {
			t.Errorf("measurementCopy(%q, %v) = %v, %v, %v", c.mode, c.legacy, user, zero, err)
		}
	}
}
