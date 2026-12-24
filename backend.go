package ublk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"ublk.ehrlich.dev/go-ublk/internal/constants"
	"ublk.ehrlich.dev/go-ublk/internal/ctrl"
	"ublk.ehrlich.dev/go-ublk/internal/logging"
	"ublk.ehrlich.dev/go-ublk/internal/queue"
	"ublk.ehrlich.dev/go-ublk/internal/uapi"
	"ublk.ehrlich.dev/go-ublk/internal/uring"
)

// Device represents a ublk block device
type Device struct {
	// ID is the device ID assigned by the kernel
	ID uint32

	// Path is the path to the block device (e.g., "/dev/ublkb0")
	Path string

	// CharPath is the path to the character device (e.g., "/dev/ublkc0")
	CharPath string

	// Backend is the backend implementation (nil when the device was
	// created with a Handler)
	Backend Backend

	mu             sync.Mutex
	state          DeviceState
	capacity       atomic.Int64 // last size confirmed by the kernel
	pendingGrowth  int64        // larger queue limit if UPDATE_SIZE lost its reply
	queues         int
	depth          int
	blockSize      int
	maxIO          int
	descSize       int    // dev_info.io_desc_size (24 unless UBLK_F_IO_DESC_SIZE)
	flags          uint64 // negotiated UBLK_F_* features
	charFd         int
	runners        []deviceQueue
	startFailed    bool
	startHold      bool // a command may still own the queues
	startNeedsStop bool
	startPending   *startCompletion
	stopPending    *startCompletion
	startCause     error // cancellation or timeout that initiated late cleanup
	lateCleanupErr error // failed-start cleanup history, protected by mu
	autoClose      bool  // CreateAndServe must delete a failed start even after late completion
	startHooks     *startTestHooks
	handler        Handler
	shmem          queue.SharedMemory
	unwatch        chan struct{} // closed to stop the supervisors
	// leaving is set before an orderly stop or detach is asked of the
	// kernel, whose queues may then exit before the request returns; the
	// supervisors must not mistake that for a failure.
	leaving atomic.Bool
	// lateStops counts STOP commands that outlived their caller and whose
	// outcome awaitLateStop is still waiting for. Guarded by mu.
	lateStops int

	// done is closed and err set (at most once) when serving ends.
	doneOnce sync.Once
	done     chan struct{}
	err      error

	params  DeviceParams
	options *Options

	metrics  *Metrics
	observer Observer
}

// DeviceParams contains parameters for creating a ublk device
type DeviceParams struct {
	// Backend provides the storage implementation. Exactly one of Backend and
	// Handler must be set.
	Backend Backend

	// Handler serves raw requests instead of a Backend, with access to every
	// operation and flag the kernel sends (zoned operations, FUA, NOUNMAP, ...)
	// and the ability to complete asynchronously. Size must be set with it.
	Handler Handler

	// Size is the device size in bytes. Required with Handler; with a Backend,
	// zero means Backend.Size(). A positive size may expose a prefix of the
	// backend but must not exceed Backend.Size(). Negative sizes are invalid.
	Size int64

	// Device configuration
	QueueDepth       int // Queue depth per queue (default: 128)
	NumQueues        int // Number of queues (default: number of CPUs)
	LogicalBlockSize int // Logical block size in bytes (default: 512)

	// MaxIOSize is the maximum request size in bytes (default: 1 MiB).
	// It must be page-aligned, at least one page, a multiple of LogicalBlockSize,
	// and no larger than math.MaxInt32. Each queue maps QueueDepth * MaxIOSize
	// bytes, using the capacity returned by the kernel at device creation.
	MaxIOSize int

	// Inline calls the handler on the queue's I/O thread. Use it only for
	// handlers that return promptly. It takes precedence over Dispatch.
	Inline bool

	// Dispatch schedules handlers. The default starts a goroutine for each
	// request. Zero-copy file operations bypass handler scheduling.
	Dispatch DispatchMode

	// Recovery makes the block device survive its server: see RecoveryMode,
	// Device.Detach and Recover.
	Recovery RecoveryMode

	// Feature flags
	EnableZeroCopy     bool // Serve requests zero-copy against a ZeroCopyBackend's file (kernel 6.15+)
	EnableUnprivileged bool // Create the device as an unprivileged user (UBLK_F_UNPRIVILEGED_DEV)
	EnableUserCopy     bool // Move data with pread/pwrite on /dev/ublkcN (UBLK_F_USER_COPY)
	EnableZoned        bool // A zoned block device served by a Handler (kernel 6.6+); see Zoned
	// Deprecated: ioctl-encoded commands are always used; this has no effect.
	EnableIoctlEncode bool

	// Zoned configures a zoned device (EnableZoned). The Handler serves the
	// zone operations (OpZoneOpen ... OpZoneReset, OpZoneAppend with
	// CompleteZoneAppend, OpReportZones with Request.ReportZones). Zoned
	// devices always use user copy.
	Zoned ZonedParams

	// Integrity gives every block integrity metadata (kernel 7.0+, needs
	// CONFIG_BLK_DEV_INTEGRITY). Requests then carry Request.Integrity; a
	// Backend must implement IntegrityBackend. User copy is turned on
	// automatically, as the kernel requires.
	Integrity *IntegrityParams

	// NeedGetData makes the kernel ask for a write's buffer before copying its
	// data (UBLK_F_NEED_GET_DATA). Supported for completeness; it costs a round
	// trip per write and buys nothing with go-ublk's fixed per-tag buffers.
	NeedGetData bool

	// IODescSize requests I/O descriptors larger than the standard 24 bytes
	// (UBLK_F_IO_DESC_SIZE, kernel 7.3+): 24..256, a multiple of 8. The extra
	// bytes reach a Handler as Request.DescriptorExtra. 0 leaves the default.
	IODescSize int

	// SharedMemoryZeroCopy lets the device skip copies for requests whose
	// pages lie in memory registered with Device.RegisterSharedMemory
	// (UBLK_F_SHMEM_ZC, kernel 7.1+): such requests arrive with
	// FlagSharedMemory and Data pointing into that memory. Not with
	// EnableZeroCopy.
	SharedMemoryZeroCopy bool

	// BatchIO fetches and commits requests many at a time per command
	// (UBLK_F_BATCH_IO, kernel 7.0+) instead of one command per request.
	// Not with NeedGetData or ThreadsPerQueue > 1; with EnableZeroCopy it
	// needs automatic buffer registration (6.16+, always true with 7.0).
	BatchIO bool

	// NoPartitionScan stops the kernel scanning the device for a partition
	// table when it starts (UBLK_F_NO_AUTO_PART_SCAN, kernel 7.0+).
	NoPartitionScan bool

	// ThreadsPerQueue splits each queue's tags across this many I/O threads,
	// each with its own io_uring (UBLK_F_PER_IO_DAEMON, kernel 6.16+). 0 or 1
	// means one thread per queue.
	ThreadsPerQueue int

	// SafeStop makes Stop and Close use TRY_STOP_DEV, which refuses
	// (ErrDeviceBusy) while the block device is open, instead of STOP_DEV,
	// which stops it regardless (kernel 7.0+).
	SafeStop bool

	// Tag is stored by the kernel with the device (ublksrv_flags) and returned
	// by GetDeviceInfo, so a restarted process can find its devices with
	// FindDevices. The kernel never interprets it.
	Tag uint64

	// Device attributes
	ReadOnly      bool // Make device read-only: requests that would change it fail with EROFS
	Rotational    bool // Device is rotational (HDD-like)
	VolatileCache bool // Device has volatile cache
	// EnableFUA advertises Force Unit Access. It is honored only with a
	// Handler (which must act on FlagFUA) or a backend implementing
	// FUABackend, or IntegrityFUABackend for an integrity device; otherwise
	// it is ignored and the block layer emulates FUA with a flush instead.
	// Requires VolatileCache. Recover uses the existing device attribute.
	EnableFUA bool

	// Discard parameters (only used if backend implements DiscardBackend)
	DiscardAlignment   uint32 // Discard alignment
	DiscardGranularity uint32 // Discard granularity
	MaxDiscardSectors  uint32 // Max sectors per discard
	MaxDiscardSegments uint16 // Max segments per discard

	// HandlerDiscard and HandlerWriteZeroes advertise discard and
	// write-zeroes for a Handler (a Backend advertises them by implementing
	// DiscardBackend and WriteZeroesBackend).
	HandlerDiscard     bool
	HandlerWriteZeroes bool

	// Optional geometry hints, in bytes; zero derives them from
	// LogicalBlockSize.
	PhysicalBlockSize int
	IOMinSize         int
	IOOptSize         int
	// DMAAlignment is the buffer alignment mask the device needs (kernel
	// 6.15+), e.g. 511 for 512-byte alignment. Zero leaves the default.
	DMAAlignment uint32

	// Advanced options
	DeviceID int32 // Specific device ID to request (-1 for auto)
	// Deprecated: ublk devices have no names; this has no effect.
	DeviceName string
	// CPUAffinity pins queue i's threads to CPUAffinity[i % len]. Empty (the
	// default) pins each queue to the CPUs the kernel routes to it
	// (GET_QUEUE_AFFINITY).
	CPUAffinity []int
}

