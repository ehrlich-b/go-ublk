package queue

import (
	"testing"

	"ublk.ehrlich.dev/go-ublk/internal/kmodel"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// modelFlags are the UBLK_F_* flags of the device this fake stands for.
func (k *fakeKernel) modelFlags() uint64 {
	flags := uint64(0)
	if k.needGetData {
		flags |= uapi.UBLK_F_NEED_GET_DATA
	}
	if k.userCopy || k.ufile >= 0 {
		flags |= uapi.UBLK_F_USER_COPY
	}
	if k.bufTable > 0 {
		flags |= uapi.UBLK_F_SUPPORT_ZERO_COPY
	}
	if k.zcAuto {
		flags |= uapi.UBLK_F_AUTO_BUF_REG
	}
	if k.batch {
		flags |= uapi.UBLK_F_BATCH_IO
	}
	return flags
}

func (s fkTagState) modelFlags() kmodel.TagFlags {
	return [...]kmodel.TagFlags{
		fkIdle:    0,
		fkWaiting: kmodel.TagActive,
		fkOwned:   kmodel.TagOwned,
		fkGetData: kmodel.TagOwned | kmodel.TagNeedGetData,
		fkAborted: kmodel.TagActive | kmodel.TagCanceled,
	}[s]
}

// refusedByModel asks the kernel model, when GOUBLK_KMODEL=1, whether the
// driver accepts a per-tag command, in every version that has the device's
// features. A refusal is a protocol violation by the engine, or a fake that
// disagrees with the driver's source. It returns the driver's answer.
func (k *fakeKernel) refusedByModel(tag int, nr uint32, addr uint64) int32 {
	if !kmodel.Enabled() {
		return 0
	}
	ts := &k.tags[tag]
	flags, state := k.modelFlags(), ts.state.modelFlags()
	ready := true
	for i := range k.tags {
		ready = ready && k.tags[i].state != fkIdle
	}
	for _, v := range kmodel.Versions {
		missing := flags &^ v.Features()
		if v == kmodel.V6_12 {
			missing |= flags & uapi.UBLK_F_SUPPORT_ZERO_COPY // listed, but ADD_DEV clears it
		}
		if missing != 0 {
			continue
		}
		rules := kmodel.TagRules{Version: v, Flags: flags}
		var res int32
		switch {
		case nr == uapi.UBLK_IO_FETCH_REQ:
			res = rules.Fetch(state, ready, false, addr)
		case nr == uapi.UBLK_IO_COMMIT_AND_FETCH_REQ && k.batch:
			res = rules.BatchCommit(state, addr)
		case nr == uapi.UBLK_IO_COMMIT_AND_FETCH_REQ:
			res = rules.Commit(state, ts.cur.op, addr)
		case nr == uapi.UBLK_IO_NEED_GET_DATA:
			res = rules.GetData(state)
		}
		if res != 0 {
			k.violate("tag %d: %s refuses io command %#x in state %d with addr %#x: %d", tag, v, nr, ts.state, addr, res)
			return res
		}
	}
	return 0
}

func TestFakeKernelAsksTheModel(t *testing.T) {
	for _, on := range []string{"0", "1"} {
		t.Setenv(kmodel.EnvEnable, on)
		k := newFakeKernel(t, 1, 512)
		if got := k.refusedByModel(0, uapi.UBLK_IO_COMMIT_AND_FETCH_REQ, 1); (got != 0) != (on == "1") {
			t.Fatalf("%s=%s: commit of an idle tag answered %d", kmodel.EnvEnable, on, got)
		}
	}
}
