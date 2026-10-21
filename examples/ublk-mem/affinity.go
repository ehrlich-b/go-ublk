package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func parseQueueCPUs(value string) ([]int, error) {
	if value == "" {
		return nil, nil
	}
	var allowed unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		return nil, fmt.Errorf("read allowed CPUs: %w", err)
	}
	var cpus []int
	seen := map[int]bool{}
	for _, part := range strings.Split(value, ",") {
		cpu, err := strconv.Atoi(part)
		if err != nil || cpu < 0 || cpu >= len(allowed)*64 || !allowed.IsSet(cpu) || seen[cpu] {
			return nil, fmt.Errorf("invalid, duplicate or unavailable CPU %q", part)
		}
		seen[cpu] = true
		cpus = append(cpus, cpu)
	}
	return cpus, nil
}

// Check metadata and permissions before allocating the RAM backend. Do not
// open the control device here; CreateAndServe owns the actual device setup.
func checkUnprivilegedControl() error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("--unprivileged requires a non-root user")
	}
	info, err := os.Stat("/dev/ublk-control")
	if err != nil {
		return fmt.Errorf("administrator must grant ublk device access: %w", err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("/dev/ublk-control is not a character device")
	}
	if err := unix.Access("/dev/ublk-control", unix.R_OK|unix.W_OK); err != nil {
		return fmt.Errorf("administrator must grant ublk device access: %w", err)
	}
	return nil
}