// ZonedParams describes a zoned device's zones.
type ZonedParams struct {
	// ZoneSize is the size of every zone in bytes: a power of two and a
	// multiple of LogicalBlockSize. The device size must be a multiple of it.
	ZoneSize int64
	// MaxOpenZones and MaxActiveZones limit open and active zones (0: no
	// limit).
	MaxOpenZones, MaxActiveZones uint32
	// MaxZoneAppendSize is the largest zone append in bytes (0: MaxIOSize).
	MaxZoneAppendSize int
}

// IntegrityParams describes per-block integrity metadata
// (UBLK_PARAM_TYPE_INTEGRITY). With a checksum type the kernel's block layer
// generates protection information on write and verifies it on read; the
// server only stores and returns the metadata.
type IntegrityParams struct {
	// MetadataSize is the metadata bytes per interval (required).
	MetadataSize int
	// IntervalSize is the data bytes each metadata entry covers: a power of
	// two from 512 to LogicalBlockSize (0: LogicalBlockSize).
	IntervalSize int
	// Checksum is the protection-information format, IntegrityCsum*.
	Checksum IntegrityCsum
	// RefTag checks the reference tag (the low 32 bits of the block number),
	// as in T10 Type 1 protection; needs a checksum.
	RefTag bool
	// PIOffset is where the protection tuple starts within the metadata.
	PIOffset int
	// TagSize is the size of an application tag, if any.
	TagSize int
	// MaxIntegritySegments limits metadata segments per request (0: none).
	MaxIntegritySegments uint16
}

// IntegrityCsum selects the protection-information checksum.
type IntegrityCsum uint8

const (
	IntegrityCsumNone      IntegrityCsum = uapi.LBMD_PI_CSUM_NONE         // metadata only
	IntegrityCsumIP        IntegrityCsum = uapi.LBMD_PI_CSUM_IP           // IP checksum, 8-byte tuple
	IntegrityCsumCRC16     IntegrityCsum = uapi.LBMD_PI_CSUM_CRC16_T10DIF // T10-DIF CRC16, 8-byte tuple
	IntegrityCsumCRC64NVMe IntegrityCsum = uapi.LBMD_PI_CSUM_CRC64_NVME   // NVMe CRC64, 16-byte tuple
)

// RecoveryMode selects what happens to a device whose server exits without
// deleting it (a crash, or Device.Detach). With any mode but RecoveryNone the
// block device stays, and a new server process takes it over with Recover.
type RecoveryMode int

const (
	// RecoveryNone deletes the device's disk when its server exits; I/O fails.
	RecoveryNone RecoveryMode = iota
	// RecoveryReissue requeues the server's outstanding I/O and holds new I/O
	// until Recover; outstanding requests are reissued to the new server
	// (UBLK_F_USER_RECOVERY | UBLK_F_USER_RECOVERY_REISSUE). The backend may
	// see a write twice, which block semantics allow.
	RecoveryReissue
	// RecoveryQueue fails the server's outstanding I/O but holds new I/O until
	// Recover (UBLK_F_USER_RECOVERY).
	RecoveryQueue
	// RecoveryFailIO fails outstanding and new I/O until Recover
	// (UBLK_F_USER_RECOVERY | UBLK_F_USER_RECOVERY_FAIL_IO, kernel 6.13+).
	RecoveryFailIO
)

func (m RecoveryMode) flags() uint64 {
	switch m {
	case RecoveryReissue:
		return uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_REISSUE
	case RecoveryQueue:
		return uapi.UBLK_F_USER_RECOVERY
	case RecoveryFailIO:
		return uapi.UBLK_F_USER_RECOVERY | uapi.UBLK_F_USER_RECOVERY_FAIL_IO
	}
	return 0
}

func (p *DeviceParams) size() int64 {
	if p.Size > 0 || p.Backend == nil {
		return p.Size
	}
	return p.Backend.Size()
}

// validateParams rejects parameters the kernel or the data plane cannot honor,
// so a caller finds out at creation time rather than from a device that fails
// in a confusing way later.
func validateParams(params *DeviceParams) error {
	if params.Dispatch > DispatchAdaptive {
		return fmt.Errorf("invalid dispatch mode %d", params.Dispatch)
	}
	switch {
	case params.Backend == nil && params.Handler == nil:
		return fmt.Errorf("Backend is nil")
	case params.Backend != nil && params.Handler != nil:
		return fmt.Errorf("set Backend or Handler, not both")
	}
	if params.Size < 0 {
		return fmt.Errorf("Size is %d; must not be negative", params.Size)
	}
	if params.Backend != nil && params.Size > 0 {
		if size := params.Backend.Size(); params.Size > size {
			return fmt.Errorf("Size %d exceeds Backend.Size() %d", params.Size, size)
		}
	}
	// The kernel requires 9 <= logical_bs_shift <= PAGE_SHIFT, i.e. a power of
	// two from one sector up to one page.
	page := os.Getpagesize()
	bs := params.LogicalBlockSize
	if bs < uapi.SectorSize || bs > page || bs&(bs-1) != 0 {
		return fmt.Errorf("LogicalBlockSize is %d; must be a power of two from %d to the page size (%d)",
			bs, uapi.SectorSize, page)
	}
	if params.EnableZeroCopy {
		zc, ok := params.Backend.(ZeroCopyBackend)
		if !ok {
			return fmt.Errorf("EnableZeroCopy needs a Backend that implements ZeroCopyBackend")
		}
		if params.EnableUserCopy || params.NeedGetData || params.EnableUnprivileged {
			return fmt.Errorf("EnableZeroCopy cannot be combined with EnableUserCopy, NeedGetData or EnableUnprivileged")
		}
		fd, base := zc.ZeroCopyFile()
		size := params.size()
		if base < 0 || size < 0 || size > math.MaxInt64-base {
			return fmt.Errorf("ZeroCopyFile has invalid base %d and size %d", base, size)
		}
		var st syscall.Stat_t
		if err := syscall.Fstat(fd, &st); err != nil {
			return fmt.Errorf("ZeroCopyFile: %w", err)
		}
		if st.Mode&syscall.S_IFMT == syscall.S_IFREG && (base > st.Size || size > st.Size-base) {
			return fmt.Errorf("ZeroCopyFile is %d bytes; it must cover base %d + size %d", st.Size, base, size)
		}
	}
	if params.EnableZoned {
		z := params.Zoned
		if params.Handler == nil {
			return fmt.Errorf("EnableZoned needs a Handler: a Backend cannot serve zone operations")
		}
		if z.ZoneSize <= 0 || z.ZoneSize&(z.ZoneSize-1) != 0 || z.ZoneSize%int64(params.LogicalBlockSize) != 0 {
			return fmt.Errorf("Zoned.ZoneSize is %d; must be a power of two and a multiple of LogicalBlockSize", z.ZoneSize)
		}
		if params.Size%z.ZoneSize != 0 {
			return fmt.Errorf("Size %d is not a multiple of Zoned.ZoneSize %d", params.Size, z.ZoneSize)
		}
		if params.EnableZeroCopy || params.EnableUnprivileged {
			return fmt.Errorf("EnableZoned cannot be combined with EnableZeroCopy or EnableUnprivileged")
		}
	}
	if ip := params.Integrity; ip != nil {
		if params.Handler == nil {
			if _, ok := params.Backend.(IntegrityBackend); !ok {
				return fmt.Errorf("integrity needs a Handler or a Backend that implements IntegrityBackend")
			}
		}
		if params.EnableZeroCopy || params.EnableUnprivileged {
			return fmt.Errorf("integrity cannot be combined with EnableZeroCopy or EnableUnprivileged")
		}
		iv := ip.IntervalSize
		if iv == 0 {
			iv = params.LogicalBlockSize
		}
		if ip.MetadataSize < 1 || ip.MetadataSize > 255 || iv < uapi.SectorSize || iv > params.LogicalBlockSize || iv&(iv-1) != 0 {
			return fmt.Errorf("integrity: MetadataSize %d must be 1..255 and IntervalSize %d a power of two from 512 to LogicalBlockSize",
				ip.MetadataSize, iv)
		}
	}
	if d := params.IODescSize; d != 0 && (d < 24 || d > 256 || d%8 != 0) {
		return fmt.Errorf("IODescSize is %d; must be 0, or 24..256 and a multiple of 8", d)
	}
	if params.SharedMemoryZeroCopy && params.EnableZeroCopy {
		return fmt.Errorf("SharedMemoryZeroCopy cannot be combined with EnableZeroCopy")
	}
	if params.BatchIO && (params.NeedGetData || params.ThreadsPerQueue > 1) {
		return fmt.Errorf("BatchIO cannot be combined with NeedGetData or ThreadsPerQueue > 1")
	}
	if params.Recovery < RecoveryNone || params.Recovery > RecoveryFailIO {
		return fmt.Errorf("recovery is %d; not a RecoveryMode", params.Recovery)
	}
	if params.ThreadsPerQueue < 0 {
		return fmt.Errorf("ThreadsPerQueue is %d; must not be negative", params.ThreadsPerQueue)
	}

	for _, g := range []struct {
		name string
		v    int
	}{{"PhysicalBlockSize", params.PhysicalBlockSize}, {"IOMinSize", params.IOMinSize}, {"IOOptSize", params.IOOptSize}} {
		if g.v != 0 && (g.v < bs || g.v&(g.v-1) != 0) {
			return fmt.Errorf("%s is %d; must be 0 or a power of two no smaller than LogicalBlockSize %d", g.name, g.v, bs)
		}
	}

	if params.QueueDepth < 1 || params.QueueDepth > uapi.UBLK_MAX_QUEUE_DEPTH {
		return fmt.Errorf("QueueDepth is %d; must be from 1 to %d",
			params.QueueDepth, uapi.UBLK_MAX_QUEUE_DEPTH)
	}
	if params.NumQueues < 0 || params.NumQueues > uapi.UBLK_MAX_NR_QUEUES {
		return fmt.Errorf("NumQueues is %d; must be from 0 to %d",
			params.NumQueues, uapi.UBLK_MAX_NR_QUEUES)
	}

	// max_sectors is derived from MaxIOSize. ADD_DEV rounds the advertised
	// buffer size down to a page, while completions return a signed byte count.
	if params.MaxIOSize < page {
		return fmt.Errorf("MaxIOSize is %d; must be at least the page size (%d)", params.MaxIOSize, page)
	}
	if params.MaxIOSize%page != 0 {
		return fmt.Errorf("MaxIOSize %d is not a multiple of the page size %d", params.MaxIOSize, page)
	}
	if params.MaxIOSize > math.MaxInt32 {
		return fmt.Errorf("MaxIOSize %d exceeds the signed completion result limit %d",
			params.MaxIOSize, math.MaxInt32)
	}
	if params.MaxIOSize%bs != 0 {
		return fmt.Errorf("MaxIOSize %d is not a multiple of LogicalBlockSize %d", params.MaxIOSize, bs)
	}
	maxInt := int(^uint(0) >> 1)
	if params.MaxIOSize > maxInt/params.QueueDepth {
		return fmt.Errorf("queue buffer allocation overflows int: depth %d, MaxIOSize %d",
			params.QueueDepth, params.MaxIOSize)
	}

	// Capacity is reported in whole sectors, so a tail shorter than a block
	// would be addressable by the kernel but outside the backend.
	if params.Handler != nil && params.Size <= 0 {
		return fmt.Errorf("Size is %d; a Handler device needs a positive Size", params.Size)
	}
	if size := params.size(); size <= 0 || size%int64(bs) != 0 {
		return fmt.Errorf("Backend.Size() is %d; must be positive and a multiple of LogicalBlockSize %d",
			size, bs)
	}

	return nil
}

