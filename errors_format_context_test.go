package ublk

import (
	"syscall"
	"testing"
)

func TestErrorFormatContextMatrix(t *testing.T) {
	tests := []struct {
		name string
		err  Error
		want string
	}{
		{"code only", Error{Code: ErrCodeIOError, Queue: NoQueue}, "ublk: I/O error"},
		{"explicit message", Error{Msg: "custom", Queue: NoQueue}, "ublk: custom"},
		{"all context", Error{Op: "READ", DevID: 7, Queue: 0, Errno: syscall.EIO, Msg: "bad"}, "ublk: bad (op=READ, dev=7, queue=0, errno=5)"},
		{"omitted context", Error{Op: "", DevID: 0, Queue: -2, Errno: 0, Msg: "plain"}, "ublk: plain"},
		{"fallback with operation", Error{Code: ErrCodeTimeout, Op: "WAIT", Queue: NoQueue}, "ublk: timeout (op=WAIT)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (&tt.err).Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}
