package kmodel

import (
	"syscall"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// TagFlags are the UBLK_IO_FLAG_* bits of one struct ublk_io.
type TagFlags uint8

// Tag flags.
const (
	TagActive      TagFlags = 1 << iota // the driver holds a command for this tag
	TagOwned                            // the server owns the tag's request
	TagNeedGetData                      // the server was asked for a buffer first
	TagCanceled                         // the command was returned with ABORT by a cancel
)

// TagRules decides which per-tag commands a driver version accepts. The full
// model and the queue tests' fake both ask it, so neither restates the driver.
type TagRules struct {
	Version Version
	Flags   uint64 // the device's UBLK_F_* flags
}

// needMapIO is ublk_dev_need_map_io: the driver copies data itself.
func (r TagRules) needMapIO() bool {
	if r.Version == V6_12 {
		return r.Flags&uapi.UBLK_F_USER_COPY == 0
	}
	return r.Flags&(uapi.UBLK_F_USER_COPY|uapi.UBLK_F_SUPPORT_ZERO_COPY|uapi.UBLK_F_AUTO_BUF_REG) == 0
}

func (r TagRules) needGetData() bool { return r.Flags&uapi.UBLK_F_NEED_GET_DATA != 0 }

// Fetch answers FETCH_REQ (and one element of a batch PREP). ready is whether
// the queue (v6.12) or device already has every command. The result is 0, a
// negative errno, or UBLK_IO_RES_ABORT.
func (r TagRules) Fetch(f TagFlags, ready, stopping bool, addr uint64) int32 {
	badAddr := addr != 0
	if r.needMapIO() {
		badAddr = addr == 0 && !r.needGetData()
	}
	if r.Version == V6_12 {
		switch {
		case f&TagActive != 0, f&TagNeedGetData == 0 && ready:
			return neg(syscall.EBUSY)
		case f&(TagNeedGetData|TagOwned) != 0, badAddr:
			return neg(syscall.EINVAL)
		}
		return 0
	}
	switch {
	case badAddr:
		return neg(syscall.EINVAL)
	case stopping:
		return uapi.UBLK_IO_RES_ABORT
	case ready:
		return neg(syscall.EBUSY)
	case f&TagActive != 0:
		return neg(syscall.EINVAL)
	}
	return 0
}

// owned is the check every command but FETCH_REQ starts with.
func (r TagRules) owned(f TagFlags, getData bool) int32 {
	if r.Version == V6_12 {
		if f&TagActive != 0 {
			return neg(syscall.EBUSY)
		}
		if f&TagOwned == 0 {
			return neg(syscall.EINVAL)
		}
	} else if f&TagOwned == 0 {
		return neg(syscall.EBUSY)
	}
	if (f&TagNeedGetData != 0) != getData {
		return neg(syscall.EINVAL)
	}
	return 0
}

// Commit answers COMMIT_AND_FETCH_REQ for a request with operation op.
func (r TagRules) Commit(f TagFlags, op uint8, addr uint64) int32 {
	if res := r.owned(f, false); res != 0 {
		return res
	}
	if r.needMapIO() {
		if addr == 0 && (!r.needGetData() || op == uapi.UBLK_IO_OP_READ) {
			return neg(syscall.EINVAL)
		}
	} else if op != uapi.UBLK_IO_OP_ZONE_APPEND && addr != 0 {
		return neg(syscall.EINVAL)
	}
	return 0
}

// BatchCommit answers one element of COMMIT_IO_CMDS (v7.4).
func (r TagRules) BatchCommit(f TagFlags, addr uint64) int32 {
	if f&TagOwned == 0 {
		return neg(syscall.EBUSY)
	}
	if r.needMapIO() && addr == 0 {
		return neg(syscall.EINVAL)
	}
	return 0
}

// GetData answers NEED_GET_DATA.
func (r TagRules) GetData(f TagFlags) int32 { return r.owned(f, true) }

func neg(e syscall.Errno) int32 { return -int32(e) }