func applyNegotiatedDeviceInfo(
	params *DeviceParams, ctrlParams *ctrl.DeviceParams, info *uapi.UblksrvCtrlDevInfo,
) error {
	if info.NrHwQueues == 0 || info.QueueDepth == 0 {
		return fmt.Errorf("ADD_DEV returned unusable queue configuration: %d queues, depth %d",
			info.NrHwQueues, info.QueueDepth)
	}
	if info.MaxIOBufBytes > math.MaxInt32 {
		return fmt.Errorf("ADD_DEV returned MaxIOBufBytes %d above signed completion limit %d",
			info.MaxIOBufBytes, math.MaxInt32)
	}
	candidate := *params
	candidate.NumQueues = int(info.NrHwQueues)
	candidate.QueueDepth = int(info.QueueDepth)
	candidate.MaxIOSize = int(info.MaxIOBufBytes)
	if err := validateParams(&candidate); err != nil {
		return fmt.Errorf("ADD_DEV returned unusable parameters: %w", err)
	}
	params.NumQueues = candidate.NumQueues
	params.QueueDepth = candidate.QueueDepth
	params.MaxIOSize = candidate.MaxIOSize
	ctrlParams.NumQueues = candidate.NumQueues
	ctrlParams.QueueDepth = candidate.QueueDepth
	ctrlParams.MaxIOSize = candidate.MaxIOSize
	return nil
}

// DefaultParams returns default device parameters
func DefaultParams(backend Backend) DeviceParams {
	return DeviceParams{
		Backend:          backend,
		QueueDepth:       constants.DefaultQueueDepth,
		NumQueues:        0, // 0 means auto-detect based on CPUs
		LogicalBlockSize: constants.DefaultLogicalBlockSize,
		MaxIOSize:        constants.DefaultMaxIOSize,

		ReadOnly:   false,
		Rotational: false, // SSD-like by default
		// Default to advertising a volatile write cache. The library cannot know
		// whether a backend's completed write is durable, and the two mistakes
		// are not symmetric: claiming a cache that does not exist costs a no-op
		// flush round-trip, while hiding one that does exist loses data on power
		// failure with no error anywhere. A backend that makes every write
		// durable before returning should set this to false, which also stops
		// the kernel from sending flushes it does not need.
		VolatileCache: true,

		// Discard defaults
		DiscardAlignment:   constants.DefaultDiscardAlignment,
		DiscardGranularity: constants.DefaultDiscardGranularity,
		MaxDiscardSectors:  constants.DefaultMaxDiscardSectors,
		MaxDiscardSegments: constants.DefaultMaxDiscardSegments,

		DeviceID: constants.AutoAssignDeviceID,
	}
}

// Options contains additional options for device creation
type Options struct {
	// Context, if set, is used in place of the context passed to
	// CreateContext, CreateAndServe, and Recover. Create ignores this field.
	Context context.Context

	// Logger receives the library's log output, including the internal
	// control-plane and queue diagnostics. If nil the library logs nothing;
	// every failure is reported through returned errors and Device.Err.
	Logger Logger

	// Debug enables debug-level logging to Logger. The data plane's hot loop
	// does not log at all, but debug logging elsewhere affects timing.
	Debug bool

	// Observer for metrics collection (if nil, Device.Metrics is fed)
	Observer Observer

	// StopTimeout bounds how long Stop and Close wait for STOP_DEV, which
	// first drains in-flight I/O through the backend, and for DEL_DEV. Zero
	// means one minute.
	StopTimeout time.Duration
}

// loggerWriter adapts a caller's Logger to the io.Writer the internal logger
// writes lines to, so Options.Logger receives the internal diagnostics instead
// of only the handful of messages this file emits directly.
type loggerWriter struct{ l Logger }

