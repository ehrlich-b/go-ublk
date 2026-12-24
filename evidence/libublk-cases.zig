//! The cases behind evidence/libublk-findings.md: what lib-ublk's fake driver
//! accepts that ublk_drv does not. Run from a scratch copy of lib-ublk's src/
//! (libublk-cases.sh does that); lib-ublk is not changed.
const std = @import("std");
const e = @import("engine.zig");
const u = @import("uapi.zig");
const Fake = @import("fake.zig").Fake;
const c = e.c;
const a = std.heap.page_allocator;

fn say(comptime f: []const u8, args: anytype) void {
    var line: [256]u8 = undefined;
    const s = std.fmt.bufPrint(&line, f, args) catch unreachable;
    _ = std.os.linux.write(1, s.ptr, s.len);
}

/// Send one command and return the fake's result.
fn send(f: *Fake, op: u32, cmd: []const u8) i32 {
    const t = f.transport();
    var rc = t.vtable.submit(t.context, op, cmd, 7);
    if (rc != 0) return rc;
    rc = t.vtable.pump(t.context);
    if (rc != 0) return rc;
    return (t.vtable.next(t.context) orelse return -1000).result;
}

pub fn main() !void {
    const ctrl = try Fake.init(a, true, 4);

    // 1. A control command the fake does not implement.
    var mask: [8]u8 = @splat(0xaa);
    var affinity: u.CtrlCmd = .{ .dev_id = 17, .len = mask.len, .addr = @intFromPtr(&mask) };
    var rc = send(ctrl, 0x80207501, std.mem.asBytes(&affinity));
    say("1 GET_QUEUE_AFFINITY result {d}, mask {x}\n", .{ rc, mask });
    affinity.len = 0;
    rc = send(ctrl, 0xc02075ee, std.mem.asBytes(&affinity));
    say("1 command number 0xee, which no driver has: result {d}\n", .{rc});

    // 2a. COMMIT_AND_FETCH on a tag that was never fetched.
    const queue = try Fake.init(a, false, 4);
    const commit: u.IoCmd = .{ .queue = 0, .tag = 0 };
    const t = queue.transport();
    rc = t.vtable.submit(t.context, u.commit, std.mem.asBytes(&commit), 0);
    say("2a COMMIT_AND_FETCH as a tag's first command: accepted with {d}, completions {d}\n", .{ rc, queue.write - queue.read });

    // 2b. START with a pid that is not the sender's, and no tag fetched.
    var info: u.DevInfo = .{ .queues = 1, .depth = 4, .max_io = 4096, .id = 0xffffffff };
    var add: u.CtrlCmd = .{ .dev_id = 0xffffffff, .len = @sizeOf(u.DevInfo), .addr = @intFromPtr(&info) };
    rc = send(ctrl, u.add, std.mem.asBytes(&add));
    // 3. What lib-ublk's own engine puts in ADD_DEV's pid field.
    const engine_fake = try Fake.init(a, true, 4);
    const engine = try e.Ctrl.init(a, engine_fake.transport(), 4096);
    var dev: ?*e.Device = null;
    const opts: c.ublk_device_opts = .{ .size = @sizeOf(c.ublk_device_opts), .version = 1, .dev_id = 0xffffffff, .max_io_bytes = 4096, .queues = 1, .depth = 4, .reserved = 0, .required_features = 0, .preferred_features = 0, .max_memory_bytes = 1 << 30 };
    const added = engine.add(&opts, &dev, 100);
    say("3 the engine's ADD_DEV result {d}: pid it left in the driver {d}\n", .{ added, engine_fake.info.pid });
    const start: u.CtrlCmd = .{ .dev_id = info.id, .data = 1 };
    rc = send(ctrl, u.start, std.mem.asBytes(&start));
    say("2b START with pid 1 (ours is {d}) and no FETCH sent: result {d}\n", .{ std.os.linux.getpid(), rc });
}
