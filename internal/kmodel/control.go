package kmodel

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/bits"
	"syscall"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

const (
	pageSize      = 4096
	maxDevices    = 1 << 20 // UBLK_MINORS
	maxIODescSize = 256     // UBLK_MAX_IO_DESC_SIZE
	maxShmemBuf   = 1 << 32 // UBLK_SHMEM_BUF_SIZE_MAX
	blockMajor    = 259     // what GET_PARAMS reports in devt; any number would do
	charMajor     = 240
)

// control is ublk_ctrl_uring_cmd. Caller holds k.mu; h is the driver's copy of
// the command header and buf the user memory at h.Addr.
func (k *Kernel) control(c *call, op uint32, h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	if t := op >> 8 & 0xff; t != 'u' {
		return neg(syscall.EOPNOTSUPP)
	}
	if op == uapi.UBLK_U_CMD_GET_FEATURES && !k.cfg.NoGetFeatures {
		if h.Len != uapi.UBLK_FEATURES_LEN || buf == nil {
			return neg(syscall.EINVAL)
		}
		features := k.cfg.Features
		if k.cfg.Version == V6_12 {
			features &^= uapi.UBLK_F_SUPPORT_ZERO_COPY
		}
		binary.LittleEndian.PutUint64(buf, features)
		return 0
	}
	nr := op & 0xff
	if nr == uapi.UBLK_CMD_ADD_DEV {
		return k.addDev(h, buf)
	}
	d := k.devs[h.DevID]
	if d == nil || int32(h.DevID) < 0 {
		return neg(syscall.ENODEV)
	}
	d.get()
	if nr == uapi.UBLK_CMD_DEL_DEV || nr == uapi.UBLK_CMD_DEL_DEV_ASYNC {
		if errno := k.permission(d, nr, &h, &buf); errno != 0 {
			d.put()
			return neg(errno)
		}
		return k.delDev(c, d, nr == uapi.UBLK_CMD_DEL_DEV)
	}
	defer d.put()
	if errno := k.permission(d, nr, &h, &buf); errno != 0 {
		return neg(errno)
	}
	v := k.cfg.Version
	switch nr {
	case uapi.UBLK_CMD_START_DEV:
		return k.startDev(c, d, h)
	case uapi.UBLK_CMD_STOP_DEV:
		k.stopDev(d, "stop")
		return 0
	case uapi.UBLK_CMD_GET_DEV_INFO, uapi.UBLK_CMD_GET_DEV_INFO2:
		return k.getDevInfo(d, h, buf)
	case uapi.UBLK_CMD_GET_QUEUE_AFFINITY:
		return k.getAffinity(d, h, buf)
	case uapi.UBLK_CMD_GET_PARAMS:
		return k.getParams(d, h, buf)
	case uapi.UBLK_CMD_SET_PARAMS:
		return k.setParams(d, h, buf)
	case uapi.UBLK_CMD_START_USER_RECOVERY:
		return k.startRecovery(d)
	case uapi.UBLK_CMD_END_USER_RECOVERY:
		return k.endRecovery(c, d, h)
	}
	switch {
	case nr == uapi.UBLK_CMD_UPDATE_SIZE && v >= V6_19:
		return k.updateSize(d, h)
	case nr == uapi.UBLK_CMD_QUIESCE_DEV && v >= V6_19:
		return k.quiesceDev(d)
	case nr == uapi.UBLK_CMD_TRY_STOP_DEV && v >= V7_4:
		return k.tryStop(d)
	case nr == uapi.UBLK_CMD_REG_BUF && v >= V7_4:
		return k.regBuf(d, buf)
	case nr == uapi.UBLK_CMD_UNREG_BUF && v >= V7_4:
		return k.unregBuf(d, h)
	}
	return neg(k.cfg.UnknownErrno)
}

