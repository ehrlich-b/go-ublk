package ublk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Features is a set of kernel ublk features (UBLK_F_* bits).
type Features uint64

// The ublk features, with the kernel release that introduced each.
const (
	FeatureZeroCopy        Features = uapi.UBLK_F_SUPPORT_ZERO_COPY      // 6.15 (functional)
	FeatureCompInTask      Features = uapi.UBLK_F_URING_CMD_COMP_IN_TASK // 6.0, inert since 6.5
	FeatureNeedGetData     Features = uapi.UBLK_F_NEED_GET_DATA          // 6.0
	FeatureUserRecovery    Features = uapi.UBLK_F_USER_RECOVERY          // 6.1
	FeatureRecoveryReissue Features = uapi.UBLK_F_USER_RECOVERY_REISSUE  // 6.1
	FeatureUnprivileged    Features = uapi.UBLK_F_UNPRIVILEGED_DEV       // 6.3
	FeatureIoctlEncode     Features = uapi.UBLK_F_CMD_IOCTL_ENCODE       // 6.4
	FeatureUserCopy        Features = uapi.UBLK_F_USER_COPY              // 6.5
	FeatureZoned           Features = uapi.UBLK_F_ZONED                  // 6.6
	FeatureRecoveryFailIO  Features = uapi.UBLK_F_USER_RECOVERY_FAIL_IO  // 6.13
	FeatureUpdateSize      Features = uapi.UBLK_F_UPDATE_SIZE            // 6.16
	FeatureAutoBufReg      Features = uapi.UBLK_F_AUTO_BUF_REG           // 6.16
	FeatureQuiesce         Features = uapi.UBLK_F_QUIESCE                // 6.16
	FeaturePerIODaemon     Features = uapi.UBLK_F_PER_IO_DAEMON          // 6.16
	FeatureBufRegOffDaemon Features = uapi.UBLK_F_BUF_REG_OFF_DAEMON     // 6.17
	FeatureBatchIO         Features = uapi.UBLK_F_BATCH_IO               // 7.0
	FeatureIntegrity       Features = uapi.UBLK_F_INTEGRITY              // 7.0
	FeatureSafeStop        Features = uapi.UBLK_F_SAFE_STOP_DEV          // 7.0
	FeatureNoPartScan      Features = uapi.UBLK_F_NO_AUTO_PART_SCAN      // 7.0
	FeatureSharedMemoryZC  Features = uapi.UBLK_F_SHMEM_ZC               // 7.1
	FeatureIODescSize      Features = uapi.UBLK_F_IO_DESC_SIZE           // 7.3
)

// Has reports whether every feature in f2 is in f.
func (f Features) Has(f2 Features) bool { return f&f2 == f2 }

func (f Features) String() string { return ctrl.FeatureNames(uint64(f)) }

// KernelSupport describes the running kernel's ublk support.
type KernelSupport struct {
	// Features the kernel reports (GET_FEATURES, kernel 6.5+). When Known is
	// false the kernel is too old to say and Features is the 6.0 base set.
	Features Features
	Known    bool
}

// Probe reports what the running kernel's ublk driver supports. It fails if
// /dev/ublk-control cannot be opened (ublk_drv not loaded, or no permission)
// or io_uring is unavailable (some distributions disable it by default with
// the kernel.io_uring_disabled sysctl).
func Probe() (KernelSupport, error) {
	c, err := createController()
	if err != nil {
		return KernelSupport{}, explainControlError(err)
	}
	defer func() { _ = c.Close() }()
	fs, err := c.Features(context.Background())
	if err != nil {
		return KernelSupport{}, err
	}
	return KernelSupport{Features: Features(fs.Flags), Known: fs.Known}, nil
}

// explainControlError adds the usual cause to errors opening the control
// plane.
func explainControlError(err error) error {
	var errno syscall.Errno
	errors.As(err, &errno)
	switch {
	case errno == syscall.ENOENT:
		return fmt.Errorf("%w (is the ublk_drv module loaded? try: modprobe ublk_drv)", err)
	case errno == syscall.EPERM && strings.Contains(err.Error(), "io_uring"):
		// io_uring_setup itself was refused: the RHEL 10 family ships with
		// kernel.io_uring_disabled set. (syscall.EPERM also matches
		// os.ErrPermission, so test the errno itself.)
		return fmt.Errorf("%w (io_uring is disabled: set sysctl kernel.io_uring_disabled=0, "+
			"or 1 with this process in kernel.io_uring_group)", err)
	case errno == syscall.EACCES || errno == syscall.EPERM:
		return fmt.Errorf("%w (creating ublk devices needs root or CAP_SYS_ADMIN, or EnableUnprivileged with udev rules)", err)
	}
	return err
}