func (w loggerWriter) Write(p []byte) (int, error) {
	w.l.Printf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func init() {
	// Silent unless a caller supplies a Logger.
	cfg := logging.DefaultConfig()
	cfg.Output = io.Discard
	logging.SetDefault(logging.NewLogger(cfg))
}

// configureLogging points the library's package-level logger at the caller's
// Logger and level. It is process-wide: with several devices, the most recent
// Options.Logger wins for control-plane diagnostics. Each device's queues log
// to their own Options.Logger.
func configureLogging(options *Options) {
	if options.Logger == nil {
		return
	}
	config := logging.DefaultConfig()
	if options.Debug {
		config.Level = logging.LevelDebug
	}
	config.Output = loggerWriter{options.Logger}
	config.NoTimestamp = true // the caller's logger stamps its own lines
	logging.SetDefault(logging.NewLogger(config))
}

// startTimeout bounds START_DEV and END_USER_RECOVERY, which wait for every
// queue's FETCH_REQs; the engines submit those before the command is sent.
const startTimeout = 30 * time.Second

// CreateAndServe creates a ublk device with the given parameters and starts serving I/O.
// This is the main entry point for creating ublk devices.
//
// The device serves I/O until Close (or Stop) is called or ctx is cancelled.
// Cancelling ctx stops the device gracefully, exactly like Stop: in-flight I/O
// is completed first. Call Close afterwards to delete it.
// If startup is interrupted while a command is still pending, cleanup may
// continue after the error is returned. If its outcome cannot be established
// or cleanup fails, resources can remain held; Logger receives late failures.
//
// Example:
//
//	backend := mem.New(64 << 20) // 64MB RAM disk
//	params := ublk.DefaultParams(backend)
//	device, err := ublk.CreateAndServe(context.Background(), params, nil)
func CreateAndServe(ctx context.Context, params DeviceParams, options *Options) (*Device, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if options != nil && options.Context != nil {
		ctx = options.Context
	}
	d, err := CreateContext(ctx, params, options)
	if err != nil {
		return nil, err
	}
	if err := d.Start(ctx); err != nil {
		return nil, errors.Join(err, d.closeAfterFailedStart())
	}
	return d, nil
}

// Create creates a ublk device without starting I/O processing.
// Use this when you need more control over the device lifecycle.
// After Create, call Start() to begin serving I/O and Close() for full
// cleanup.
//
// Example:
//
//	device, err := ublk.Create(params, options)
//	if err != nil {
//	    return err
//	}
//	defer device.Close()
//
//	if err := device.Start(ctx); err != nil {
//	    return err
//	}
//	// Device is now serving I/O
func Create(params DeviceParams, options *Options) (*Device, error) {
	// Historically Create does not use Options.Context.
	if options != nil {
		copyOptions := *options
		copyOptions.Context = nil
		d, err := CreateContext(context.Background(), params, &copyOptions)
		if d != nil {
			d.options = options
		}
		return d, err
	}
	return CreateContext(context.Background(), params, nil)
}

// CreateContext creates a device without starting I/O. A nil ctx means
// context.Background. Options.Context, when non-nil, takes precedence over ctx.
// Validation errors take precedence over cancellation. Cancellation is passed
// to feature discovery, ADD_DEV and SET_PARAMS; errors.Is can identify it.
// A submitted command can finish after cancellation. When cleanup is required,
// errors.As can obtain a *CreationError with a receipt to inspect or retry it.
// A permanently unresolved command retains its resources and remains pending.
// Close the returned device when it is no longer needed.
func CreateContext(ctx context.Context, params DeviceParams, options *Options) (*Device, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if options != nil && options.Context != nil {
		ctx = options.Context
	}
	return createWithPreflightContext(ctx, params, options)
}

// creationController lets tests inject control operations without opening a device.
type creationController interface {
	Features(context.Context) (ctrl.FeatureSet, error)
	AddDevice(context.Context, *ctrl.DeviceParams) (*uapi.UblksrvCtrlDevInfo, error)
	SetDeviceParams(context.Context, uint32, *ctrl.DeviceParams) error
	DelDev(context.Context, uint32) error
	Close() error
}

var createCreationController = func() (creationController, error) { return createController() }

func createWithPreflightContext(ctx context.Context, params DeviceParams, options *Options) (*Device, error) {
	if options == nil {
		options = &Options{}
	}
	if err := validateParams(&params); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	configureLogging(options)

	controller, err := createCreationController()
	if err != nil {
		return nil, fmt.Errorf("failed to create controller: %w", explainControlError(err))
	}
	// Command results determine device state; transport cleanup cannot undo them.
	owned := true
	defer func() {
		if owned {
			_ = controller.Close()
		}
	}()
	ctrlParams := convertToCtrlParams(params)
	// Opportunistic features: requested only when the kernel says it has
	// them, so asking never makes creation fail. UPDATE_SIZE enables Resize;
	// QUIESCE lets Detach drain in-flight I/O first (it needs USER_RECOVERY);
	// AUTO_BUF_REG saves zero copy two commands per request.
	fs, featureErr := controller.Features(ctx)
	if errors.Is(featureErr, context.Canceled) || errors.Is(featureErr, context.DeadlineExceeded) {
		return nil, fmt.Errorf("failed to discover features: %w", featureErr)
	}
	if featureErr == nil && fs.Known {
		if fs.Has(uapi.UBLK_F_UPDATE_SIZE) {
			ctrlParams.Flags |= uapi.UBLK_F_UPDATE_SIZE
		}
		if params.Recovery != RecoveryNone && fs.Has(uapi.UBLK_F_QUIESCE) {
			ctrlParams.Flags |= uapi.UBLK_F_QUIESCE
		}
		if params.EnableZeroCopy && fs.Has(uapi.UBLK_F_AUTO_BUF_REG) {
			ctrlParams.Flags |= uapi.UBLK_F_AUTO_BUF_REG
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deviceInfo, err := controller.AddDevice(ctx, &ctrlParams)
	if err != nil {
		wrapped := fmt.Errorf("failed to add device: %w", err)
		var flight *ctrl.InFlightError
		var cleanupErr *ctrl.AddCleanupError
		if errors.As(err, &flight) && flight.Cleanup() != nil {
			return nil, &CreationError{Err: wrapped, Cleanup: &CreationCleanup{flight.Cleanup()}}
		}
		if errors.As(err, &cleanupErr) && cleanupErr.Cleanup != nil {
			return nil, &CreationError{Err: wrapped, Cleanup: &CreationCleanup{cleanupErr.Cleanup}}
		}
		return nil, wrapped
	}
	deviceID := deviceInfo.DevID
	if err := applyNegotiatedDeviceInfo(&params, &ctrlParams, deviceInfo); err != nil {
		return nil, cleanupCreationError(controller, deviceID, err)
	}
	// Resolve the backend default once for SET_PARAMS and all queues. The
	// backend may already have grown by the time Resize is called.
	ctrlParams.Size = params.size()
	err = controller.SetDeviceParams(ctx, deviceID, &ctrlParams)
	// An unprivileged device's commands are checked against access to its
	// /dev/ublkcN node, which devtmpfs creates root-owned and udev then hands
	// to the owner: wait for udev rather than fail the race.
	for deadline := time.Now().Add(5 * time.Second); params.EnableUnprivileged &&
		errors.Is(err, syscall.EACCES) && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(20 * time.Millisecond):
			err = controller.SetDeviceParams(ctx, deviceID, &ctrlParams)
		}
	}
	if err != nil {
		if params.EnableUnprivileged && errors.Is(err, syscall.EACCES) {
			err = fmt.Errorf("%w (an unprivileged device needs a udev rule giving its owner /dev/ublkcN)", err)
		}
		wrapped := fmt.Errorf("failed to set parameters: %w", err)
		if _, ok := controller.(interface {
			CleanupDevice(uint32) (*ctrl.AddCleanup, error)
		}); !ok {
			var pending interface {
				Done() <-chan struct{}
				Result() error
			}
			if errors.As(err, &pending) {
				owned = false
				go func() { <-pending.Done(); cleanupCreationDevice(controller, deviceID); _ = controller.Close() }()
				return nil, wrapped
			}
		}
		return nil, cleanupCreationError(controller, deviceID, wrapped)
	}

	d := newDevice(deviceID, params, options, deviceInfo.Flags)
	d.capacity.Store(ctrlParams.Size)
	d.descSize = descSizeOf(deviceInfo)
	if options.Logger != nil {
		options.Logger.Printf("Device created: %s (ID: %d) - call Start() to begin I/O", d.Path, d.ID)
	}
	return d, nil
}

// cleanupCreationError transfers ownership before Close and returns the receipt.
func cleanupCreationError(controller creationController, id uint32, cause error) error {
	if owner, ok := controller.(interface {
		CleanupDevice(uint32) (*ctrl.AddCleanup, error)
	}); ok {
		receipt, err := owner.CleanupDevice(id)
		if err != nil {
			return errors.Join(cause, err)
		}
		return &CreationError{Err: cause, Cleanup: &CreationCleanup{receipt}}
	}
	// Compatibility for injected controllers without the ownership extension.
	var pending interface {
		Done() <-chan struct{}
		Result() error
	}
	if errors.As(cause, &pending) {
		// The test adapter must keep the transport open until completion.
		<-pending.Done()
	}
	cleanupCreationDevice(controller, id)
	return cause
}

// Cleanup must not reuse a cancelled creation context.
func cleanupCreationDevice(controller creationController, id uint32) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = controller.DelDev(ctx, id)
}

func newDevice(id uint32, params DeviceParams, options *Options, flags uint64) *Device {
	metrics := NewMetrics()
	observer := options.Observer
	if observer == nil {
		observer = NewMetricsObserver(metrics)
	}
	handler := params.Handler
	if handler == nil {
		handler = queue.BackendHandler(params.Backend, observer)
	}
	return &Device{
		ID:        id,
		Path:      fmt.Sprintf("/dev/ublkb%d", id),
		CharPath:  fmt.Sprintf("/dev/ublkc%d", id),
		Backend:   params.Backend,
		state:     DeviceStateCreated,
		queues:    params.NumQueues,
		depth:     params.QueueDepth,
		blockSize: params.LogicalBlockSize,
		maxIO:     params.MaxIOSize,
		flags:     flags,
		charFd:    -1,
		handler:   handler,
		done:      make(chan struct{}),
		params:    params,
		options:   options,
		metrics:   metrics,
		observer:  observer,
	}
}

// deviceQueue is the lifecycle surface needed by Device. Production queues and
// injected device-free fixtures follow the same ownership path.
type deviceQueue interface {
	Start() error
	Abandon()
	Wait(time.Duration) bool
	Close() error
	Done() <-chan struct{}
	Err() error
}
type startController interface {
	StartDev(context.Context, uint32, int) error
	StopDev(context.Context, uint32) error
	TryStopDev(context.Context, uint32) error
	DelDev(context.Context, uint32) error
	Close() error
}
type affinityController interface {
	GetQueueAffinity(context.Context, uint32, uint16) ([]int, error)
	Close() error
}
type startTestHooks struct {
	controller func() (startController, error)
	queues     func(*Device) error
	affinity   func() (affinityController, error)
	newQueue   func(queue.QueueConfig) (deviceQueue, error)
}

func (d *Device) lifecycleController() (startController, error) {
	if d.startHooks != nil && d.startHooks.controller != nil {
		return d.startHooks.controller()
	}
	return createController()
}

