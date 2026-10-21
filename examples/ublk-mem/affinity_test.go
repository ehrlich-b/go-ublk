package main

import (
	"fmt"
	"testing"

	"golang.org/x/sys/unix"
)

func TestQueueCPUs(t *testing.T) {
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		t.Fatal(err)
	}
	first := -1
	for i := 0; i < len(allowed)*64; i++ {
		if allowed.IsSet(i) {
			first = i
			break
		}
	}
	if first < 0 {
		t.Fatal("no allowed CPU")
	}
	valid := fmt.Sprint(first)
	got, err := parseQueueCPUs(valid)
	if err != nil || len(got) != 1 || got[0] != first {
		t.Fatalf("parse allowed CPU: %v, %v", got, err)
	}
	for _, bad := range []string{"-1", "1-3", "abc", "1,", valid + "," + valid, "999999"} {
		if _, err := parseQueueCPUs(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := parseQueueCPUs(""); got != nil || err != nil {
		t.Fatalf("default affinity: %v, %v", got, err)
	}
}