// Features reports the features negotiated for this device.
func (d *Device) Features() Features { return Features(d.flags) }

// KernelDeviceState is a device's state as the kernel reports it.
type KernelDeviceState string

const (
	KernelStateDead     KernelDeviceState = "dead"     // created or stopped: no block device
	KernelStateLive     KernelDeviceState = "live"     // serving
	KernelStateQuiesced KernelDeviceState = "quiesced" // server gone, I/O held for Recover
	KernelStateFailIO   KernelDeviceState = "fail-io"  // server gone, I/O failing until Recover
)

// KernelDeviceInfo is what the kernel knows about a ublk device.
type KernelDeviceInfo struct {
	ID         uint32
	State      KernelDeviceState
	Features   Features
	NumQueues  int
	QueueDepth int
	MaxIOSize  int
	ServerPID  int
	OwnerUID   uint32
	OwnerGID   uint32
	Tag        uint64 // DeviceParams.Tag, as stored by the kernel
}

func kernelDeviceInfo(info *uapi.UblksrvCtrlDevInfo) KernelDeviceInfo {
	state := KernelDeviceState(fmt.Sprintf("state-%d", info.State))
	switch info.State {
	case uapi.UBLK_S_DEV_DEAD:
		state = KernelStateDead
	case uapi.UBLK_S_DEV_LIVE:
		state = KernelStateLive
	case uapi.UBLK_S_DEV_QUIESCED:
		state = KernelStateQuiesced
	case uapi.UBLK_S_DEV_FAIL_IO:
		state = KernelStateFailIO
	}
	return KernelDeviceInfo{
		ID: info.DevID, State: state, Features: Features(info.Flags),
		NumQueues: int(info.NrHwQueues), QueueDepth: int(info.QueueDepth),
		MaxIOSize: int(info.MaxIOBufBytes), ServerPID: int(info.UblksrvPID),
		OwnerUID: info.OwnerUID, OwnerGID: info.OwnerGID, Tag: info.UblksrvFlags,
	}
}

// GetDeviceInfo asks the kernel about any ublk device, owned by this process
// or not.
func GetDeviceInfo(id uint32) (KernelDeviceInfo, error) {
	c, err := createController()
	if err != nil {
		return KernelDeviceInfo{}, explainControlError(err)
	}
	defer func() { _ = c.Close() }()
	info, err := c.GetDevInfo(context.Background(), id)
	if err != nil {
		return KernelDeviceInfo{}, fmt.Errorf("device %d: %w", id, err)
	}
	return kernelDeviceInfo(info), nil
}

// KernelInfo is GetDeviceInfo for this device.
func (d *Device) KernelInfo() (KernelDeviceInfo, error) { return GetDeviceInfo(d.ID) }

// FindDevices returns the IDs of the registered devices created with
// DeviceParams.Tag set to tag.
func FindDevices(tag uint64) ([]uint32, error) {
	ids, err := ListDevices()
	if err != nil {
		return nil, err
	}
	var found []uint32
	for _, id := range ids {
		info, err := GetDeviceInfo(id)
		if errors.Is(err, syscall.ENODEV) {
			continue // deleted since the scan
		}
		if err != nil {
			return nil, err
		}
		if info.Tag == tag {
			found = append(found, id)
		}
	}
	return found, nil
}

