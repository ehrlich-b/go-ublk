package kmodel

import (
	"fmt"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"ublk.ehrlich.dev/go-ublk/internal/uapi"
)

// Src is a line of drivers/block/ublk_drv.c in one driver version. Text is
// part of that line, so a citation can be checked against the file.
type Src struct {
	Line int
	Text string
}

// Transition is one step of the driver the model performs and can drop.
type Transition struct {
	Name     string
	From, To string
	Trigger  string
	Src      [3]Src // by Version; zero where the driver has no such step
}

// At renders the transition's source line in version v.
func (t *Transition) At(v Version) string {
	if t.Src[v].Line == 0 {
		return "not in " + v.String()
	}
	return fmt.Sprintf("%s ublk_drv.c:%d", v, t.Src[v].Line)
}

const (
	anyLive = "LIVE, QUIESCED, FAIL_IO"
	liveSet = "ub->dev_info.state = UBLK_S_DEV_LIVE;"
	deadSet = "ub->dev_info.state = UBLK_S_DEV_DEAD;"
)

// Transitions is every step the model performs.
var Transitions = []Transition{
	// Life of a device.
	{"add", "(none)", "DEAD", "ADD_DEV",
		[3]Src{{2430, "ublk_alloc_dev_number"}, {3187, "ublk_alloc_dev_number"}, {4939, "ublk_alloc_dev_number"}}},
	{"set-params", "DEAD", "DEAD, parameters stored", "SET_PARAMS",
		[3]Src{{2659, "types &= UBLK_PARAM_TYPE_ALL"}, {3438, "types &= UBLK_PARAM_TYPE_ALL"}, {5244, "types &= UBLK_PARAM_TYPE_ALL"}}},
	{"open", "char device closed", "UB_STATE_OPEN", "open /dev/ublkcN",
		[3]Src{{1306, "test_and_set_bit(UB_STATE_OPEN"}, {1546, "test_and_set_bit(UB_STATE_OPEN"}, {2421, "test_and_set_bit(UB_STATE_OPEN"}}},
	{"ready", "waiting for FETCH_REQ", "every tag fetched", "the last FETCH_REQ",
		[3]Src{{1634, "complete_all(&ub->completion)"}, {2086, "complete_all(&ub->completion)"}, {3161, "wake_up_var(&ub->nr_queue_ready)"}}},
	{"start", "DEAD", "LIVE", "START_DEV", [3]Src{{2273, liveSet}, {3002, liveSet}, {4732, liveSet}}},
	{"resize", "disk present", "disk present, new capacity", "UPDATE_SIZE",
		[3]Src{{}, {3548, "p->dev_sectors = new_size;"}, {5368, "p->dev_sectors = new_size;"}}},
	{"stop", anyLive, "DEAD", "STOP_DEV, or DEL_DEV", [3]Src{{1610, deadSet}, {2023, deadSet}, {3034, deadSet}}},
	{"try-stop", anyLive, "DEAD", "TRY_STOP_DEV with no opener", [3]Src{{}, {}, {5122, "ublk_ctrl_stop_dev(ub);"}}},
	{"delete", "registered", "char device unlinked", "DEL_DEV, DEL_DEV_ASYNC",
		[3]Src{{2167, "cdev_device_del"}, {2864, "cdev_device_del"}, {4534, "cdev_device_del"}}},
	{"free", "last reference dropped", "(none)", "release of the last reference",
		[3]Src{{2089, "idr_remove"}, {2794, "idr_remove"}, {4458, "idr_remove"}}},
	{"reg-buf", "no buffer at the index", "buffer registered", "REG_BUF", [3]Src{{}, {}, {5661, "ida_alloc_max"}}},
	{"unreg-buf", "buffer registered", "no buffer at the index", "UNREG_BUF", [3]Src{{}, {}, {5785, "ida_free"}}},

	// The server dies, or lets go.
	{"owner-gone", "ublksrv_pid is the server", "ublksrv_pid reads -1, state unchanged", "GET_DEV_INFO after the server exited",
		[3]Src{{}, {3346, "pid_task(pid, PIDTYPE_TGID)"}, {5150, "pid_task(pid, PIDTYPE_TGID)"}}},
	{"cancel", "dispatching", "canceling", "io_uring cancels a command of the closing ring",
		[3]Src{{1419, "ubq->canceling = true;"}, {1865, "ublk_set_canceling(ub, true)"}, {2791, "ublk_set_canceling(ub, true)"}}},
	{"release", "UB_STATE_OPEN, server gone", "exit work queued (v6.12: UB_STATE_OPEN clear)", "last close of /dev/ublkcN",
		[3]Src{{1316, "clear_bit(UB_STATE_OPEN"}, {1771, "schedule_delayed_work(&ub->exit_work, 0)"}, {2671, "schedule_delayed_work(&ub->exit_work, 0)"}}},
	{"timeout", "LIVE, every tag in flight, server gone", "canceling", "request timeout",
		[3]Src{{1238, "ublk_abort_requests(ub, ubq)"}, {}, {}}},
	{"exit-stop", "LIVE", "DEAD", "server gone, no USER_RECOVERY (v6.12 stop_work, later exit work)",
		[3]Src{{2138, "ublk_stop_dev(ub);"}, {1736, "ublk_stop_dev_unlocked(ub);"}, {2629, "ublk_stop_dev_unlocked(ub);"}}},
	{"exit-quiesce", "LIVE", "QUIESCED", "server gone, USER_RECOVERY (v6.12 quiesce_work, later exit work)",
		[3]Src{{1555, "UBLK_S_DEV_QUIESCED"}, {1740, "UBLK_S_DEV_QUIESCED"}, {2633, "UBLK_S_DEV_QUIESCED"}}},
	{"exit-fail-io", "LIVE", "FAIL_IO", "server gone, USER_RECOVERY_FAIL_IO",
		[3]Src{{}, {1742, "UBLK_S_DEV_FAIL_IO"}, {2635, "UBLK_S_DEV_FAIL_IO"}}},
	{"reopen", "UB_STATE_OPEN", "char device closed", "end of the exit work",
		[3]Src{{}, {1754, "clear_bit(UB_STATE_OPEN"}, {2648, "clear_bit(UB_STATE_OPEN"}}},

	// User recovery.
	{"quiesce", "LIVE", "LIVE, canceling", "QUIESCE_DEV",
		[3]Src{{}, {3644, "ublk_set_canceling(ub, true)"}, {5470, "ublk_set_canceling(ub, true)"}}},
	// In v7.4 START_USER_RECOVERY only checks the state; nothing changes.
	{"recovery-start", "QUIESCED, FAIL_IO", "waiting for FETCH_REQ, state unchanged", "START_USER_RECOVERY",
		[3]Src{{2731, "init_completion(&ub->completion)"}, {3479, "init_completion(&ub->completion)"}, {}}},
	{"recovery", "QUIESCED, FAIL_IO", "LIVE", "END_USER_RECOVERY", [3]Src{{2769, liveSet}, {3513, liveSet}, {5333, liveSet}}},

	// One tag, and the requests on it.
	{"fetch", "tag idle", "tag ACTIVE", "FETCH_REQ",
		[3]Src{{1760, "ublk_fill_io_cmd("}, {2295, "ublk_fill_io_cmd("}, {3381, "ublk_fill_io_cmd("}}},
	{"dispatch", "tag ACTIVE", "tag OWNED_BY_SRV", "a request arrives",
		[3]Src{{1076, "UBLK_IO_FLAG_OWNED_BY_SRV"}, {1162, "UBLK_IO_FLAG_OWNED_BY_SRV"}, {1647, "UBLK_IO_FLAG_OWNED_BY_SRV"}}},
	{"ask-data", "tag ACTIVE", "tag OWNED_BY_SRV, NEED_GET_DATA", "a write arrives, UBLK_F_NEED_GET_DATA",
		[3]Src{{1133, "UBLK_IO_FLAG_NEED_GET_DATA"}, {1315, "UBLK_IO_FLAG_NEED_GET_DATA"}, {1821, "UBLK_IO_FLAG_NEED_GET_DATA"}}},
	{"get-data", "tag NEED_GET_DATA", "tag OWNED_BY_SRV", "NEED_GET_DATA",
		[3]Src{{1145, "&= ~UBLK_IO_FLAG_NEED_GET_DATA"}, {2361, "&= ~UBLK_IO_FLAG_NEED_GET_DATA"}, {3456, "&= ~UBLK_IO_FLAG_NEED_GET_DATA"}}},
	{"commit", "tag OWNED_BY_SRV", "tag ACTIVE, request completed", "COMMIT_AND_FETCH_REQ",
		[3]Src{{1787, "ublk_commit_completion"}, {2473, "__ublk_complete_rq("}, {3574, "__ublk_complete_rq("}}},
	{"abort-cmd", "tag ACTIVE", "tag CANCELED, command returns ABORT", "cancel, or STOP_DEV after the disk is gone",
		[3]Src{{1457, "UBLK_IO_RES_ABORT"}, {1904, "UBLK_IO_RES_ABORT"}, {2844, "UBLK_IO_RES_ABORT"}}},
	{"requeue-new", "request arrives while canceling", "request requeued", "USER_RECOVERY without FAIL_IO",
		[3]Src{{1095, "blk_mq_requeue_request"}, {1190, "blk_mq_requeue_request"}, {1675, "blk_mq_requeue_request"}}},
	{"reissue", "tag OWNED_BY_SRV, server gone", "request requeued", "USER_RECOVERY_REISSUE",
		[3]Src{{1067, "blk_mq_requeue_request"}, {1819, "blk_mq_requeue_request"}, {2727, "blk_mq_requeue_request"}}},
	{"fail-inflight", "tag OWNED_BY_SRV, server gone", "request fails with EIO", "no USER_RECOVERY_REISSUE",
		[3]Src{{1069, "ublk_put_req_ref"}, {1821, "io->res = -EIO;"}, {2729, "io->res = -EIO;"}}},
}