// Retain ownership even when CreateAndServe cannot return the Device to its
// caller. An unresolved lower-layer completion can make this hold permanent.
var startHolds = struct {
	sync.Mutex
	devices map[*Device]struct{}
}{devices: make(map[*Device]struct{})}

func (d *Device) retainStart() {
	startHolds.Lock()
	startHolds.devices[d] = struct{}{}
	startHolds.Unlock()
}
func (d *Device) releaseStart() {
	if d.autoClose && d.state != DeviceStateClosed {
		return
	}
	startHolds.Lock()
	delete(startHolds.devices, d)
	startHolds.Unlock()
}

type startCompletion struct{ _ byte }

// ErrStopped is returned by Start for a device that has been stopped: the
// kernel cannot reliably restart a stopped ublk device (some kernels oops), so
// a stopped device must be closed and a new one created.
var ErrStopped = errors.New("ublk: device was stopped; close it and create a new one")

// Start begins serving I/O requests for a device created with Create().
// Cancelling ctx interrupts startup; after a successful start it stops the
// device gracefully, like Stop. Close may report that startup cleanup is still
// pending if the kernel has not established the command outcome.
// Returns an error if the device is already started, stopped or closed.
func (d *Device) Start(ctx context.Context) error {
	if d == nil {
		return ErrInvalidParameters
	}
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch d.state {
	case DeviceStateCreated:
	case DeviceStateRunning:
		return fmt.Errorf("device is already started")
	case DeviceStateStopped:
		return ErrStopped
	default:
		return fmt.Errorf("device is %s", d.state)
	}
	if d.startFailed || d.runners != nil {
		return fmt.Errorf("a previous Start failed; close the device and create a new one")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	controller, err := d.lifecycleController()
	if err != nil {
		return fmt.Errorf("failed to create controller for start: %w", err)
	}
	defer func() { _ = controller.Close() }()

	if err := ctx.Err(); err != nil {
		return err
	}
	// Once queue setup begins, a failed attempt cannot be restarted, even if
	// all queues were already released before Start returns.
	d.startFailed = true
	var queueErr error
	if d.startHooks != nil && d.startHooks.queues != nil {
		queueErr = d.startHooks.queues(d)
	} else {
		queueErr = d.startQueuesContext(ctx)
	}
	if queueErr != nil {
		d.startCause = queueErr
		if d.lateCleanupErr != nil {
			d.lateCleanupErr = errors.Join(d.startCause, d.lateCleanupErr)
		}
		if d.runners != nil {
			d.retainStart()
		}
		return queueErr
	}
	if err := ctx.Err(); err != nil {
		d.startCause = err
		cleanupErr := d.abandonQueues()
		if cleanupErr != nil {
			d.retainStart()
		}
		return errors.Join(err, cleanupErr)
	}
	sctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	err = controller.StartDev(sctx, d.ID, os.Getpid())
	if err != nil {
		var pending interface {
			Done() <-chan struct{}
			Result() error
		}
		var flight *ctrl.InFlightError
		var probe *ctrl.ProbeError
		if errors.As(err, &probe) {
			d.startCause = err
			cleanupErr := d.abandonQueues()
			if cleanupErr != nil {
				d.retainStart()
			}
			err = errors.Join(err, cleanupErr)
		} else if errors.As(err, &pending) && (!errors.As(err, &flight) || flight.Op == "START_DEV") {
			d.startFailed = true
			d.startHold = true
			d.startCause = err
			d.retainStart()
			token := &startCompletion{}
			d.startPending = token
			go d.resolveStart(pending, token)
		} else if errors.Is(err, uring.ErrCtrlTimeout) && (flight == nil || flight.Op == "START_DEV") {
			d.startFailed = true
			d.startHold = true
			d.startCause = err
			d.retainStart()
		} else {
			d.startCause = err
			cleanupErr := d.abandonQueues()
			if cleanupErr != nil {
				d.retainStart()
			}
			err = errors.Join(err, cleanupErr)
		}
		return fmt.Errorf("failed to START_DEV: %w", err)
	}
	if err := ctx.Err(); err != nil {
		d.startFailed = true
		d.startNeedsStop = true
		d.startCause = err
		d.retainStart()
		cleanupErr := d.cleanupStarted()
		return errors.Join(err, cleanupErr)
	}
	d.startFailed = false
	d.state = DeviceStateRunning
	d.watch(ctx)
	if d.options.Logger != nil {
		d.options.Logger.Printf("Device %s started with %d queues", d.Path, d.queues)
	}
	return nil
}

// closeAfterFailedStart transfers CreateAndServe's otherwise unreachable
// device to the late-completion cleanup path before attempting Close.
func (d *Device) closeAfterFailedStart() error {
	d.mu.Lock()
	d.autoClose = true
	d.retainStart()
	d.mu.Unlock()
	return d.Close()
}

// resolveStart waits without holding d.mu. The result is authoritative only
// when the control layer has reaped the command's completion.
func (d *Device) resolveStart(p interface {
	Done() <-chan struct{}
	Result() error
}, token *startCompletion) {
	<-p.Done()
	d.mu.Lock()
	if d.startPending != token {
		d.mu.Unlock()
		return
	}
	d.startPending = nil
	err := p.Result()
	ready := false
	if !errors.Is(err, uring.ErrCtrlTimeout) {
		d.startHold = false
		if err == nil {
			d.startNeedsStop = true
			cleanupErr := d.cleanupStarted()
			ready = cleanupErr == nil || (!d.startHold && !d.startNeedsStop && d.queuesReleased())
			if cleanupErr != nil && d.options != nil && d.options.Logger != nil {
				d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, cleanupErr)
			}
		} else {
			cleanupErr := d.abandonQueues()
			if cleanupErr != nil && d.options != nil && d.options.Logger != nil {
				d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, cleanupErr)
			}
			ready = cleanupErr == nil || d.queuesReleased()
			if ready {
				d.releaseStart()
			}
		}
	}
	autoClose := ready && d.autoClose
	if !ready && d.autoClose && d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s startup cleanup remains held after a late completion", d.Path)
	}
	d.mu.Unlock()
	if autoClose {
		if err := d.Close(); err != nil && d.options != nil && d.options.Logger != nil {
			d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, err)
		}
	}
}

// cleanupStarted stops a late successful start before releasing queues. Its
// independent deadline remains effective after the caller's context ended.
// Called with d.mu held. An in-flight STOP must also retain the queues.
func (d *Device) cleanupStarted() (result error) {
	defer func() {
		// An in-flight command has no authoritative outcome yet. Its result
		// is recorded by resolveCleanupStop if it actually fails. Queue
		// release records its own errors after a successful stop.
		if result != nil && d.startNeedsStop && d.stopPending == nil {
			d.recordStartCleanup(result)
		}
	}()
	c, err := d.lifecycleController()
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), d.stopTimeout())
	defer cancel()
	stopOp := "STOP_DEV"
	if d.params.SafeStop {
		stopOp = "TRY_STOP_DEV"
		err = c.TryStopDev(ctx, d.ID)
		if errors.Is(err, syscall.EBUSY) {
			return fmt.Errorf("%w: %s is open", ErrDeviceBusy, d.Path)
		}
	} else {
		err = c.StopDev(ctx, d.ID)
	}
	if err != nil {
		var p interface {
			Done() <-chan struct{}
			Result() error
		}
		var flight *ctrl.InFlightError
		var probe *ctrl.ProbeError
		if errors.As(err, &probe) {
			// The STOP was never submitted; leave it retryable.
		} else if errors.As(err, &p) && (!errors.As(err, &flight) || flight.Op == stopOp) {
			d.startHold = true
			token := &startCompletion{}
			d.stopPending = token
			go d.resolveCleanupStop(p, token)
		} else if errors.Is(err, uring.ErrCtrlTimeout) && (flight == nil || flight.Op == stopOp) {
			d.startHold = true
		}
		return err
	}
	d.startNeedsStop = false
	if err = d.releaseQueues(30 * time.Second); err == nil {
		d.releaseStart()
	}
	return err
}
func (d *Device) resolveCleanupStop(p interface {
	Done() <-chan struct{}
	Result() error
}, token *startCompletion) {
	<-p.Done()
	d.mu.Lock()
	if d.stopPending != token {
		d.mu.Unlock()
		return
	}
	d.stopPending = nil
	err := p.Result()
	ready := false
	if !errors.Is(err, uring.ErrCtrlTimeout) {
		d.startHold = false
		if err == nil {
			d.startNeedsStop = false
			cleanupErr := d.releaseQueues(30 * time.Second)
			if cleanupErr != nil && d.options != nil && d.options.Logger != nil {
				d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, cleanupErr)
			}
			ready = cleanupErr == nil || d.queuesReleased()
			if ready {
				d.releaseStart()
			}
		}
	}
	if err != nil {
		d.recordStartCleanup(err)
	}
	if err != nil && d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s late stop completion failed: %v", d.Path, err)
	}
	autoClose := ready && d.autoClose
	if !ready && d.autoClose && d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s startup cleanup remains held after a late completion", d.Path)
	}
	d.mu.Unlock()
	if autoClose {
		if err := d.Close(); err != nil && d.options != nil && d.options.Logger != nil {
			d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, err)
		}
	}
}

