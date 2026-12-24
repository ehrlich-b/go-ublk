package uapi

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Generated from lib-ublk by scripts/libublk-abi.py; `make conformance` checks
// that it is current.
//
//go:embed testdata/libublk-abi.txt
var libublkABI string

// libCommands pairs each command number in lib-ublk's src/uapi.zig with ours.
var libCommands = map[string]struct {
	name  string
	value uint64
}{
	"get_features":   {"UBLK_U_CMD_GET_FEATURES", UBLK_U_CMD_GET_FEATURES},
	"get_info":       {"UBLK_U_CMD_GET_DEV_INFO", UBLK_U_CMD_GET_DEV_INFO},
	"add":            {"UBLK_U_CMD_ADD_DEV", UBLK_U_CMD_ADD_DEV},
	"del":            {"UBLK_U_CMD_DEL_DEV", UBLK_U_CMD_DEL_DEV},
	"start":          {"UBLK_U_CMD_START_DEV", UBLK_U_CMD_START_DEV},
	"stop":           {"UBLK_U_CMD_STOP_DEV", UBLK_U_CMD_STOP_DEV},
	"set_params":     {"UBLK_U_CMD_SET_PARAMS", UBLK_U_CMD_SET_PARAMS},
	"get_params":     {"UBLK_U_CMD_GET_PARAMS", UBLK_U_CMD_GET_PARAMS},
	"begin_recovery": {"UBLK_U_CMD_START_USER_RECOVERY", UBLK_U_CMD_START_USER_RECOVERY},
	"end_recovery":   {"UBLK_U_CMD_END_USER_RECOVERY", UBLK_U_CMD_END_USER_RECOVERY},
	"fetch":          {"UBLK_U_IO_FETCH_REQ", UBLK_U_IO_FETCH_REQ},
	"commit":         {"UBLK_U_IO_COMMIT_AND_FETCH_REQ", UBLK_U_IO_COMMIT_AND_FETCH_REQ},
	"need_data":      {"UBLK_U_IO_NEED_GET_DATA", UBLK_U_IO_NEED_GET_DATA},
}

// libConstants maps the other constants of src/uapi.zig to ours.
var libConstants = map[string]uint64{
	"user_recovery": UBLK_F_USER_RECOVERY, "recovery_reissue": UBLK_F_USER_RECOVERY_REISSUE,
	"recovery_flags": UBLK_F_USER_RECOVERY | UBLK_F_USER_RECOVERY_REISSUE,
	"encoded":        UBLK_F_CMD_IOCTL_ENCODE, "comp_in_task": UBLK_F_URING_CMD_COMP_IN_TASK,
	"per_io_daemon": UBLK_F_PER_IO_DAEMON, "buf_reg_off_daemon": UBLK_F_BUF_REG_OFF_DAEMON,
	"safe_stop_dev": UBLK_F_SAFE_STOP_DEV,
	// The flags lib-ublk lets the kernel report back on a copy-mode device.
	"copy_flags": UBLK_F_URING_CMD_COMP_IN_TASK | UBLK_F_CMD_IOCTL_ENCODE | UBLK_F_PER_IO_DAEMON |
		UBLK_F_BUF_REG_OFF_DAEMON | UBLK_F_SAFE_STOP_DEV | UBLK_F_USER_RECOVERY | UBLK_F_USER_RECOVERY_REISSUE,
	"max_depth": UBLK_MAX_QUEUE_DEPTH, "basic_fua": UBLK_ATTR_FUA, "params_devt": UBLK_PARAM_TYPE_DEVT,
}

// theirConstants is every constant we expect of src/uapi.zig, with our value.
func theirConstants() map[string]uint64 {
	all := maps.Clone(libConstants)
	for name, command := range libCommands {
		all[name] = command.value
	}
	return all
}

// headerWire maps the macros of lib-ublk's C header that are wire values.
var headerWire = map[string]uint64{
	"UBLK_OP_READ": UBLK_IO_OP_READ, "UBLK_OP_WRITE": UBLK_IO_OP_WRITE, "UBLK_OP_FLUSH": UBLK_IO_OP_FLUSH,
	"UBLK_OP_DISCARD": UBLK_IO_OP_DISCARD, "UBLK_OP_WRITE_ZEROES": UBLK_IO_OP_WRITE_ZEROES,
	"UBLK_AUTO_ID": uint64(^uint32(0)), // dev_id of a new device
}