// permission is ublk_ctrl_uring_cmd_permission.
func (k *Kernel) permission(d *device, nr uint32, h *uapi.UblksrvCtrlCmd, buf *[]byte) syscall.Errno {
	if !d.has(uapi.UBLK_F_UNPRIVILEGED_DEV) {
		if k.cfg.Unprivileged {
			return syscall.EPERM
		}
		if nr != uapi.UBLK_CMD_GET_DEV_INFO2 {
			return 0
		}
	}
	if h.DevPathLen == 0 || h.DevPathLen > unix.PathMax || h.Len < h.DevPathLen {
		return syscall.EINVAL
	}
	newest := uint32(uapi.UBLK_CMD_UNREG_BUF)
	switch k.cfg.Version {
	case V6_12:
		newest = uapi.UBLK_CMD_GET_FEATURES
	case V6_19:
		newest = uapi.UBLK_CMD_QUIESCE_DEV
	}
	if nr > newest || (nr == uapi.UBLK_CMD_DEL_DEV_ASYNC && k.cfg.Version != V7_4) {
		return syscall.EINVAL // not in the mask switch
	}
	path, _, _ := bytes.Cut((*buf)[:h.DevPathLen], []byte{0})
	if string(path) != uapi.UblkDevicePath(d.info.DevID) {
		return syscall.EPERM // another device's node
	}
	h.Len -= h.DevPathLen
	*buf = (*buf)[h.DevPathLen:]
	return 0
}

// addDev is ublk_ctrl_add_dev.
func (k *Kernel) addDev(h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	v := k.cfg.Version
	var info uapi.UblksrvCtrlDevInfo
	if h.Len < 64 || buf == nil || h.QueueID != 0xffff || uapi.Unmarshal(buf, &info) != nil {
		return neg(syscall.EINVAL)
	}
	if info.QueueDepth == 0 || info.QueueDepth > uapi.UBLK_MAX_QUEUE_DEPTH ||
		info.NrHwQueues == 0 || int(info.NrHwQueues) > uapi.UBLK_MAX_NR_QUEUES {
		return neg(syscall.EINVAL)
	}
	if !k.cfg.Unprivileged {
		info.Flags &^= uapi.UBLK_F_UNPRIVILEGED_DEV
	} else if info.Flags&uapi.UBLK_F_UNPRIVILEGED_DEV == 0 {
		return neg(syscall.EPERM)
	}
	if errno := addFlags(v, &info); errno != 0 {
		return neg(errno)
	}
	if h.DevID != info.DevID || (h.DevID != ^uint32(0) && h.DevID >= maxDevices) {
		return neg(syscall.EINVAL)
	}
	k.waitFor(func() bool { return !k.ctlLocked })
	id := info.DevID
	if id == ^uint32(0) {
		for id = 0; k.devs[id] != nil; id++ {
		}
	} else if k.devs[id] != nil {
		return neg(syscall.EEXIST)
	}
	info.DevID = id
	if v == V7_4 {
		info.State = uapi.UBLK_S_DEV_DEAD
		info.UblksrvPID = -1
	}
	info.Flags &= k.cfg.Features
	info.Flags |= uapi.UBLK_F_CMD_IOCTL_ENCODE | uapi.UBLK_F_URING_CMD_COMP_IN_TASK
	if v >= V6_19 {
		info.Flags |= uapi.UBLK_F_PER_IO_DAEMON | uapi.UBLK_F_BUF_REG_OFF_DAEMON
	}
	if v == V7_4 {
		info.Flags |= uapi.UBLK_F_SAFE_STOP_DEV
		if info.Flags&uapi.UBLK_F_BATCH_IO != 0 {
			info.Flags &^= uapi.UBLK_F_PER_IO_DAEMON | uapi.UBLK_F_NEED_GET_DATA
		}
	}
	copiesItself := uint64(uapi.UBLK_F_USER_COPY)
	if v >= V6_19 {
		copiesItself |= uapi.UBLK_F_SUPPORT_ZERO_COPY | uapi.UBLK_F_AUTO_BUF_REG
	}
	if info.Flags&copiesItself != 0 {
		info.Flags &^= uapi.UBLK_F_NEED_GET_DATA
	}
	if info.Flags&uapi.UBLK_F_ZONED != 0 && info.Flags&copiesItself&^uapi.UBLK_F_AUTO_BUF_REG == 0 {
		return neg(syscall.EINVAL)
	}
	if v == V6_12 {
		info.Flags &^= uapi.UBLK_F_SUPPORT_ZERO_COPY
	}
	info.NrHwQueues = uint16(min(int(info.NrHwQueues), k.cfg.NrCPUs))
	info.MaxIOBufBytes &^= pageSize - 1
	info.OwnerUID, info.OwnerGID = uint32(unix.Getuid()), uint32(unix.Getgid())
	d, err := k.newDevice(info)
	if err != nil {
		return neg(syscall.ENOMEM)
	}
	if !k.take("add", d) {
		return neg(syscall.ENOMEM)
	}
	k.devs[id] = d
	copy(buf, uapi.Marshal(&info))
	return 0
}

