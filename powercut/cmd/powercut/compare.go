package main

import (
	"errors"
	"fmt"
	"os"
	"reflect"

	"ublk.ehrlich.dev/go-ublk/powercut"
	"ublk.ehrlich.dev/go-ublk/powercut/ext4"
)

type run = powercut.Run[ext4.Outcome]

type key struct {
	exit int
	tree [32]byte
}

func id(o ext4.Outcome) key { return key{o.Exit, o.Tree} }

func witness(dir string, data []byte, reason error) error {
	f, err := os.CreateTemp(dir, "powercut-*.img")
	if err != nil {
		return errors.Join(reason, err)
	}
	_, err = f.Write(data)
	return errors.Join(fmt.Errorf("%w, image %s", reason, f.Name()), err, f.Close())
}

// Compare each concrete mask, a stronger check than set equality. Each leaf
// covers all subsets of the bits it never decided. Require a partition and
// retain a pre-repair image for every distinct mismatched outcome.
func compare(e powercut.Epoch, lazy, brute []run, dir string) error {
	covered := make([]bool, len(brute))
	failed := make(map[key]bool)
	var failures []error
	fail := func(mask int, reason string) {
		k := id(brute[mask].Outcome)
		if failed[k] {
			return
		}
		failed[k] = true
		err := fmt.Errorf("mask=%#x brute exit=%d tree=%x: %s", mask, k.exit, k.tree, reason)
		failures = append(failures, witness(dir, e.Materialize(brute[mask].Path), err))
	}
	for _, leaf := range lazy {
		fixed, free := 0, len(brute)-1
		for _, d := range leaf.Path {
			free &^= 1 << d.Unit
			if d.Landed {
				fixed |= 1 << d.Unit
			}
		}
		for sub := free; ; sub = (sub - 1) & free {
			mask := fixed | sub
			if covered[mask] {
				fail(mask, "overlapping lazy paths")
			}
			covered[mask] = true
			if !reflect.DeepEqual(leaf.Outcome, brute[mask].Outcome) {
				fail(mask, fmt.Sprintf("lazy exit=%d tree=%x path=%v", leaf.Outcome.Exit, leaf.Outcome.Tree, leaf.Path))
			}
			if sub == 0 {
				break
			}
		}
	}
	for mask, ok := range covered {
		if !ok {
			fail(mask, "missing lazy path")
		}
	}
	return errors.Join(failures...)
}

func check(l *ext4.Lab, e powercut.Epoch, name, file, dir string) ([]run, []run, error) {
	if e.Units() > 12 {
		return nil, nil, fmt.Errorf("%s has %d units, expected <=12", name, e.Units())
	}
	brute, err := powercut.BruteForce(e, func(data []byte) (ext4.Outcome, error) {
		o, err := l.Plain(data, file)
		if err != nil {
			err = witness(dir, data, err)
		}
		return o, err
	})
	if err != nil {
		return nil, nil, err
	}
	lazy, err := powercut.Explore(e, func(im *powercut.Image) (ext4.Outcome, error) {
		o, err := l.Lazy(im, file)
		if err != nil {
			err = witness(dir, e.Materialize(im.Decisions()), err)
		}
		return o, err
	})
	if err != nil {
		return nil, nil, err
	}
	if err := compare(e, lazy, brute, dir); err != nil {
		return nil, nil, err
	}
	outcomes := make(map[key]bool)
	for _, r := range brute {
		outcomes[id(r.Outcome)] = true
	}
	fmt.Printf("%s lazy=%d brute=2^%d=%d outcomes=%d all masks match\n", name, len(lazy), e.Units(), len(brute), len(outcomes))
	return lazy, brute, nil
}