// headerLibrary lists, by prefix, the header's macros that are lib-ublk's own
// numbering and never reach the kernel.
var headerLibrary = map[string]string{
	"UBLK_ABI_":    "version of the library's ABI",
	"UBLK_STRUCT_": "version of the library's records",
	"UBLK_CAP_":    "library capability bits, not UBLK_F_*",
	"UBLK_PARAM_":  "library parameter bits, not UBLK_ATTR_* or UBLK_PARAM_TYPE_*",
	"UBLK_STATE_":  "library handle states, not UBLK_S_DEV_*",
	"UBLK_IO_":     "library request flags; the wire bits are UBLK_IO_F_FUA (13) and UBLK_IO_F_NOUNMAP (15)",
	"UBLK_BUFFER_": "how the library hands a buffer to its caller",
}

// headerRecords are the header's structs: the library's ABI, not the kernel's.
var headerRecords = []string{
	"ublk_features", "ublk_device_opts", "ublk_params", "ublk_device_info",
	"ublk_request_info", "ublk_queue_fds", "ublk_diagnostic",
}

// libAbsent are go-ublk's commands for which lib-ublk has no constant.
var libAbsent = map[string]string{
	"UBLK_U_CMD_GET_QUEUE_AFFINITY": "lib-ublk leaves CPU affinity to its caller",
	"UBLK_U_CMD_GET_DEV_INFO2":      "unprivileged devices are not supported",
	"UBLK_U_CMD_DEL_DEV_ASYNC":      "lib-ublk deletes synchronously",
	"UBLK_U_CMD_UPDATE_SIZE":        "no online resize",
	"UBLK_U_CMD_QUIESCE_DEV":        "no planned hand-off",
	"UBLK_U_CMD_TRY_STOP_DEV":       "no safe stop",
	"UBLK_U_CMD_REG_BUF":            "no shared-memory zero copy",
	"UBLK_U_CMD_UNREG_BUF":          "no shared-memory zero copy",
	"UBLK_U_IO_REGISTER_IO_BUF":     "no zero copy",
	"UBLK_U_IO_UNREGISTER_IO_BUF":   "no zero copy",
	"UBLK_U_IO_PREP_IO_CMDS":        "no batch I/O",
	"UBLK_U_IO_COMMIT_IO_CMDS":      "no batch I/O",
	"UBLK_U_IO_FETCH_IO_CMDS":       "no batch I/O",
}

// libStruct pairs one of lib-ublk's wire structs with ours, field for field.
type libStruct struct {
	ours   any
	fields map[string]string
	prefix bool // ours goes on past theirs, which the driver accepts
}

func libStructs() map[string]libStruct {
	basic := map[string]string{
		"attrs": "Attrs", "logical_shift": "LogicalBSShift", "physical_shift": "PhysicalBSShift",
		"opt_shift": "IOOptShift", "min_shift": "IOMinShift", "max_sectors": "MaxSectors",
		"chunk_sectors": "ChunkSectors", "sectors": "DevSectors", "boundary": "VirtBoundaryMask",
	}
	discard := map[string]string{
		"alignment": "DiscardAlignment", "granularity": "DiscardGranularity",
		"max_discard_sectors": "MaxDiscardSectors", "max_write_zeroes_sectors": "MaxWriteZeroesSectors",
		"max_segments": "MaxDiscardSegments", "reserved": "Reserved0",
	}
	return map[string]libStruct{
		"CtrlCmd": {ours: &UblksrvCtrlCmd{}, fields: map[string]string{
			"dev_id": "DevID", "queue_id": "QueueID", "len": "Len", "addr": "Addr", "data": "Data",
			"dev_path_len": "DevPathLen", "pad": "Pad", "reserved": "Reserved"}},
		"DevInfo": {ours: &UblksrvCtrlDevInfo{}, fields: map[string]string{
			"queues": "NrHwQueues", "depth": "QueueDepth", "state": "State", "desc_size": "IODescSize",
			"max_io": "MaxIOBufBytes", "id": "DevID", "pid": "UblksrvPID", "pad": "Pad1", "flags": "Flags",
			"server_flags": "UblksrvFlags", "uid": "OwnerUID", "gid": "OwnerGID",
			"reserved1": "Reserved1", "reserved2": "Reserved2"}},
		"IoCmd": {ours: &UblksrvIOCmd{}, fields: map[string]string{
			"queue": "QID", "tag": "Tag", "result": "Result", "addr": "Addr"}},
		"IoDesc": {ours: &UblksrvIODesc{}, fields: map[string]string{
			"op_flags": "OpFlags", "sectors": "NrSectors", "sector": "StartSector", "addr": "Addr"}},
		"Basic":   {ours: &UblkParamBasic{}, fields: basic},
		"Discard": {ours: &UblkParamDiscard{}, fields: discard},
		"Params": {ours: &UblkParams{}, prefix: true, fields: map[string]string{
			"len": "Len", "types": "Types", "basic": "Basic", "discard": "Discard",
			"basic.*": "", "discard.*": ""}},
	}
}

