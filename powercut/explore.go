package powercut

import (
	"fmt"
	"slices"
)

// Run includes the decisions in first-read order (unit order for brute force).
type Run[T any] struct {
	Path    []Decision
	Outcome T
}

// Explore runs a deterministic recovery, including its outcome observations,
// on a fresh overlay for each leaf. Units absent from a leaf's path can take
// either value without changing any observed byte.
func Explore[T any](e Epoch, recover func(*Image) (T, error)) ([]Run[T], error) {
	var runs []Run[T]
	var prefix []Decision
	for {
		im := e.NewImage(prefix)
		outcome, err := recover(im)
		if err != nil {
			return nil, fmt.Errorf("recover %v: %w", im.path, err)
		}
		path := im.Decisions()
		if len(path) < len(prefix) || !slices.Equal(path[:len(prefix)], prefix) {
			return nil, fmt.Errorf("non-deterministic read path %v, expected prefix %v", path, prefix)
		}
		runs = append(runs, Run[T]{path, outcome})
		// A landed edge has already visited its lost sibling. Backtrack
		// past these edges, then let the new suffix default to lost.
		i := len(path) - 1
		for i >= 0 && path[i].Landed {
			i--
		}
		if i < 0 {
			return runs, nil
		}
		prefix = slices.Clone(path[:i+1])
		prefix[i].Landed = true
	}
}

// BruteForce runs recovery on every materialized image in increasing mask
// order. It is intended as a small independent oracle for Explore.
func BruteForce[T any](e Epoch, recover func([]byte) (T, error)) ([]Run[T], error) {
	if e.units > 12 {
		return nil, fmt.Errorf("brute force limited to 12 units, got %d", e.units)
	}
	runs := make([]Run[T], 1<<e.units)
	for mask := range runs {
		path := make([]Decision, e.units)
		for i := range path {
			path[i] = Decision{i, mask&(1<<i) != 0}
		}
		outcome, err := recover(e.Materialize(path))
		if err != nil {
			return nil, fmt.Errorf("recover mask %#x: %w", mask, err)
		}
		runs[mask] = Run[T]{path, outcome}
	}
	return runs, nil
}