// Resize changes the device's size (UPDATE_SIZE, kernel 6.16+). The backend
// must already serve the new size. The device must be running.
// A shrink does not drain outstanding requests. Keep the old backing range
// available until all I/O issued against it has completed. If the completion
// is lost, Size reports the last confirmed size and both ranges must remain
// available until the kernel size is known.
func (d *Device) Resize(newSize int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != DeviceStateRunning {
		return fmt.Errorf("device is %s; Resize needs a running device", d.state)
	}
	if !d.Features().Has(FeatureUpdateSize) {
		return fmt.Errorf("%w: the kernel did not grant UPDATE_SIZE (kernel 6.16+)", ErrNotImplemented)
	}
	if newSize <= 0 || newSize%int64(d.blockSize) != 0 {
		return fmt.Errorf("new size %d must be positive and a multiple of the block size %d", newSize, d.blockSize)
	}
	candidate := d.params
	candidate.Size = newSize
	if err := validateParams(&candidate); err != nil {
		return fmt.Errorf("resize: %w", err)
	}
	c, err := createController()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	// The kernel can dispatch requests in the new range before UPDATE_SIZE
	// returns. Widen every queue first, but keep the old range on a shrink
	// until the kernel has accepted it.
	oldLimit := max(d.Size(), d.pendingGrowth)
	if newSize > oldLimit {
		d.setQueueCapacity(newSize)
	}
	if err := c.UpdateSize(context.Background(), d.ID, uint64(newSize/uapi.SectorSize)); err != nil {
		if newSize > oldLimit {
			// A lost completion can still mean the grow took effect. A
			// failed prerequisite GET_DEV_INFO never submitted UPDATE_SIZE.
			var cmd *ctrl.Error
			if errors.As(err, &cmd) && cmd.Op == "UPDATE_SIZE" && cmd.Unreaped {
				d.pendingGrowth = newSize
			} else {
				d.setQueueCapacity(oldLimit)
			}
		}
		return fmt.Errorf("resize device %d: %w", d.ID, err)
	}
	if newSize < oldLimit {
		d.setQueueCapacity(newSize)
	}
	d.pendingGrowth = 0
	d.params.Size = newSize
	d.capacity.Store(newSize)
	return nil
}

func (d *Device) setQueueCapacity(size int64) {
	for _, runner := range d.runners {
		if q, ok := runner.(interface{ SetCapacity(int64) }); ok {
			q.SetCapacity(size)
		}
	}
}

// quiesceTimeout bounds QUIESCE_DEV in Detach: how long in-flight I/O may take
// to drain before the server lets go.
const quiesceTimeout = 30 * time.Second

// drainTimeout bounds how long Detach goes on serving the requests the kernel
// had delivered. It is a variable for tests.
var drainTimeout = 10 * time.Second

// drainQueues serves what the kernel has delivered, for at most drainTimeout.
// What is still unserved then is left to the kernel, which fails it.
func (d *Device) drainQueues() {
	var draining []interface{ Wait(time.Duration) bool }
	for _, q := range d.runners {
		if q, ok := q.(interface {
			Drain()
			Wait(time.Duration) bool
		}); ok {
			q.Drain()
			draining = append(draining, q)
		}
	}
	deadline := time.Now().Add(drainTimeout)
	for _, q := range draining {
		if !q.Wait(time.Until(deadline)) {
			if d.options != nil && d.options.Logger != nil {
				d.options.Logger.Printf("Device %s: Detach stopped serving delivered requests after %v", d.Path, drainTimeout)
			}
			return // abandoning the queues ends the drain
		}
	}
}