type abiCheck struct {
	structs map[string]libStruct
	seen    map[string]bool // what the table covered, to find what it left out
	wrong   []string
}

func (c *abiCheck) failf(format string, args ...any) {
	c.wrong = append(c.wrong, fmt.Sprintf(format, args...))
}

func (c *abiCheck) value(key, theirs string, ours map[string]uint64, name string) {
	want, ok := ours[name]
	if !ok {
		c.failf("%s: no go-ublk counterpart is recorded", key)
		return
	}
	c.seen[key] = true
	if got, err := strconv.ParseUint(theirs, 10, 64); err != nil || got != want {
		c.failf("%s is %s in lib-ublk and %d in go-ublk", key, theirs, want)
	}
}

func (c *abiCheck) header(kind, name string, rest []string) {
	if kind != "const" {
		record, _, _ := strings.Cut(name, ".")
		if !slices.Contains(headerRecords, record) {
			c.failf("header record %s is neither compared nor listed as the library's", record)
		}
		c.seen["record "+record] = true
		return
	}
	if _, ok := headerWire[name]; ok {
		c.value("header "+name, rest[0], headerWire, name)
		return
	}
	for prefix := range headerLibrary {
		if strings.HasPrefix(name, prefix) {
			c.seen["prefix "+prefix] = true
			return
		}
	}
	c.failf("header macro %s is neither compared nor listed as the library's", name)
}

// field finds our field for lib-ublk's "Struct.field[.field]".
func (c *abiCheck) field(path string) (reflect.Value, reflect.StructField, bool) {
	parts := strings.Split(path, ".")
	s, ok := c.structs[parts[0]]
	if !ok || len(parts) < 2 {
		c.failf("%s: no go-ublk struct is recorded", path)
		return reflect.Value{}, reflect.StructField{}, false
	}
	v := reflect.ValueOf(s.ours).Elem()
	var f reflect.StructField
	names := s.fields
	for i, part := range parts[1:] {
		name := names[part]
		if f, ok = v.Type().FieldByName(name); !ok {
			c.failf("%s: no go-ublk field is recorded", path)
			return reflect.Value{}, f, false
		}
		v = v.FieldByName(name)
		if i+2 < len(parts) {
			names = c.structs[map[string]string{"basic": "Basic", "discard": "Discard"}[part]].fields
		}
	}
	return v, f, true
}

func (c *abiCheck) layout(path, offset, size string) {
	_, f, ok := c.field(path)
	if !ok {
		return
	}
	c.seen["field "+path] = true
	if got := fmt.Sprint(f.Offset, " ", f.Type.Size()); got != offset+" "+size {
		c.failf("%s is at offset and size %s %s in lib-ublk and %s in go-ublk", path, offset, size, got)
	}
}

func (c *abiCheck) set(path, value string) {
	v, _, ok := c.field(path)
	if !ok {
		return
	}
	c.seen["value "+path] = true
	var err error
	if v.CanInt() {
		var n int64
		n, err = strconv.ParseInt(value, 10, v.Type().Bits())
		v.SetInt(n)
	} else {
		var n uint64
		n, err = strconv.ParseUint(value, 10, v.Type().Bits())
		v.SetUint(n)
	}
	if err != nil {
		c.failf("%s: %s does not fit go-ublk's field: %v", path, value, err)
	}
}

// image marshals our struct, holding lib-ublk's values, and compares the bytes.
// This exercises marshal.go, not only the struct definitions.
func (c *abiCheck) image(name, text string) {
	s, ok := c.structs[name]
	theirs, err := hex.DecodeString(text)
	if !ok || err != nil {
		c.failf("image %s: unknown struct or bad bytes", name)
		return
	}
	c.seen["image "+name] = true
	ours := Marshal(s.ours)
	// lib-ublk's parameter record ends in four bytes of padding that len excludes.
	if s.prefix && len(ours) == 60 && len(theirs) == 64 {
		theirs = theirs[:60]
	}
	if !bytes.Equal(ours, theirs) {
		c.failf("%s on the wire:\n lib-ublk %x\n go-ublk  %x", name, theirs, ours)
	}
}

// missing reports everything we expect of the table that it did not say.
func (c *abiCheck) missing() {
	var want []string
	for name := range theirConstants() {
		want = append(want, "const "+name)
	}
	for name := range headerWire {
		want = append(want, "header "+name)
	}
	for prefix := range headerLibrary {
		want = append(want, "prefix "+prefix)
	}
	for _, record := range headerRecords {
		want = append(want, "record "+record)
	}
	for name, s := range c.structs {
		want = append(want, "sizeof "+name, "image "+name)
		for field, ours := range s.fields {
			if ours != "" {
				want = append(want, "field "+name+"."+field)
			}
		}
	}
	for _, key := range want {
		if !c.seen[key] {
			c.failf("the table has no line for %s", key)
		}
	}
}