// startQueues opens /dev/ublkcN and starts every queue's engines, each of
// which has submitted a FETCH_REQ for every tag when this returns.
func (d *Device) startQueues() error { return d.startQueuesContext(context.Background()) }

func (d *Device) startQueuesContext(ctx context.Context) error {
	fd, err := openCharDeviceContext(ctx, d.CharPath)
	if err != nil {
		return err
	}
	d.charFd = fd
	threads := d.params.ThreadsPerQueue
	if threads > 1 && d.flags&uapi.UBLK_F_PER_IO_DAEMON == 0 {
		threads = 1
	}
	var affinity func(q uint16) []int
	if len(d.params.CPUAffinity) == 0 {
		// Default placement: each queue's threads run on the CPUs whose I/O
		// the block layer routes to that queue (GET_QUEUE_AFFINITY), keeping
		// a request and its completion on the CPUs that issued it.
		var c affinityController
		var err error
		if d.startHooks != nil && d.startHooks.affinity != nil {
			c, err = d.startHooks.affinity()
		} else {
			c, err = createController()
		}
		if err == nil {
			defer func() { _ = c.Close() }()
			affinity = func(q uint16) []int {
				cpus, err := c.GetQueueAffinity(ctx, d.ID, q)
				if err != nil {
					return nil
				}
				return cpus
			}
		}
	}
	capacity := d.Size()
	// The driver is ready again only once every tag of every queue has been
	// fetched, and v6.19 cannot release a device whose recovering server dies
	// with some queues fetched and others not. So on drivers with QUIESCE
	// (6.16+) do all that is slow or can fail for every queue first, then send
	// the fetches together. Older drivers have the opposite weakness, between a
	// queue's mmap and its fetch, so there each queue is done in one go.
	together := d.flags&uapi.UBLK_F_QUIESCE != 0
	var prepared []deviceQueue
	for i := 0; i < d.queues; i++ {
		if err := ctx.Err(); err != nil {
			return errors.Join(err, d.abandonQueues())
		}
		var cpus []int
		if n := len(d.params.CPUAffinity); n > 0 {
			cpus = []int{d.params.CPUAffinity[i%n]}
		} else if affinity != nil {
			cpus = affinity(uint16(i))
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(err, d.abandonQueues())
		}
		zcFile, zcBase := -1, int64(0)
		if zc, ok := d.params.Backend.(ZeroCopyBackend); ok && d.flags&uapi.UBLK_F_SUPPORT_ZERO_COPY != 0 {
			zcFile, zcBase = zc.ZeroCopyFile()
		}
		config := queue.QueueConfig{
			NumQueues:        d.queues,
			Capacity:         capacity,
			LogicalBlockSize: d.blockSize,
			ReadOnly:         d.params.ReadOnly,
			QueueID:          uint16(i),
			Depth:            d.depth,
			MaxIOSize:        d.maxIO,
			CharFd:           fd,
			Flags:            d.flags,
			Handler:          d.handler,
			Inline:           d.params.Inline,
			Dispatch:         d.params.Dispatch,
			Threads:          threads,
			CPUs:             cpus,
			Logger:           d.options.Logger,
			ZeroCopyFile:     zcFile,
			ZeroCopyBase:     zcBase,

			DescSize:          d.descSize,
			IntegrityInterval: d.integrityInterval(),
			IntegrityMetadata: d.integrityMetadata(),
			SharedMemory:      &d.shmem,
		}
		var q deviceQueue
		var err error
		if d.startHooks != nil && d.startHooks.newQueue != nil {
			q, err = d.startHooks.newQueue(config)
		} else {
			q, err = newDeviceQueue(config)
		}
		if err == nil {
			d.runners = append(d.runners, q)
			if p, ok := q.(interface{ Prepare() error }); ok && together {
				if err = p.Prepare(); err == nil {
					prepared = append(prepared, q)
				}
			} else {
				err = q.Start()
			}
		}
		if err != nil {
			cleanupErr := d.abandonQueues()
			return fmt.Errorf("failed to start queue %d: %w", i, errors.Join(err, cleanupErr))
		}
	}
	if err := ctx.Err(); err != nil && len(prepared) > 0 {
		return errors.Join(err, d.abandonQueues())
	}
	for i, q := range prepared {
		if err := q.Start(); err != nil {
			cleanupErr := d.abandonQueues()
			return fmt.Errorf("failed to start queue %d: %w", i, errors.Join(err, cleanupErr))
		}
	}
	return nil
}

// descSizeOf is the descriptor stride the kernel uses for a device.
func descSizeOf(info *uapi.UblksrvCtrlDevInfo) int {
	if info.Flags&uapi.UBLK_F_IO_DESC_SIZE != 0 && info.IODescSize >= 24 {
		return int(info.IODescSize)
	}
	return 24
}

func (d *Device) integrityInterval() int {
	ip := d.params.Integrity
	if ip == nil || d.flags&uapi.UBLK_F_INTEGRITY == 0 {
		return 0
	}
	if ip.IntervalSize > 0 {
		return ip.IntervalSize
	}
	return d.blockSize
}

func (d *Device) integrityMetadata() int {
	if d.integrityInterval() == 0 {
		return 0
	}
	return d.params.Integrity.MetadataSize
}

// openCharDevice opens /dev/ublkcN, waiting briefly for the node to appear and
// for a previous holder's release to finish (the kernel releases the device
// asynchronously after the last close).
func openCharDevice(path string) (int, error) {
	return openCharDeviceContext(context.Background(), path)
}

func openCharDeviceContext(ctx context.Context, path string) (int, error) {
	var err error
	for i := 0; i < constants.CharDeviceOpenRetries; i++ {
		if err := ctx.Err(); err != nil {
			return -1, err
		}
		var fd int
		fd, err = openCharFile(path)
		if err == nil {
			return fd, nil
		}
		// ENOENT: udev has not created the node yet. EBUSY: the previous
		// holder's release is still running. EACCES: an unprivileged device
		// whose node udev has not yet handed to its owner.
		if err != syscall.ENOENT && err != syscall.EBUSY && err != syscall.EACCES {
			break
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return -1, ctx.Err()
		case <-timer.C:
		}
	}
	return -1, fmt.Errorf("failed to open %s: %w", path, err)
}

// abandonQueues tears down the queues of a device that never went live, or
// whose server is leaving without stopping it. Engines exit after handing
// back what their handlers hold; their memory is freed only if they exited.
func (d *Device) abandonQueues() error {
	for _, q := range d.runners {
		if q == nil {
			continue
		}
		q.Abandon()
	}
	return d.releaseQueues(10 * time.Second)
}

// queuesReleased is called with mu held after an attempted release.
func (d *Device) queuesReleased() bool {
	for _, q := range d.runners {
		if q != nil {
			return false
		}
	}
	return true
}

// recordStartCleanup keeps the original start failure and each cleanup
// failure available after retries, even when resources are eventually freed.
// Called with mu held.
func (d *Device) recordStartCleanup(err error) {
	if err == nil || !d.startFailed {
		return
	}
	if d.lateCleanupErr == nil {
		d.lateCleanupErr = d.startCause
	}
	d.lateCleanupErr = errors.Join(d.lateCleanupErr, err)
}

// releaseQueues waits for every queue to finish and frees what it safely can.
// It reports an error if a queue did not exit; that queue's memory is leaked
// rather than freed under a live engine or handler (Critical Bug #19).
func (d *Device) releaseQueues(timeout time.Duration) error {
	var errs []error
	deadline := time.Now().Add(timeout)
	for i, q := range d.runners {
		if q == nil {
			continue
		}
		if !q.Wait(time.Until(deadline)) {
			q.Abandon()
			if !q.Wait(5 * time.Second) {
				err := fmt.Errorf("queue %d did not exit", i)
				errs = append(errs, err)
				d.recordStartCleanup(err)
				continue
			}
		}
		if err := q.Close(); err != nil {
			queueErr := fmt.Errorf("queue %d: %w", i, err)
			errs = append(errs, queueErr)
			// A failed start can require multiple Close attempts. Once a queue is
			// cleared, its terminal error must survive every subsequent attempt.
			if d.startFailed {
				d.recordStartCleanup(queueErr)
				if d.options != nil && d.options.Logger != nil {
					d.options.Logger.Printf("Device %s late startup cleanup failed: %v", d.Path, queueErr)
				}
			}
			if errors.Is(err, queue.ErrStillInUse) {
				continue
			}
		}
		d.runners[i] = nil
	}
	if len(errs) == 0 {
		d.runners = nil
		if d.charFd >= 0 {
			// Every engine has closed its ring, so this is the last reference:
			// the kernel now releases the device.
			_ = closeCharFile(d.charFd)
			d.charFd = -1
		}
	}
	return errors.Join(errs...)
}

