package main

import (
	"bytes"
	"fmt"
	"os"
)

func Example_loopBackend() {
	f, err := os.CreateTemp(".", "discard-reference-*.bin")
	if err != nil {
		panic(err)
	}
	defer os.Remove(f.Name())
	defer f.Close()

	seed := bytes.Repeat([]byte{0x6d}, loopBlockSize)
	if n, err := f.WriteAt(seed, 0); err != nil || n != len(seed) {
		panic(fmt.Sprintf("seed: n=%d, err=%v", n, err))
	}
	b := &loopBackend{f: f, size: int64(len(seed))}
	// Model the state after EOPNOTSUPP or ENOSYS. This keeps the example
	// deterministic even on a filesystem that does support punching holes.
	b.noPunch.Store(true)

	read := func() []byte {
		got := make([]byte, len(seed))
		if n, err := b.ReadAt(got, 0); err != nil || n != len(got) {
			panic(fmt.Sprintf("read: n=%d, err=%v", n, err))
		}
		return got
	}
	err = b.Discard(0, b.Size())
	fmt.Printf("Discard: err=%v, bytes preserved=%t\n", err, bytes.Equal(read(), seed))
	err = b.WriteZeroes(0, b.Size())
	fmt.Printf("WriteZeroes: err=%v, bytes zeroed=%t\n", err, bytes.Equal(read(), make([]byte, len(seed))))

	// Reading checks content, not durability; buffered changes still need Flush.
	if err := b.Flush(); err != nil {
		panic(err)
	}

	// Output:
	// Discard: err=<nil>, bytes preserved=true
	// WriteZeroes: err=<nil>, bytes zeroed=true
}