// Detach lets go of a running device without deleting it, for a zero-downtime
// server upgrade: the block device stays, applications keep it open, and a new
// process takes over with Recover. The device must have been created with a
// RecoveryMode. On kernels with QUIESCE (6.16+) new dispatch is stopped
// first, except on BatchIO devices. With RecoveryQueue or RecoveryFailIO the
// requests already delivered are then served, for up to 10 seconds; the kernel
// fails what is still unserved after that. With RecoveryReissue requests not
// yet looked at are left for the next server. Without QUIESCE (before 6.16, on
// BatchIO devices, or if QUIESCE_DEV fails) requests the server holds in a
// handler are still completed, but one it has not looked at yet is reissued or
// failed by the kernel, by the same modes. A handler that does not return
// makes Detach report that its queue did not exit.
//
// Detach also lets go of a failed device (Done closed, Err not nil), which is
// how a server keeps one for its successor: Close would delete it. Nothing is
// drained then, as after a crash.
//
// After Detach, Close only releases the Device; it does not delete the kernel
// device.
func (d *Device) Detach() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != DeviceStateRunning {
		return fmt.Errorf("device is %s; Detach needs a running device", d.state)
	}
	if !d.Features().Has(FeatureUserRecovery) {
		return fmt.Errorf("Detach needs a device created with a RecoveryMode")
	}
	d.leaving.Store(true)
	close(d.unwatch)

	// Not on batch devices: before 7.3-rc3 (stable 7.2.7, "ublk: clear
	// force_abort in ublk_queue_reset_io_flags()") QUIESCE_DEV leaves a
	// batch queue failing I/O across the handoff. Without it the kernel
	// requeues what is outstanding once we let go, as after a crash.
	// Nor on failed ones: QUIESCE_DEV waits for an idle tag in every queue, and
	// the queue that died may never have one again.
	if d.Err() == nil && d.Features().Has(FeatureQuiesce) && !d.Features().Has(FeatureBatchIO) {
		// Best effort: if it fails (EBUSY when no queue goes idle in time),
		// the kernel still requeues or fails what is outstanding once we let
		// go.
		if c, err := createController(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), quiesceTimeout+5*time.Second)
			// With RecoveryReissue there is nothing to drain: the kernel gives
			// what we have not looked at to the next server.
			if c.QuiesceDev(ctx, d.ID, quiesceTimeout) == nil && d.flags&uapi.UBLK_F_USER_RECOVERY_REISSUE == 0 {
				// The driver dispatches nothing new now, but it quiesces
				// without waiting for the requests we already have. Serve
				// those before letting go.
				d.drainQueues()
			}
			cancel()
			_ = c.Close()
		}
	}
	// QUIESCE_DEV stops the kernel dispatching new requests and aborts the
	// fetches that were idle, but a request a handler still holds gets a fresh
	// fetch when it commits, which nothing aborts. So the engines are always
	// abandoned (after a successful quiesce they were told to drain, above):
	// they commit what handlers hold, then close their rings,
	// cancelling whatever fetches remain. Without QUIESCE (before 6.16) a
	// request fetched meanwhile is requeued (RecoveryReissue) or failed by the
	// kernel once this process lets go.
	err := d.abandonQueues()
	d.state = DeviceStateDetached
	d.finish(nil)
	if err != nil {
		return fmt.Errorf("device detached, but %w", err)
	}
	return nil
}

// recoverWait bounds how long Recover waits for the previous server to be
// gone (START_USER_RECOVERY returns EBUSY until the kernel has released its
// /dev/ublkcN, which happens asynchronously after that process exits). Older
// drivers, v6.12's among them, notice a server that died with every tag of its
// queues in use only when one of those requests times out, which the block
// layer does after 30 seconds by default; the wait has to outlast that.
const recoverWait = time.Minute

// lateQuiesceWait is how long Recover pauses between START_USER_RECOVERY and
// its first FETCH_REQ on drivers from before 6.16. Those quiesce a device from
// a work item (v6.12 ublk_drv.c:1493) that can still be pending when
// START_USER_RECOVERY succeeds, and there is no way to ask. If it runs during
// the pause it finds a quiesced device without commands and does nothing; later
// it would cancel the new server's commands. A work item normally starts within
// milliseconds.
const lateQuiesceWait = 250 * time.Millisecond

// mayQuiesceLate reports whether the driver may have such a work item. Unsure
// means yes: the cost is only the pause.
func mayQuiesceLate(ctx context.Context, c recoveryController) bool {
	features, err := c.GetFeatures(ctx)
	return err != nil || features&uapi.UBLK_F_QUIESCE == 0
}

// recoveryAlreadyStarted explains an EINVAL from START_USER_RECOVERY. The
// drivers from before 6.16 give one for a recoverable device in a single case:
// no queue has been ready since the last START_USER_RECOVERY (v6.12
// ublk_drv.c:2704). So a server started recovering the device and ended before
// it had fetched a queue. That command has done its work, resetting the queues,
// and the next server can carry on after it; the driver will never accept it
// again until one does. If the server got as far as mapping a queue (v6.12
// ublk_drv.c:1332) or fetching part of one, the next one fails there.
func recoveryAlreadyStarted(ctx context.Context, c recoveryController, id uint32, err error) bool {
	if !errors.Is(err, syscall.EINVAL) || !mayQuiesceLate(ctx, c) {
		return false
	}
	info, err := c.GetDevInfo(ctx, id)
	return err == nil && info.Flags&uapi.UBLK_F_USER_RECOVERY != 0 &&
		(info.State == uapi.UBLK_S_DEV_QUIESCED || info.State == uapi.UBLK_S_DEV_FAIL_IO)
}

func deadDeviceError(id uint32) error {
	return fmt.Errorf("device %d is dead (never started, or stopped): delete it and create a new one", id)
}

