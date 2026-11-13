package ublk_test

import (
	"testing"

	ublk "ublk.ehrlich.dev/go-ublk"
	consumer "ublk.ehrlich.dev/go-ublk/examples/create-context"
)

func TestCreationFailurePublicReceipt(t *testing.T) {
	ublk.CheckCreationFailure(t, consumer.CreationFailure)
}
