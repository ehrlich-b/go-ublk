"""Shared check definitions and serial receipt format."""

import json
import re
from pathlib import Path


KERNEL = "6.12.115+deb13.1-cloud-amd64"
CRC_BYTES = {"verify-q1": 256 << 20, "verify-q2": 256 << 20, "verify-fresh": 32 << 20}
CRASH_ROWS = tuple(f"sigkill-{n:02d}" for n in range(1, 11))
ROWS = ("verify-q1", "verify-q2", "sigterm-under-io", *CRASH_ROWS, "verify-fresh")
SERIAL_PREFIX = "GO_UBLK_GUEST_"


def validate_rows(rows, require_pass):
    if not isinstance(rows, list) or any(not isinstance(row, dict) for row in rows):
        raise ValueError("expected a list of receipt rows")
    if [row.get("id") for row in rows] != list(ROWS):
        raise ValueError("missing, duplicate, reordered or unexpected receipt rows")
    for row in rows:
        if row.get("status") not in {"PASS", "FAIL"}:
            raise ValueError(f"{row['id']}: expected PASS or FAIL")
        if require_pass and row["status"] != "PASS":
            raise ValueError(f"{row['id']}: {row['status']} ({row.get('detail')})")


def verify_fio(path, row):
    result = json.loads(path.read_text())
    job, = result["jobs"]
    if job["error"] != 0 or any(job[direction]["io_bytes"] != CRC_BYTES[row]
                               for direction in ("write", "read")):
        raise ValueError(f"{row}: expected exactly {CRC_BYTES[row]} bytes written and verified")
    options = job["job options"]
    if options.get("verify") != "crc32c" or options.get("do_verify") != "1":
        raise ValueError(f"{row}: missing CRC32C verification options")


def serial_receipt(path):
    """Read the unique kernel and result trailer and every row from raw serial."""
    lines = path.read_text(errors="replace").splitlines()

    def records(key):
        prefix = SERIAL_PREFIX + key + "="
        return [line[len(prefix):] for line in lines if line.startswith(prefix)]

    kernel, = records("KERNEL")
    result, = records("EXIT")
    if kernel != KERNEL or result not in {"0", "1"}:
        raise ValueError("unexpected guest kernel or exit status")
    rows = [json.loads(line) for line in records("ROW")]
    validate_rows(rows, require_pass=False)
    if (result == "0") != all(row["status"] == "PASS" for row in rows):
        raise ValueError("guest exit disagrees with row results")
    return rows, int(result), records("DATA")


def expected_logs(row):
    logs = [row + ".server.log"]
    if row in CRC_BYTES or row == "sigterm-under-io":
        logs += [row + ".fio.json", row + ".fio.log"]
    if row in CRASH_ROWS:
        logs += [row + ".reap.log"]
    return logs


def valid_log_name(name):
    return name == "guest.log" or any(name in expected_logs(row) for row in ROWS)


def block_device(name):
    return re.fullmatch(r"/dev/ublkb[0-9]+", name) is not None


def matches_device_pair(name, devices):
    return block_device(name) and devices == [name, name.replace("/ublkb", "/ublkc")]


def require_row_logs(logs, row):
    for name in expected_logs(row):
        if name not in logs:
            raise ValueError(f"{row}: missing {name} from serial archive")


def require_devices_before_reap(devices):
    if not isinstance(devices, list) or not devices:
        raise ValueError("missing ublk nodes before reap")


def verify_measurements(folder, row):
    name, detail = row["id"], row["detail"]
    for filename in expected_logs(name):
        if not (folder / filename).is_file():
            raise ValueError(f"{name}: missing {filename}")
    if not matches_device_pair(detail["block"], detail["devices_before"]):
        raise ValueError(f"{name}: missing the live block and character nodes")
    if detail["devices_after"] != []:
        raise ValueError(f"{name}: device nodes remain")
    if name in CRC_BYTES:
        queues = 1 if name == "verify-q1" else 2
        if detail["queues"] != queues or detail["server_exit"] != 0:
            raise ValueError(f"{name}: wrong queue count or server exit")
        verify_fio(Path(folder) / (name + ".fio.json"), name)
    elif name == "sigterm-under-io":
        if (detail["signal"] != "SIGTERM" or detail["server_exit"] != 0
                or not 0 <= detail["completed_before"] < detail["completed_after"]
                or detail["fio_running_at_signal"] is not True):
            raise ValueError(f"{name}: missing successful shutdown during fio progress")
    else:
        require_devices_before_reap(detail.get("devices_after_kill"))
        if (detail["signal"] != "SIGKILL" or detail["server_exit"] != -9
                or detail["reap_command"] != ["ublk-mem", "--del=all"] or detail["reap_exit"] != 0):
            raise ValueError(f"{name}: missing server crash or successful reap")


def serial_logs(chunks):
    """Decode regular, uniquely named guest logs without extracting archive paths."""
    import base64
    import io
    import tarfile

    archive = b"".join(base64.b64decode(chunk, validate=True) for chunk in chunks)
    logs = {}
    with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as source:
        for member in source:
            name = member.name
            if not member.isfile() or not valid_log_name(name) or name in logs:
                raise ValueError(f"unexpected guest log: {name}")
            with source.extractfile(member) as stream:
                logs[name] = stream.read()
    if "guest.log" not in logs:
        raise ValueError("missing guest setup log")
    return logs