// recoveryController and the queue hooks isolate recovery's control and data
// plane for device-free tests. Production uses the ordinary controller and queues.
type recoveryController interface {
	Close() error
	GetFeatures(context.Context) (uint64, error)
	GetDevInfo(context.Context, uint32) (*uapi.UblksrvCtrlDevInfo, error)
	GetParams(context.Context, uint32) (*uapi.UblkParams, error)
	StartUserRecovery(context.Context, uint32) error
	EndUserRecovery(context.Context, uint32, int) error
}

var openRecoveryController = func() (recoveryController, error) { return createController() }
var startRecoveryQueues = (*Device).startQueues
var abandonRecoveryQueues = (*Device).abandonQueues

// ErrRecoveryOutcomeUnknown means a published recovery command has not yet
// produced a reliable outcome. Recovery resources remain owned until it does.
var ErrRecoveryOutcomeUnknown = errors.New("recovery command outcome unknown")

// recoveryPending transfers ownership of c (and, for END, d's queues) to a
// reaper. A transport failure cannot establish the kernel's state, even after
// the transport returns, so keep those resources alive in that case.
type recoveryInFlight interface {
	error
	Done() <-chan struct{}
	Result() error
}

// Retain resources indefinitely if the transport cannot provide a verdict.
var recoveryUnknown struct {
	sync.Mutex
	owners []struct {
		c recoveryController
		d *Device
	}
}

func retainUnknownRecovery(c recoveryController, d *Device) {
	recoveryUnknown.Lock()
	defer recoveryUnknown.Unlock()
	recoveryUnknown.owners = append(recoveryUnknown.owners, struct {
		c recoveryController
		d *Device
	}{c, d})
}

func recoveryPending(c recoveryController, d *Device, pending recoveryInFlight) {
	go func() {
		<-pending.Done()
		if recoveryTransportUnknown(pending.Result()) {
			retainUnknownRecovery(c, d)
			return
		}
		if d != nil {
			_ = abandonRecoveryQueues(d)
		}
		_ = c.Close()
	}()
}

func recoveryTransportUnknown(err error) bool {
	var commandErr *ctrl.Error
	return errors.As(err, &commandErr) && commandErr.Unreaped
}