// watch supervises a live device: a queue that dies makes the device fail
// (Err, Done), and cancelling ctx stops it gracefully.
func (d *Device) watch(ctx context.Context) {
	d.unwatch = make(chan struct{})
	unwatch := d.unwatch
	for i, q := range d.runners {
		go func(i int, q deviceQueue) {
			select {
			case <-q.Done():
			case <-unwatch:
				return
			}
			select {
			case <-unwatch: // an orderly Stop or Detach is under way
			default:
				if d.leaving.Load() && q.Err() == nil {
					return
				}
				err := q.Err()
				if err == nil {
					err = fmt.Errorf("queue %d stopped unexpectedly", i)
				}
				d.finish(fmt.Errorf("ublk device %d failed: %w", d.ID, err))
			}
		}(i, q)
	}
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = d.Stop()
			case <-unwatch:
			}
		}()
	}
}

// finish records why serving ended and closes Done, once.
func (d *Device) finish(err error) {
	d.doneOnce.Do(func() {
		d.err = err
		close(d.done)
	})
}

func (d *Device) stopTimeout() time.Duration {
	if d.options != nil && d.options.StopTimeout > 0 {
		return d.options.StopTimeout
	}
	return time.Minute
}

// Stop stops the device: the kernel drains in-flight I/O through the still
// running queues, removes the block device, and the queues exit. The device
// stays registered until Close. A stopped device cannot be started again.
// If the kernel refuses to stop (SafeStop with the device open, or a timeout)
// the error is returned and the device keeps serving. After a timeout the
// kernel may still finish the stop; the Device then releases its queues and
// closes Done, with a nil Err.
func (d *Device) Stop() error {
	if d == nil {
		return ErrInvalidParameters
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopLocked()
}

func (d *Device) stopLocked() error {
	switch d.state {
	case DeviceStateRunning:
	case DeviceStateStopped:
		return nil
	case DeviceStateClosed:
		return fmt.Errorf("device is closed")
	default:
		return fmt.Errorf("device is not started")
	}
	controller, err := d.lifecycleController()
	if err != nil {
		return fmt.Errorf("failed to create controller for stop: %w", err)
	}
	defer func() { _ = controller.Close() }()

	// STOP_DEV before anything else: the kernel's stop path (del_gendisk)
	// waits for in-flight requests, which only the running queues can
	// complete (Critical Bug #8). If it fails, nothing has been torn down and
	// the device is still serving (Critical Bug #18).
	ctx, cancel := context.WithTimeout(context.Background(), d.stopTimeout())
	defer cancel()
	d.leaving.Store(true)
	if d.params.SafeStop {
		err = controller.TryStopDev(ctx, d.ID)
		if errors.Is(err, syscall.EBUSY) {
			if d.lateStops == 0 {
				d.leaving.Store(false)
			}
			return fmt.Errorf("%w: %s is open", ErrDeviceBusy, d.Path)
		}
	} else {
		err = controller.StopDev(ctx, d.ID)
	}
	if err != nil {
		if stopMayStillComplete(err) {
			// Stay leaving: queues exiting now are doing what was asked.
			d.lateStops++
			go d.awaitLateStop(err, append([]deviceQueue(nil), d.runners...), d.unwatch)
		} else if d.lateStops == 0 {
			d.leaving.Store(false)
		}
		return fmt.Errorf("failed to stop device: %w", err)
	}
	return d.completeStopLocked()
}

// completeStopLocked releases a device whose STOP_DEV has taken effect.
func (d *Device) completeStopLocked() error {
	close(d.unwatch)
	if d.metrics != nil {
		d.metrics.Stop()
	}
	// STOP_DEV aborted every outstanding fetch, so the engines exit on their
	// own once they have committed what their handlers hold.
	relErr := d.releaseQueues(30 * time.Second)
	d.state = DeviceStateStopped
	d.finish(nil)
	if relErr != nil {
		return fmt.Errorf("device stopped, but %w", relErr)
	}
	if d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s stopped", d.Path)
	}
	return nil
}

// stopMayStillComplete reports whether a failed STOP_DEV was abandoned by its
// caller rather than answered by the kernel.
func stopMayStillComplete(err error) bool {
	var command *ctrl.Error
	if errors.As(err, &command) {
		return command.Unreaped
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, uring.ErrCtrlTimeout)
}

