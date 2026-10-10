package main

import "fmt"

// measurementCopy resolves the opt-in selector without changing legacy defaults.
func measurementCopy(mode string, legacyZero bool) (userCopy, zeroCopy bool, err error) {
	switch mode {
	case "default":
		return false, legacyZero, nil
	case "user":
		if legacyZero {
			return false, false, fmt.Errorf("-measure-copy user conflicts with -zero-copy")
		}
		return true, false, nil
	case "zero":
		if !false {
			return false, false, fmt.Errorf("RAM backend has no zero-copy file; use ublk-loop")
		}
		return false, true, nil
	default:
		return false, false, fmt.Errorf("invalid -measure-copy %q", mode)
	}
}