// addFlags is ADD_DEV's checks of the requested features.
func addFlags(v Version, info *uapi.UblksrvCtrlDevInfo) syscall.Errno {
	f := info.Flags
	if v >= V6_19 {
		switch f & (uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_REISSUE | uapi.UBLK_F_USER_RECOVERY_FAIL_IO) {
		case 0, uapi.UBLK_F_USER_RECOVERY, uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_REISSUE,
			uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_FAIL_IO:
		default:
			return syscall.EINVAL
		}
		if f&uapi.UBLK_F_QUIESCE != 0 && f&uapi.UBLK_F_USER_RECOVERY == 0 {
			return syscall.EINVAL
		}
	}
	if f&uapi.UBLK_F_UNPRIVILEGED_DEV != 0 {
		info.Flags &^= uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_REISSUE
		bad := uint64(uapi.UBLK_F_USER_COPY)
		if v >= V6_19 {
			bad |= uapi.UBLK_F_SUPPORT_ZERO_COPY | uapi.UBLK_F_AUTO_BUF_REG
		}
		if f&bad != 0 {
			return syscall.EINVAL
		}
	}
	if v < V7_4 {
		return 0
	}
	if f&uapi.UBLK_F_INTEGRITY != 0 && f&uapi.UBLK_F_USER_COPY == 0 {
		return syscall.EINVAL
	}
	if f&uapi.UBLK_F_IO_DESC_SIZE == 0 {
		info.IODescSize = 24
	} else if info.IODescSize < 24 || info.IODescSize%8 != 0 || info.IODescSize > maxIODescSize {
		return syscall.EINVAL
	}
	return 0
}

