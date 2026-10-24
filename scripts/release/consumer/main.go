// This external consumer only compiles public API contracts; it opens no device.
package main

import (
	"context"
	"errors"
	"fmt"

	ublk "github.com/ehrlich-b/go-ublk"
)

var (
	_ = ublk.CreateAndServe
	_ = ublk.Recover
	_ = (*ublk.Device).Detach
	_ = (*ublk.Device).Done
	_ = (*ublk.Device).Err
)

func main() {
	fmt.Println(errors.Is(ublk.ErrStopped, ublk.ErrStopped), context.Background().Err())
}