// uncovered reports fields of ours that no field of theirs was matched with.
func (c *abiCheck) uncovered() {
	for name, s := range c.structs {
		t := reflect.TypeOf(s.ours).Elem()
		named := 0
		for theirs, ours := range s.fields {
			if ours == "" {
				continue
			}
			named++
			if f, ok := t.FieldByName(ours); ok && f.Type.Kind() != reflect.Struct && !c.seen["value "+name+"."+theirs] {
				c.failf("the table has no value for %s.%s", name, theirs)
			}
		}
		if !s.prefix && named != t.NumField() {
			c.failf("%s: %d of go-ublk's %d fields are compared", name, named, t.NumField())
		}
	}
}

func compareABI(table string) []string {
	c := &abiCheck{structs: libStructs(), seen: map[string]bool{}}
	var images [][2]string
	for _, line := range strings.Split(strings.TrimSpace(table), "\n") {
		w := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "#"):
		case len(w) >= 4 && w[0] == "header":
			c.header(w[1], w[2], w[3:])
		case len(w) == 3 && w[0] == "const":
			c.value("const "+w[1], w[2], theirConstants(), w[1])
		case len(w) == 3 && w[0] == "sizeof":
			c.seen["sizeof "+w[1]] = true
			c.size(w[1], w[2])
		case len(w) == 4 && w[0] == "field":
			c.layout(w[1], w[2], w[3])
		case len(w) == 3 && w[0] == "value":
			c.set(w[1], w[2])
		case len(w) == 3 && w[0] == "image":
			images = append(images, [2]string{w[1], w[2]})
		default:
			c.failf("unrecognised line: %q", line)
		}
	}
	// Basic and Discard are compared alone and inside Params, after all values.
	for _, i := range images {
		c.image(i[0], i[1])
	}
	c.missing()
	c.uncovered()
	return c.wrong
}

// size compares struct sizes; lib-ublk's parameter record is a prefix of ours.
func (c *abiCheck) size(name, theirs string) {
	s, ok := c.structs[name]
	if !ok {
		c.failf("sizeof %s: no go-ublk struct is recorded", name)
		return
	}
	n, err := strconv.Atoi(theirs)
	ours := int(reflect.TypeOf(s.ours).Elem().Size())
	if err != nil || (!s.prefix && n != ours) || (s.prefix && n > ours) {
		c.failf("sizeof %s is %s in lib-ublk and %d in go-ublk", name, theirs, ours)
	}
}

func TestABIMatchesLibUblk(t *testing.T) {
	for _, problem := range compareABI(libublkABI) {
		t.Error(problem)
	}
	compared := map[string]bool{}
	for _, command := range libCommands {
		compared[command.name] = true
	}
	for _, m := range regexp.MustCompile(`(?m)^\s+(UBLK_U_(?:CMD|IO)_\w+)\s*=`).FindAllStringSubmatch(constantsSource, -1) {
		if !compared[m[1]] && libAbsent[m[1]] == "" {
			t.Errorf("%s is neither compared with lib-ublk nor listed as absent from it", m[1])
		}
	}
}

// The comparison must be able to fail: a moved field, a changed value, a line
// taken out and a line it does not know are each reported.
func TestABIMatchesLibUblkCanFail(t *testing.T) {
	for _, tc := range []struct{ name, old, new, report string }{
		{"offset", "field IoDesc.sector 8 8", "field IoDesc.sector 4 8", "IoDesc.sector is at offset"},
		{"constant", "const add 3223352580", "const add 3223352581", "const add is 3223352581"},
		{"header value", "header const UBLK_OP_WRITE 1", "header const UBLK_OP_WRITE 4", "UBLK_OP_WRITE is 4"},
		{"wire bytes", "image CtrlCmd 01", "image CtrlCmd ff", "CtrlCmd on the wire"},
		{"missing line", "const fetch 3222304032\n", "", "no line for const fetch"},
		{"missing value", "value DevInfo.pid ", "# ", "no value for DevInfo.pid"},
		{"new constant", "const fetch", "const novel 1\nconst fetch", "novel"},
		{"new field", "sizeof IoCmd 16", "sizeof IoCmd 16\nfield IoCmd.extra 16 8", "IoCmd.extra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			altered := strings.Replace(libublkABI, tc.old, tc.new, 1)
			if altered == libublkABI {
				t.Fatalf("the table has no %q", tc.old)
			}
			if got := strings.Join(compareABI(altered), "\n"); !strings.Contains(got, tc.report) {
				t.Errorf("report %q does not mention %q", got, tc.report)
			}
		})
	}
}