// Lookup returns the named transition, or nil.
func Lookup(name string) *Transition {
	for i := range Transitions {
		if Transitions[i].Name == name {
			return &Transitions[i]
		}
	}
	return nil
}

// Names lists every transition name.
func Names() []string {
	names := make([]string, len(Transitions))
	for i, t := range Transitions {
		names[i] = t.Name
	}
	return names
}

// Command is a control command go-ublk sends, with its case in the driver's
// dispatch switch.
type Command struct {
	Nr    uint32
	Name  string
	Doc   string
	Case  [3]Src
	Errno string // errno values the handler itself can return, in any version
}

// Commands is every control command go-ublk sends.
var Commands = []Command{
	{uapi.UBLK_CMD_GET_FEATURES, "GET_FEATURES", "UBLK_F_ALL of the driver", [3]Src{{2916, "GET_FEATURES"}, {3811, "GET_FEATURES"}, {5978, "GET_FEATURES"}}, "EINVAL"},
	{uapi.UBLK_CMD_ADD_DEV, "ADD_DEV", "allocate a device", [3]Src{{2943, "ADD_DEV"}, {3838, "ADD_DEV"}, {6006, "ADD_DEV"}}, "EINVAL EPERM EACCES EINTR EEXIST ENOMEM"},
	{uapi.UBLK_CMD_SET_PARAMS, "SET_PARAMS", "store the disk's parameters", [3]Src{{2958, "SET_PARAMS"}, {3853, "SET_PARAMS"}, {6021, "SET_PARAMS"}}, "EINVAL EACCES"},
	{uapi.UBLK_CMD_GET_PARAMS, "GET_PARAMS", "read them back, with device numbers", [3]Src{{2955, "GET_PARAMS"}, {3850, "GET_PARAMS"}, {6018, "GET_PARAMS"}}, "EINVAL"},
	{uapi.UBLK_CMD_GET_DEV_INFO, "GET_DEV_INFO", "state, pid, geometry, flags", [3]Src{{2939, "GET_DEV_INFO"}, {3834, "GET_DEV_INFO"}, {6002, "GET_DEV_INFO"}}, "EINVAL"},
	{uapi.UBLK_CMD_GET_DEV_INFO2, "GET_DEV_INFO2", "the same, with a path to check permission on", [3]Src{{2940, "GET_DEV_INFO2"}, {3835, "GET_DEV_INFO2"}, {6003, "GET_DEV_INFO2"}}, "EINVAL EPERM"},
	{uapi.UBLK_CMD_GET_QUEUE_AFFINITY, "GET_QUEUE_AFFINITY", "CPUs of one queue", [3]Src{{2952, "GET_QUEUE_AFFINITY"}, {3847, "GET_QUEUE_AFFINITY"}, {6015, "GET_QUEUE_AFFINITY"}}, "EINVAL"},
	{uapi.UBLK_CMD_START_DEV, "START_DEV", "wait for every FETCH_REQ, then add the disk", [3]Src{{2933, "START_DEV"}, {3828, "START_DEV"}, {5995, "START_DEV"}}, "EINVAL EINTR EEXIST EBUSY"},
	{uapi.UBLK_CMD_STOP_DEV, "STOP_DEV", "remove the disk; waits for every request", [3]Src{{2936, "STOP_DEV"}, {3831, "STOP_DEV"}, {5998, "STOP_DEV"}}, ""},
	{uapi.UBLK_CMD_TRY_STOP_DEV, "TRY_STOP_DEV", "STOP_DEV unless the disk is open", [3]Src{{}, {}, {6036, "TRY_STOP_DEV"}}, "ENODEV EBUSY"},
	{uapi.UBLK_CMD_DEL_DEV, "DEL_DEV", "stop, unregister, wait for the number to be free", [3]Src{{2946, "DEL_DEV"}, {3841, "DEL_DEV"}, {6009, "DEL_DEV"}}, "EINTR"},
	{uapi.UBLK_CMD_DEL_DEV_ASYNC, "DEL_DEV_ASYNC", "the same without the wait", [3]Src{{2949, "DEL_DEV_ASYNC"}, {3844, "DEL_DEV_ASYNC"}, {6012, "DEL_DEV_ASYNC"}}, "EINTR"},
	{uapi.UBLK_CMD_START_USER_RECOVERY, "START_USER_RECOVERY", "accept a new server", [3]Src{{2961, "START_USER_RECOVERY"}, {3856, "START_USER_RECOVERY"}, {6024, "START_USER_RECOVERY"}}, "EINVAL EBUSY"},
	{uapi.UBLK_CMD_END_USER_RECOVERY, "END_USER_RECOVERY", "wait for every FETCH_REQ, then go live", [3]Src{{2964, "END_USER_RECOVERY"}, {3859, "END_USER_RECOVERY"}, {6027, "END_USER_RECOVERY"}}, "EINVAL EINTR EBUSY"},
	{uapi.UBLK_CMD_UPDATE_SIZE, "UPDATE_SIZE", "change the capacity", [3]Src{{}, {3862, "UPDATE_SIZE"}, {6030, "UPDATE_SIZE"}}, "ENODEV"},
	{uapi.UBLK_CMD_QUIESCE_DEV, "QUIESCE_DEV", "stop dispatching to the server", [3]Src{{}, {3865, "QUIESCE_DEV"}, {6033, "QUIESCE_DEV"}}, "EOPNOTSUPP ENODEV EINTR EBUSY"},
	{uapi.UBLK_CMD_REG_BUF, "REG_BUF", "register shared memory", [3]Src{{}, {}, {6039, "REG_BUF"}}, "EOPNOTSUPP EINVAL EFAULT ENOMEM"},
	{uapi.UBLK_CMD_UNREG_BUF, "UNREG_BUF", "unregister it", [3]Src{{}, {}, {6042, "UNREG_BUF"}}, "EOPNOTSUPP EINVAL ENOENT"},
}

// CanAnswer reports whether some modelled driver version answers control
// command op with errno e: from its handler, from the lookup and permission
// check every command goes through, or because it does not know the command.
func CanAnswer(op uint32, e syscall.Errno) bool {
	i := slices.IndexFunc(Commands, func(c Command) bool { return c.Nr == op&0xff })
	if i < 0 {
		return false
	}
	switch c := Commands[i]; e {
	case syscall.ENODEV:
		return c.Name != "ADD_DEV" // GET_FEATURES too: before v6.5 it is looked up as a device
	case syscall.EFAULT, syscall.EPERM, syscall.EINVAL, syscall.EACCES:
		return true // copying the arguments, or the permission check
	case syscall.EOPNOTSUPP, enotsupp:
		return c.Nr >= uapi.UBLK_CMD_GET_FEATURES // newer than the driver
	default:
		return slices.Contains(strings.Fields(c.Errno), unix.ErrnoName(e))
	}
}