func (k *Kernel) newDevice(info uapi.UblksrvCtrlDevInfo) (*device, error) {
	mem, err := unix.MemfdCreate("ublkc-model", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	d := &device{k: k, info: info, params: make([]byte, k.cfg.ParamsSize), refs: 1, mem: mem, bufs: map[int32]bool{}}
	desc := uint16(24)
	if d.has(uapi.UBLK_F_IO_DESC_SIZE) {
		desc = info.IODescSize
	}
	err = unix.Ftruncate(mem, uapi.UBLKSRV_IO_BUF_OFFSET+uapi.UBLKSRV_IO_BUF_TOTAL_SIZE)
	for i := uint16(0); err == nil && i < info.NrHwQueues; i++ {
		q := &hwQueue{id: i, tags: make([]tag, info.QueueDepth)}
		q.desc, err = unix.Mmap(mem, uapi.CmdBufMmapOffset(i, desc, pageSize),
			int(uapi.CmdBufSize(info.QueueDepth, desc, pageSize)), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
		d.queues = append(d.queues, q)
	}
	if err != nil {
		_ = unix.Close(mem)
		return nil, err
	}
	return d, nil
}

// startDev is ublk_ctrl_start_dev.
func (k *Kernel) startDev(c *call, d *device, h uapi.UblksrvCtrlCmd) int32 {
	v := k.cfg.Version
	pid := int32(h.Data)
	if pid <= 0 || d.paramTypes()&uapi.UBLK_PARAM_TYPE_BASIC == 0 {
		return neg(syscall.EINVAL)
	}
	if !k.waitInterruptible(c, d.devReady) {
		return neg(syscall.EINTR)
	}
	d.lock()
	defer d.unlock()
	if v >= V6_19 && d.tgid != pid {
		return neg(syscall.EINVAL)
	}
	if d.info.State == uapi.UBLK_S_DEV_LIVE || d.used {
		return neg(syscall.EEXIST)
	}
	if v == V7_4 && (d.stopping || d.canceling) {
		return neg(syscall.EBUSY)
	}
	if !k.setState("start", d, uapi.UBLK_S_DEV_LIVE) {
		return 0
	}
	d.info.UblksrvPID = pid
	d.disk = &disk{refs: 1}
	d.used = true
	d.get()
	return 0
}

// stopDev is ublk_ctrl_stop_dev.
func (k *Kernel) stopDev(d *device, transition string) {
	if d.disk != nil && !k.allows(transition) {
		return
	}
	switch k.cfg.Version {
	case V6_12:
		k.stopDev612(d, transition)
		k.cancelWorkSync(d, "stop_work")
		k.cancelWorkSync(d, "quiesce_work")
	case V6_19:
		d.lock()
		k.stopUnlocked(d, transition)
		d.unlock()
		d.cancelDev()
	case V7_4:
		d.lock()
		k.stopUnlocked(d, transition)
		c := d.char
		if c != nil {
			c.cmds++ // the file reference that holds off the release
			d.stopping = true
		}
		d.unlock()
		if c != nil {
			d.cancelDev()
			c.cmds--
			c.maybeRelease()
		}
	}
}

// tryStop is ublk_ctrl_try_stop_dev.
func (k *Kernel) tryStop(d *device) int32 {
	if d.disk == nil {
		return neg(syscall.ENODEV)
	}
	if d.disk.openers > 0 {
		return neg(syscall.EBUSY)
	}
	k.stopDev(d, "try-stop")
	return 0
}

// delDev is ublk_ctrl_del_dev. It consumes the command's reference.
func (k *Kernel) delDev(c *call, d *device, wait bool) int32 {
	id := d.info.DevID
	ctl := k.cfg.Version != V7_4
	if ctl {
		k.waitFor(func() bool { return !k.ctlLocked })
		k.ctlLocked = true
	}
	if !d.deleted {
		if !ctl {
			d.deleted = true
		}
		k.stopDev(d, "stop")
		if k.take("delete", d) {
			d.unlinked = true
			d.put()
		}
		d.deleted = true
	}
	d.put()
	if ctl {
		k.ctlLocked = false
		k.cond.Broadcast()
	}
	if wait && !k.waitInterruptible(c, func() bool { return k.devs[id] == nil }) {
		return neg(syscall.EINTR)
	}
	return 0
}

// getDevInfo is ublk_ctrl_get_dev_info. From v6.19 (and v6.18.71) the pid is
// looked up, so a dead server reads as -1 while the state may still be LIVE.
func (k *Kernel) getDevInfo(d *device, h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	if h.Len < 64 || buf == nil {
		return neg(syscall.EINVAL)
	}
	info := d.info
	if k.cfg.Version >= V6_19 && k.procs[info.UblksrvPID] == nil {
		if info.UblksrvPID <= 0 || k.take("owner-gone", d) {
			info.UblksrvPID = -1
		}
	}
	copy(buf, uapi.Marshal(&info))
	return 0
}

func (k *Kernel) getAffinity(d *device, h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	if int(h.Len)*8 < k.cfg.NrCPUs || h.Len%8 != 0 || buf == nil || h.Data >= uint64(d.info.NrHwQueues) {
		return neg(syscall.EINVAL)
	}
	clear(buf)
	for cpu := 0; cpu < k.cfg.NrCPUs; cpu++ {
		if uint64(cpu)%uint64(d.info.NrHwQueues) == h.Data {
			buf[cpu/8] |= 1 << (cpu % 8)
		}
	}
	return 0
}

func (d *device) paramTypes() uint32 { return binary.LittleEndian.Uint32(d.params[4:8]) }

func (d *device) setParamTypes(t uint32) { binary.LittleEndian.PutUint32(d.params[4:8], t) }

// getParams is ublk_ctrl_get_params.
func (k *Kernel) getParams(d *device, h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	if h.Len <= 8 || buf == nil {
		return neg(syscall.EINVAL)
	}
	n := int(binary.LittleEndian.Uint32(buf))
	if n > int(h.Len) || n == 0 {
		return neg(syscall.EINVAL)
	}
	d.lock()
	defer d.unlock()
	devt := [4]uint32{charMajor, d.info.DevID, 0, 0}
	if d.disk != nil {
		devt[2], devt[3] = blockMajor, d.info.DevID
	}
	for i, v := range devt {
		binary.LittleEndian.PutUint32(d.params[60+4*i:], v)
	}
	d.setParamTypes(d.paramTypes() | uapi.UBLK_PARAM_TYPE_DEVT)
	copy(buf[:min(n, k.cfg.ParamsSize)], d.params)
	return 0
}

// setParams is ublk_ctrl_set_params.
func (k *Kernel) setParams(d *device, h uapi.UblksrvCtrlCmd, buf []byte) int32 {
	if h.Len <= 8 || buf == nil {
		return neg(syscall.EINVAL)
	}
	n := int(binary.LittleEndian.Uint32(buf))
	if n > int(h.Len) || n == 0 || binary.LittleEndian.Uint32(buf[4:]) == 0 {
		return neg(syscall.EINVAL)
	}
	d.lock()
	defer d.unlock()
	if (k.cfg.Version == V6_12 && d.info.State == uapi.UBLK_S_DEV_LIVE) || (k.cfg.Version != V6_12 && d.used) {
		return neg(syscall.EACCES)
	}
	if !k.take("set-params", d) {
		return 0
	}
	copy(d.params, buf[:min(n, k.cfg.ParamsSize)])
	d.setParamTypes(d.paramTypes() & k.cfg.ParamTypes)
	if !k.validParams(d) {
		if k.cfg.Version == V7_4 {
			clear(d.params)
		}
		d.setParamTypes(0)
		return neg(syscall.EINVAL)
	}
	return 0
}

// validParams is ublk_validate_params.
func (k *Kernel) validParams(d *device) bool {
	img := make([]byte, uapi.UblkParamsSize)
	copy(img, d.params)
	binary.LittleEndian.PutUint32(img, uapi.UblkParamsSize)
	var p uapi.UblkParams
	if err := uapi.UnmarshalParamsResponse(img, &p); err != nil {
		k.violate("params do not decode: %v", err)
		return false
	}
	pow2 := func(v uint64) bool { return bits.OnesCount64(v) == 1 }
	v74, zoned, b := k.cfg.Version == V7_4, d.has(uapi.UBLK_F_ZONED), p.Basic
	if !p.HasBasic() || p.HasDevt() || p.HasZoned() != zoned ||
		b.LogicalBSShift < 9 || b.LogicalBSShift > 12 || b.LogicalBSShift > b.PhysicalBSShift ||
		b.MaxSectors > d.info.MaxIOBufBytes>>9 || (zoned && b.ChunkSectors == 0) {
		return false
	}
	if v74 && (b.PhysicalBSShift > 28 || b.IOMinShift > 28 || b.IOOptShift > 28 || b.MaxSectors < pageSize>>9 ||
		(zoned && !pow2(uint64(b.ChunkSectors)))) {
		return false
	}
	if p.HasDiscard() && ((p.Discard.MaxDiscardSectors != 0 && p.Discard.MaxDiscardSegments != 1) ||
		p.Discard.DiscardGranularity == 0) {
		return false
	}
	if zoned {
		zones := b.DevSectors / uint64(b.ChunkSectors)
		if p.Zoned.MaxZoneAppendSectors == 0 || uint64(p.Zoned.MaxActiveZones) > zones || uint64(p.Zoned.MaxOpenZones) > zones {
			return false
		}
		if !v74 {
			return true // v6.x returns here, before the later parameter types
		}
	}
	if p.HasDMAAlign() && (p.DMA.Alignment >= pageSize || !pow2(uint64(p.DMA.Alignment)+1)) {
		return false
	}
	if s := p.Seg; p.HasSegment() &&
		(!pow2(s.SegBoundaryMask+1) || s.SegBoundaryMask+1 < pageSize || s.MaxSegmentSize < pageSize) {
		return false
	}
	if g := p.Integrity; p.HasIntegrity() {
		tuple, ok := map[uint8]int{uapi.LBMD_PI_CSUM_NONE: 0, uapi.LBMD_PI_CSUM_IP: 8, uapi.LBMD_PI_CSUM_CRC16_T10DIF: 8,
			uapi.LBMD_PI_CSUM_CRC64_NVME: 16}[g.CsumType]
		if !ok || !d.has(uapi.UBLK_F_INTEGRITY) || g.Flags&^(uapi.LBMD_PI_CAP_INTEGRITY|uapi.LBMD_PI_CAP_REFTAG) != 0 ||
			g.MetadataSize == 0 || (g.CsumType == uapi.LBMD_PI_CSUM_NONE && g.Flags&uapi.LBMD_PI_CAP_REFTAG != 0) ||
			int(g.PIOffset)+tuple > int(g.MetadataSize) || g.IntervalExp < 9 || g.IntervalExp > b.LogicalBSShift {
			return false
		}
	}
	return true
}

// startRecovery is ublk_ctrl_start_recovery.
func (k *Kernel) startRecovery(d *device) int32 {
	d.lock()
	defer d.unlock()
	if !d.has(uapi.UBLK_F_USER_RECOVERY) {
		return neg(syscall.EINVAL)
	}
	if k.cfg.Version == V6_12 && !anyQueueReady(d) {
		return neg(syscall.EINVAL)
	}
	if d.open || !d.recoverable() {
		return neg(syscall.EBUSY)
	}
	if !k.take("recovery-start", d) {
		return 0
	}
	switch k.cfg.Version {
	case V6_12:
		d.resetChar()
		for _, q := range d.queues {
			q.canceling = false
			for i := range q.tags {
				q.tags[i].flags = 0
			}
		}
		d.completed = false
	case V6_19:
		d.completed = false
	}
	return 0
}

func anyQueueReady(d *device) bool {
	for _, q := range d.queues {
		if q.ready() {
			return true
		}
	}
	return false
}

// endRecovery is ublk_ctrl_end_recovery.
func (k *Kernel) endRecovery(c *call, d *device, h uapi.UblksrvCtrlCmd) int32 {
	if !k.waitInterruptible(c, d.devReady) {
		return neg(syscall.EINTR)
	}
	d.lock()
	defer d.unlock()
	if k.cfg.Version >= V6_19 && d.tgid != int32(h.Data) {
		return neg(syscall.EINVAL)
	}
	if !d.has(uapi.UBLK_F_USER_RECOVERY) {
		return neg(syscall.EINVAL)
	}
	if !d.recoverable() || (k.cfg.Version == V7_4 && d.canceling) {
		return neg(syscall.EBUSY)
	}
	if !k.setState("recovery", d, uapi.UBLK_S_DEV_LIVE) {
		return 0
	}
	d.info.UblksrvPID = int32(h.Data)
	d.quiesced = false
	d.kickRequeue()
	return 0
}

// updateSize is ublk_ctrl_set_size.
func (k *Kernel) updateSize(d *device, h uapi.UblksrvCtrlCmd) int32 {
	d.lock()
	defer d.unlock()
	if d.disk == nil {
		return neg(syscall.ENODEV)
	}
	if k.take("resize", d) {
		binary.LittleEndian.PutUint64(d.params[24:], h.Data)
	}
	return 0
}

// quiesceDev is ublk_ctrl_quiesce_dev. Its wait for an idle request counts
// allocated requests that are not started; the model never has any, so it
// never times out.
func (k *Kernel) quiesceDev(d *device) int32 {
	if !d.has(uapi.UBLK_F_QUIESCE) {
		return neg(syscall.EOPNOTSUPP)
	}
	d.lock()
	if d.disk == nil || d.info.State == uapi.UBLK_S_DEV_DEAD {
		d.unlock()
		return neg(syscall.ENODEV)
	}
	if d.info.State == uapi.UBLK_S_DEV_LIVE && k.take("quiesce", d) {
		d.setCanceling(true)
	}
	d.unlock()
	d.cancelDev()
	return 0
}

// regBuf is ublk_ctrl_reg_buf.
func (k *Kernel) regBuf(d *device, buf []byte) int32 {
	if !d.has(uapi.UBLK_F_SHMEM_ZC) {
		return neg(syscall.EOPNOTSUPP)
	}
	if buf == nil {
		return neg(syscall.EFAULT)
	}
	img := make([]byte, 24)
	copy(img, buf)
	var reg uapi.UblkShmemBufReg
	if err := uapi.Unmarshal(img, &reg); err != nil {
		return neg(syscall.EFAULT)
	}
	if reg.Flags&^uapi.UBLK_SHMEM_BUF_READ_ONLY != 0 || reg.Reserved != 0 || reg.Len == 0 ||
		reg.Len > maxShmemBuf || reg.Len%pageSize != 0 || reg.Addr%pageSize != 0 {
		return neg(syscall.EINVAL)
	}
	idx := int32(0)
	for d.bufs[idx] {
		idx++
	}
	if k.take("reg-buf", d) {
		d.bufs[idx] = true
	}
	return idx
}

// unregBuf is ublk_ctrl_unreg_buf.
func (k *Kernel) unregBuf(d *device, h uapi.UblksrvCtrlCmd) int32 {
	idx := int32(h.Data)
	switch {
	case !d.has(uapi.UBLK_F_SHMEM_ZC):
		return neg(syscall.EOPNOTSUPP)
	case idx < 0 || idx > 0xffff:
		return neg(syscall.EINVAL)
	case !d.bufs[idx]:
		return neg(syscall.ENOENT)
	}
	if k.take("unreg-buf", d) {
		delete(d.bufs, idx)
	}
	return 0
}

var errNotModelled = errors.New("kmodel: io_uring operation not modelled")