// Recover takes over a device whose server crashed or called Detach, and
// serves it with params' Backend or Handler. The device's geometry and
// features (zero copy, batch I/O, zoned, integrity format) come from the
// kernel; Recover opens the control plane and reads existing device information
// and parameters before validating capacity, but does not start recovery or
// serve backend I/O until validation succeeds. params supplies the backend and
// data-plane options (Inline, Dispatch, ThreadsPerQueue, CPUAffinity). The effective
// size must equal the device's and fit within the backend,
// and it must implement what the device needs (ZeroCopyBackend,
// IntegrityBackend, FUA support when advertised, or a Handler for a zoned device). Shared-memory regions
// stay registered in the kernel until the device is deleted, but the new
// process has no mapping for them, so a SharedMemoryZeroCopy device's
// requests in those regions fail after Recover. Like CreateAndServe, cancelling ctx later
// stops the device gracefully.
func Recover(ctx context.Context, id uint32, params DeviceParams, options *Options) (*Device, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if options == nil {
		options = &Options{}
	}
	if options.Context != nil {
		ctx = options.Context
	}
	configureLogging(options)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c, err := openRecoveryController()
	if err != nil {
		return nil, explainControlError(err)
	}
	owned := true
	defer func() {
		if owned {
			_ = c.Close()
		}
	}()
	info, err := c.GetDevInfo(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("device %d: %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if info.Flags&uapi.UBLK_F_USER_RECOVERY == 0 {
		return nil, fmt.Errorf("device %d was not created with a RecoveryMode", id)
	}
	// Only a quiesced or fail-io device is recovered, and a live one becomes
	// that when its server is gone. A dead one never does.
	if info.State == uapi.UBLK_S_DEV_DEAD {
		return nil, deadDeviceError(id)
	}
	kp, err := c.GetParams(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("device %d: %w", id, err)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Geometry is the kernel's, not the caller's.
	params.NumQueues = int(info.NrHwQueues)
	params.QueueDepth = int(info.QueueDepth)
	params.MaxIOSize = int(info.MaxIOBufBytes)
	params.LogicalBlockSize = 1 << kp.Basic.LogicalBSShift
	params.ReadOnly = kp.Basic.Attrs&uapi.UBLK_ATTR_READ_ONLY != 0
	params.Rotational = kp.Basic.Attrs&uapi.UBLK_ATTR_ROTATIONAL != 0
	params.VolatileCache = kp.Basic.Attrs&uapi.UBLK_ATTR_VOLATILE_CACHE != 0
	params.EnableFUA = kp.Basic.Attrs&uapi.UBLK_ATTR_FUA != 0
	params.EnableUserCopy = info.Flags&uapi.UBLK_F_USER_COPY != 0
	// So are the modes that decide how requests are served, so validation
	// below holds the backend to the device it is taking over.
	params.EnableZeroCopy = info.Flags&uapi.UBLK_F_SUPPORT_ZERO_COPY != 0
	params.BatchIO = info.Flags&uapi.UBLK_F_BATCH_IO != 0
	params.EnableZoned = info.Flags&uapi.UBLK_F_ZONED != 0
	if params.EnableZoned {
		params.Zoned = ZonedParams{
			ZoneSize:          int64(kp.Basic.ChunkSectors) * uapi.SectorSize,
			MaxOpenZones:      kp.Zoned.MaxOpenZones,
			MaxActiveZones:    kp.Zoned.MaxActiveZones,
			MaxZoneAppendSize: int(kp.Zoned.MaxZoneAppendSectors) * uapi.SectorSize,
		}
	}
	params.Integrity = nil
	if info.Flags&uapi.UBLK_F_INTEGRITY != 0 {
		ki := kp.Integrity
		params.Integrity = &IntegrityParams{
			MetadataSize:         int(ki.MetadataSize),
			IntervalSize:         1 << ki.IntervalExp,
			Checksum:             IntegrityCsum(ki.CsumType),
			RefTag:               ki.Flags&uapi.LBMD_PI_CAP_REFTAG != 0,
			PIOffset:             int(ki.PIOffset),
			TagSize:              int(ki.TagSize),
			MaxIntegritySegments: ki.MaxIntegritySegments,
		}
	}
	params.Tag = info.UblksrvFlags
	devSize := int64(kp.Basic.DevSectors) * uapi.SectorSize
	if params.Handler != nil && params.Size == 0 {
		params.Size = devSize
	}
	if err := validateParams(&params); err != nil {
		return nil, err
	}
	if got := params.size(); got != devSize {
		return nil, fmt.Errorf("backend size %d does not match device %d's size %d", got, id, devSize)
	}
	if params.EnableFUA && !fuaHonored(params) {
		return nil, fmt.Errorf("device %d advertises FUA but the recovery backend cannot honor it", id)
	}

	d := newDevice(id, params, options, info.Flags)
	d.capacity.Store(devSize)
	d.descSize = descSizeOf(info)
	d.mu.Lock()
	defer d.mu.Unlock()

	deadline := time.Now().Add(recoverWait)
	for {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		err = c.StartUserRecovery(ctx, id)
		var probe *ctrl.ProbeError
		if errors.As(err, &probe) {
			return nil, fmt.Errorf("START_USER_RECOVERY on device %d: %w", id, err)
		}
		var pending recoveryInFlight
		if errors.As(err, &pending) {
			select {
			case <-pending.Done():
				err = pending.Result()
			default:
				owned = false
				recoveryPending(c, nil, pending)
				return nil, fmt.Errorf("START_USER_RECOVERY on device %d: %w", id, errors.Join(ErrRecoveryOutcomeUnknown, err))
			}
		}
		if recoveryTransportUnknown(err) {
			owned = false
			retainUnknownRecovery(c, nil)
			return nil, fmt.Errorf("START_USER_RECOVERY on device %d: %w", id, errors.Join(ErrRecoveryOutcomeUnknown, err))
		}
		if !errors.Is(err, syscall.EBUSY) || !time.Now().Before(deadline) {
			break
		}
		wait := time.Until(deadline)
		if wait > 50*time.Millisecond {
			wait = 50 * time.Millisecond
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, fmt.Errorf("START_USER_RECOVERY on device %d: %w", id, ctx.Err())
		case <-timer.C:
		}
		// Somebody may have stopped or deleted the device meanwhile, after
		// which it stays EBUSY, or gone, for good.
		now, err := c.GetDevInfo(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("device %d: %w", id, err)
		}
		if now.State == uapi.UBLK_S_DEV_DEAD {
			return nil, deadDeviceError(id)
		}
	}
	resumed := recoveryAlreadyStarted(ctx, c, id, err)
	if err != nil && !resumed {
		return nil, fmt.Errorf("START_USER_RECOVERY on device %d (is its previous server still running?): %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if mayQuiesceLate(ctx, c) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lateQuiesceWait):
		}
	}
	if err := startRecoveryQueues(d); err != nil {
		if errors.Is(err, syscall.ENOENT) { // no /dev/ublkcN to open
			if _, gone := c.GetDevInfo(ctx, id); errors.Is(gone, syscall.ENODEV) {
				return nil, fmt.Errorf("device %d was deleted while being recovered: %w", id, errors.Join(gone, err))
			}
		}
		if resumed {
			err = fmt.Errorf("device %d may be beyond recovery, because an earlier server ended while recovering it; "+
				"if this persists, delete it and create a new one: %w", id, err)
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = abandonRecoveryQueues(d)
		return nil, err
	}
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	err = c.EndUserRecovery(sctx, id, os.Getpid())
	var probe *ctrl.ProbeError
	if errors.As(err, &probe) {
		_ = abandonRecoveryQueues(d)
		return nil, fmt.Errorf("END_USER_RECOVERY on device %d: %w", id, err)
	}
	var pending recoveryInFlight
	if errors.As(err, &pending) {
		select {
		case <-pending.Done():
			err = pending.Result()
		default:
			owned = false
			recoveryPending(c, d, pending)
			return nil, fmt.Errorf("END_USER_RECOVERY on device %d: %w", id, errors.Join(ErrRecoveryOutcomeUnknown, err))
		}
	}
	if recoveryTransportUnknown(err) {
		owned = false
		retainUnknownRecovery(c, d)
		return nil, fmt.Errorf("END_USER_RECOVERY on device %d: %w", id, errors.Join(ErrRecoveryOutcomeUnknown, err))
	}
	if err != nil {
		_ = abandonRecoveryQueues(d) // Keep the recovery failure as the primary error.
		return nil, fmt.Errorf("END_USER_RECOVERY on device %d: %w", id, err)
	}
	d.state = DeviceStateRunning
	d.watch(ctx)
	if options.Logger != nil {
		options.Logger.Printf("Device %s recovered with %d queues", d.Path, d.queues)
	}
	return d, nil
}

// RegisterSharedMemory registers mem for shared-memory zero copy (the device
// needs DeviceParams.SharedMemoryZeroCopy; kernel 7.1+). mem must be
// page-aligned shared memory — typically an mmap of a memfd or hugetlbfs file
// that the applications using the device also map. An O_DIRECT request whose
// pages all lie in one registered region then reaches the handler with
// FlagSharedMemory and Request.Data pointing into mem: neither side copies.
// readOnly pins the pages without write access (for a write-sealed memfd);
// only writes can then match. The memory must stay mapped until
// UnregisterSharedMemory returns. Returns the region's index.
func (d *Device) RegisterSharedMemory(mem []byte, readOnly bool) (uint16, error) {
	if !d.Features().Has(FeatureSharedMemoryZC) {
		return 0, fmt.Errorf("%w: the device was not created with SharedMemoryZeroCopy (kernel 7.1+)", ErrNotImplemented)
	}
	if len(mem) == 0 {
		return 0, fmt.Errorf("empty region")
	}
	c, err := createController()
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close() }()
	var flags uint32
	if readOnly {
		flags = uapi.UBLK_SHMEM_BUF_READ_ONLY
	}
	addr := uintptr(unsafe.Pointer(&mem[0]))
	idx, err := c.RegBuf(context.Background(), d.ID, addr, uint64(len(mem)), flags)
	if err != nil {
		return 0, fmt.Errorf("register shared memory: %w", err)
	}
	d.shmem.Add(idx, mem)
	return idx, nil
}

// UnregisterSharedMemory unregisters a region registered with
// RegisterSharedMemory. The kernel freezes the device's queue while it does,
// so no request is using the region afterwards.
func (d *Device) UnregisterSharedMemory(index uint16) error {
	c, err := createController()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := c.UnregBuf(context.Background(), d.ID, index); err != nil {
		return fmt.Errorf("unregister shared memory %d: %w", index, err)
	}
	d.shmem.Remove(index)
	return nil
}
