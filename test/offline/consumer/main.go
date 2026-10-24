// A fresh external consumer of the public backend API; no controller is opened.
package main

import (
	"bytes"
	"fmt"

	"github.com/ehrlich-b/go-ublk"
)

func main() {
	b := ublk.NewMockBackend(1 << 20)
	defer func() { _ = b.Close() }()
	var backend ublk.Backend = b
	want := []byte("offline consumer")
	if n, err := backend.WriteAt(want, 4093); err != nil || n != len(want) {
		panic(fmt.Sprintf("write: %d %v", n, err))
	}
	got := make([]byte, len(want))
	if n, err := backend.ReadAt(got, 4093); err != nil || n != len(got) || !bytes.Equal(got, want) {
		panic(fmt.Sprintf("read: %d %v %q", n, err, got))
	}
	// Size zero delegates capacity to Backend.Size(), as the public API documents.
	if p := ublk.DefaultParams(backend); p.Backend != backend || p.Size != 0 || p.LogicalBlockSize != 512 {
		panic("unexpected public defaults")
	}
	fmt.Println("offline consumer: public backend round trip passed; no device created")
}