// awaitLateStop follows a STOP_DEV that outlived its caller. The command's
// result decides the outcome where there is one; otherwise every queue exiting
// cleanly shows that the stop happened. unwatch closing means Stop, Close or
// Detach has taken over.
func (d *Device) awaitLateStop(cause error, queues []deviceQueue, unwatch chan struct{}) {
	var receipt interface {
		Done() <-chan struct{}
		Result() error
	}
	stopped, failed := false, false
	if errors.As(cause, &receipt) {
		select {
		case <-receipt.Done():
		case <-unwatch:
			return
		}
		err := receipt.Result()
		stopped = err == nil
		failed = err != nil && !stopMayStillComplete(err)
	}
	if !stopped && !failed {
		for _, q := range queues {
			select {
			case <-q.Done():
			case <-unwatch:
				return
			}
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.lateStops--
	if d.unwatch != unwatch || d.state != DeviceStateRunning {
		return
	}
	select {
	case <-unwatch:
		return
	default:
	}
	if failed {
		if d.lateStops != 0 {
			return
		}
		d.leaving.Store(false)
		// The supervisors of queues that already exited have returned.
		for i, q := range queues {
			select {
			case <-q.Done():
				if q.Err() == nil {
					d.finish(fmt.Errorf("ublk device %d failed: queue %d stopped unexpectedly", d.ID, i))
				}
			default:
			}
		}
		return
	}
	if !stopped {
		for _, q := range queues {
			if q.Err() != nil {
				return // the supervisor reports it
			}
		}
	}
	if err := d.completeStopLocked(); err != nil && d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s: %v", d.Path, err)
	}
}

// Close performs full cleanup: stops the device if it is running, then deletes
// it. After Close the device cannot be reused. Close on a detached device only
// releases this process's handle; the kernel device stays for Recover.
func (d *Device) Close() (result error) {
	if d == nil {
		return ErrInvalidParameters
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	defer func() { result = errors.Join(result, d.lateCleanupErr) }()
	switch d.state {
	case DeviceStateClosed:
		return nil
	case DeviceStateDetached:
		d.state = DeviceStateClosed
		return nil
	case DeviceStateRunning:
		if err := d.stopLocked(); err != nil {
			return err
		}
	}
	if d.startHold {
		return fmt.Errorf("startup cleanup pending; command completion is not established and resources may remain held if cleanup fails")
	}
	if d.startNeedsStop {
		if err := d.cleanupStarted(); err != nil {
			return fmt.Errorf("startup cleanup: %w", err)
		}
	}
	if d.runners != nil {
		// A Start that failed half way, or queues that did not exit.
		if err := d.abandonQueues(); err != nil {
			d.retainStart()
			return fmt.Errorf("failed to delete device: %w; /dev/ublkc%d is still held", err, d.ID)
		}
	}

	controller, err := d.lifecycleController()
	if err != nil {
		err = fmt.Errorf("failed to create controller for close: %w", err)
		d.recordStartCleanup(err)
		return err
	}
	defer func() { _ = controller.Close() }()
	// DEL_DEV waits until the last /dev/ublkcN reference is gone, which the
	// queue teardown above guarantees.
	ctx, cancel := context.WithTimeout(context.Background(), d.stopTimeout())
	defer cancel()
	if err := controller.DelDev(ctx, d.ID); err != nil {
		err = fmt.Errorf("failed to delete device: %w", err)
		d.recordStartCleanup(err)
		return err
	}
	d.state = DeviceStateClosed
	d.releaseStart()
	d.finish(d.lateCleanupErr)
	if d.options != nil && d.options.Logger != nil {
		d.options.Logger.Printf("Device %s closed", d.Path)
	}
	return nil
}

// Done is closed when the device stops serving: after Stop, Close or Detach,
// when the context given to Start is cancelled, or when a queue fails.
func (d *Device) Done() <-chan struct{} { return d.done }

// Err reports why the device stopped serving: nil after an orderly Stop,
// Close or Detach, or the queue failure otherwise. Failed startup cleanup
// is reported after Close, along with the original startup error.
// It is nil while the device is running.
func (d *Device) Err() error {
	select {
	case <-d.done:
		return d.err
	default:
		return nil
	}
}

// Wait blocks until the device stops serving or ctx ends, and returns Err (or
// ctx's error).
func (d *Device) Wait(ctx context.Context) error {
	select {
	case <-d.done:
		return d.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DeviceState represents the current state of a ublk device
type DeviceState string

const (
	// DeviceStateCreated indicates the device has been created but not started
	DeviceStateCreated DeviceState = "created"
	// DeviceStateRunning indicates the device is actively serving I/O
	DeviceStateRunning DeviceState = "running"
	// DeviceStateStopped indicates the device has been stopped but is still registered
	DeviceStateStopped DeviceState = "stopped"
	// DeviceStateClosed indicates the device has been fully closed and removed
	DeviceStateClosed DeviceState = "closed"
	// DeviceStateDetached indicates this process let go of the device with
	// Detach; the kernel keeps it for Recover
	DeviceStateDetached DeviceState = "detached"
	// DeviceStateFailed indicates a queue failed while the device was running
	// (see Err); Close it
	DeviceStateFailed DeviceState = "failed"
)

// State returns the current state of the device
func (d *Device) State() DeviceState {
	if d == nil {
		return DeviceStateClosed
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == DeviceStateRunning && d.Err() != nil {
		return DeviceStateFailed
	}
	return d.state
}

// IsRunning returns true if the device is currently serving I/O
func (d *Device) IsRunning() bool {
	return d.State() == DeviceStateRunning
}

// NumQueues returns the number of I/O queues configured for this device
func (d *Device) NumQueues() int {
	return d.queues
}

// QueueDepth returns the queue depth configured for this device
func (d *Device) QueueDepth() int {
	return d.depth
}

// BlockSize returns the logical block size of this device
func (d *Device) BlockSize() int {
	return d.blockSize
}

// BlockPath returns the path to the block device (e.g., "/dev/ublkb0")
func (d *Device) BlockPath() string {
	return d.Path
}

// CharDevicePath returns the path to the character device (e.g., "/dev/ublkc0")
func (d *Device) CharDevicePath() string {
	return d.CharPath
}

// DeviceID returns the kernel-assigned device ID
func (d *Device) DeviceID() uint32 {
	return d.ID
}

// Size returns the last confirmed device size in bytes.
func (d *Device) Size() int64 {
	if size := d.capacity.Load(); size != 0 {
		return size
	}
	return d.params.size()
}

// DeviceInfo contains comprehensive information about a ublk device
type DeviceInfo struct {
	ID         uint32      `json:"id"`
	BlockPath  string      `json:"block_path"`
	CharPath   string      `json:"char_path"`
	State      DeviceState `json:"state"`
	NumQueues  int         `json:"num_queues"`
	QueueDepth int         `json:"queue_depth"`
	BlockSize  int         `json:"block_size"`
	Size       int64       `json:"size"`
	Running    bool        `json:"running"`
}

// Info returns comprehensive information about the device
func (d *Device) Info() DeviceInfo {
	if d == nil {
		return DeviceInfo{}
	}

	state := d.State()
	return DeviceInfo{
		ID:         d.ID,
		BlockPath:  d.Path,
		CharPath:   d.CharPath,
		State:      state,
		NumQueues:  d.queues,
		QueueDepth: d.depth,
		BlockSize:  d.blockSize,
		Size:       d.Size(),
		Running:    state == DeviceStateRunning,
	}
}

// Metrics returns the current metrics for the device
func (d *Device) Metrics() *Metrics {
	if d == nil {
		return nil
	}
	return d.metrics
}

// MetricsSnapshot returns a point-in-time snapshot of device metrics
func (d *Device) MetricsSnapshot() MetricsSnapshot {
	if d == nil || d.metrics == nil {
		return MetricsSnapshot{}
	}
	return d.metrics.Snapshot()
}

// newDeviceQueue, openCharFile and closeCharFile are the data plane's contact
// with the kernel. Tests replace them, with createController, to run a whole
// device against a model of the driver.
var (
	newDeviceQueue = func(cfg queue.QueueConfig) (deviceQueue, error) { return queue.NewQueue(cfg) }
	openCharFile   = func(path string) (int, error) { return syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0) }
	closeCharFile  = syscall.Close
)

// createController opens the control plane. Tests replace it to inject failures
// without opening a kernel device; production callers never change it.
var createController = ctrl.NewController

// convertToCtrlParams converts public DeviceParams to internal ctrl.DeviceParams
func convertToCtrlParams(params DeviceParams) ctrl.DeviceParams {
	ctrlParams := ctrl.DefaultDeviceParams(params.Backend)

	// Copy all fields
	ctrlParams.DeviceID = params.DeviceID
	ctrlParams.QueueDepth = params.QueueDepth
	ctrlParams.NumQueues = params.NumQueues
	if ctrlParams.NumQueues == 0 {
		ctrlParams.NumQueues = runtime.NumCPU()
	}
	ctrlParams.LogicalBlockSize = params.LogicalBlockSize
	ctrlParams.MaxIOSize = params.MaxIOSize

	ctrlParams.EnableZeroCopy = params.EnableZeroCopy
	ctrlParams.EnableUnprivileged = params.EnableUnprivileged
	ctrlParams.EnableUserCopy = params.EnableUserCopy
	ctrlParams.EnableZoned = params.EnableZoned
	ctrlParams.EnableIoctlEncode = params.EnableIoctlEncode

	ctrlParams.ReadOnly = params.ReadOnly
	ctrlParams.Rotational = params.Rotational
	ctrlParams.VolatileCache = params.VolatileCache
	ctrlParams.EnableFUA = params.EnableFUA && fuaHonored(params)

	ctrlParams.DiscardAlignment = params.DiscardAlignment
	ctrlParams.DiscardGranularity = params.DiscardGranularity
	ctrlParams.MaxDiscardSectors = params.MaxDiscardSectors
	ctrlParams.MaxDiscardSegments = params.MaxDiscardSegments

	ctrlParams.DeviceName = params.DeviceName
	ctrlParams.CPUAffinity = params.CPUAffinity

	ctrlParams.Size = params.Size
	ctrlParams.CanDiscard = params.Handler != nil && params.HandlerDiscard
	ctrlParams.CanWriteZeroes = params.Handler != nil && params.HandlerWriteZeroes
	if _, ok := params.Backend.(ZeroCopyBackend); ok && params.EnableZeroCopy {
		// Served in the kernel with fallocate, whatever the backend implements.
		ctrlParams.CanDiscard, ctrlParams.CanWriteZeroes = true, true
	}
	ctrlParams.UblksrvFlags = params.Tag
	ctrlParams.PhysicalBlockSize = params.PhysicalBlockSize
	ctrlParams.IOMinSize = params.IOMinSize
	ctrlParams.IOOptSize = params.IOOptSize
	ctrlParams.DMAAlignment = params.DMAAlignment
	ctrlParams.IODescSize = uint16(params.IODescSize)

	if params.EnableZoned {
		ctrlParams.EnableUserCopy = true // the kernel requires it for zoned devices
		ctrlParams.ZoneSectors = uint32(params.Zoned.ZoneSize / uapi.SectorSize)
		ctrlParams.MaxOpenZones = params.Zoned.MaxOpenZones
		ctrlParams.MaxActiveZones = params.Zoned.MaxActiveZones
		appendMax := params.Zoned.MaxZoneAppendSize
		if appendMax <= 0 {
			appendMax = params.MaxIOSize
		}
		ctrlParams.MaxZoneAppendSectors = uint32(appendMax / uapi.SectorSize)
	}

	if ip := params.Integrity; ip != nil {
		ctrlParams.EnableUserCopy = true // the kernel requires it for integrity
		iv := ip.IntervalSize
		if iv == 0 {
			iv = params.LogicalBlockSize
		}
		var capFlags uint32
		if ip.Checksum != IntegrityCsumNone {
			capFlags |= uapi.LBMD_PI_CAP_INTEGRITY
		}
		if ip.RefTag {
			capFlags |= uapi.LBMD_PI_CAP_REFTAG
		}
		ctrlParams.Integrity = &uapi.UblkParamIntegrity{
			Flags:                capFlags,
			MaxIntegritySegments: ip.MaxIntegritySegments,
			IntervalExp:          uint8(sizeShift(iv)),
			MetadataSize:         uint8(ip.MetadataSize),
			PIOffset:             uint8(ip.PIOffset),
			CsumType:             uint8(ip.Checksum),
			TagSize:              uint8(ip.TagSize),
		}
	}

	flags := params.Recovery.flags()
	if params.NeedGetData {
		flags |= uapi.UBLK_F_NEED_GET_DATA
	}
	if params.NoPartitionScan {
		flags |= uapi.UBLK_F_NO_AUTO_PART_SCAN
	}
	if params.ThreadsPerQueue > 1 {
		flags |= uapi.UBLK_F_PER_IO_DAEMON
	}
	if params.BatchIO {
		flags |= uapi.UBLK_F_BATCH_IO
	}
	if params.SharedMemoryZeroCopy {
		flags |= uapi.UBLK_F_SHMEM_ZC
	}
	ctrlParams.Flags = flags
	return ctrlParams
}

func sizeShift(n int) int {
	s := 0
	for ; n > 1; n >>= 1 {
		s++
	}
	return s
}

// fuaHonored reports whether the server acts on per-I/O FUA: a Handler is
// trusted to (it sees FlagFUA); an integrity Backend needs the combined capability.
func fuaHonored(params DeviceParams) bool {
	if params.Handler != nil {
		return true
	}
	if params.Integrity != nil {
		_, ok := params.Backend.(IntegrityFUABackend)
		return ok
	}
	if _, ok := params.Backend.(ZeroCopyBackend); ok && params.EnableZeroCopy {
		return true // zero-copy writes with FUA use RWF_DSYNC
	}
	_, ok := params.Backend.(FUABackend)
	return ok
}
