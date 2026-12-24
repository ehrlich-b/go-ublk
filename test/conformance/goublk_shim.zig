//! C entry points that put go-ublk on lib-ublk's fake driver, for test/conformance.
//! run.py copies this into the src/ of a scratch lib-ublk checkout and builds it
//! there as libgoublkfake.so; lib-ublk itself is unchanged.
//! Everything below engine.Transport (the fake driver, the I/O client, the
//! event records) is lib-ublk's own code. lib-ublk's engine is not used: the
//! Device and Queue here only carry what the fake reads from them.
const std = @import("std");
const engine = @import("engine.zig");
const driver = @import("conformance_driver.zig");
const u = @import("uapi.zig");

pub const fake_driver = true; // linux.zig traps any real device open

const State = engine.State;
const Session = struct { ctrl: *engine.Ctrl, dev: engine.Device, sequence: u64 = 0 };
var session: ?*Session = null;

fn known(op: u32) bool {
    return switch (op) {
        u.get_features, u.get_info, u.add, u.del, u.start, u.stop, u.set_params, u.get_params => true,
        else => false,
    };
}

export fn goublk_open() i32 {
    var failure: i32 = 0;
    const a = driver.allocator();
    const s = a.create(Session) catch return -12;
    const ctrl = driver.ctrlOpen(a, &failure) catch return if (failure != 0) failure else -12;
    s.* = .{ .ctrl = ctrl, .dev = .{ .ctrl = ctrl, .info = .{}, .budget = 0 } };
    session = s;
    return 0;
}

/// One control command: the 32 bytes go-ublk put in the SQE. Callers serialize.
export fn goublk_ctrl(op: u32, cmd: *const [32]u8, modelled: *i32) i32 {
    const s = session.?;
    modelled.* = @intFromBool(known(op));
    const c = std.mem.bytesToValue(u.CtrlCmd, cmd);
    // The fake's queue adapters read the device state, as they do under the engine.
    if (op == u.start) s.dev.state.store(.starting, .release);
    if (op == u.stop) s.dev.state.store(.stopping, .release);
    s.sequence += 1;
    const io = s.ctrl.io;
    var rc = io.submit(op, cmd, s.sequence);
    if (rc != 0) return rc;
    rc = io.pump();
    if (rc != 0) return rc;
    const reply = io.next() orelse return -5;
    if (reply.id != s.sequence) return -71;
    if (reply.result == 0) switch (op) {
        u.add => s.dev.info = @as(*align(1) const u.DevInfo, @ptrFromInt(c.addr)).*,
        u.start => s.dev.state.store(.live, .release),
        u.stop => s.dev.state.store(.stopped, .release),
        else => {},
    };
    return reply.result;
}

/// Where lib-ublk expects this queue's descriptors in the /dev/ublkcN mapping.
export fn goublk_desc_map(id: u16, offset: *u64, length: *u64) i32 {
    const s = session.?;
    const g = u.descriptorMap(id, s.dev.info.depth, s.dev.info.desc_size, s.ctrl.page) catch return -22;
    offset.* = g.offset;
    length.* = g.length;
    return 0;
}

/// Bytes of the /dev/ublkcN mapping up to the last queue's descriptors.
export fn goublk_char_size() i64 {
    var offset: u64 = 0;
    var length: u64 = 0;
    if (goublk_desc_map(session.?.dev.info.queues - 1, &offset, &length) != 0) return -22;
    return @intCast(offset + length);
}

export fn goublk_queue_open(id: u16, out: *?*engine.Queue) i32 {
    var failure: i32 = 0;
    out.* = driver.queueOpen(driver.allocator(), &session.?.dev, id, &failure) catch
        return if (failure != 0) failure else -22;
    return 0;
}

export fn goublk_queue_fd(q: *engine.Queue) i32 {
    return q.io.fds()[0];
}

/// One per-tag command: the 16 bytes go-ublk put in the SQE.
export fn goublk_queue_submit(q: *engine.Queue, op: u32, cmd: *const [16]u8) i32 {
    const c = std.mem.bytesToValue(u.IoCmd, cmd);
    if (c.tag >= q.slots.len) return -22;
    // The fake records the opcode of a fetch without checking it.
    const slot = &q.slots[c.tag];
    if (op != (if (slot.phase == .unused) u.fetch else u.commit) or c.addr == 0) return -22;
    const rc = q.io.submit(op, cmd, c.tag);
    if (rc == 0) slot.phase = .inflight;
    return rc;
}

/// Let the fake make progress and take one completion. 1: got one, 0: none.
/// desc is the queue's descriptor array as the server mapped it.
export fn goublk_queue_next(q: *engine.Queue, desc: [*]u8, tag: *u16, result: *i32) i32 {
    var rc = q.io.signals();
    if (rc < 0) return rc;
    rc = q.io.pump();
    if (rc != 0) return rc;
    const reply = q.io.next() orelse return 0;
    tag.* = @intCast(reply.id);
    result.* = reply.result;
    if (reply.result == 0) @memcpy(desc[reply.id * 24 ..][0..24], q.descriptors[reply.id * 24 ..][0..24]);
    return 1;
}

export fn goublk_queue_close(q: *engine.Queue) void {
    const a = q.allocator;
    const dev = q.dev;
    const id = q.id;
    q.io.close();
    dev.queues[id] = null;
    a.free(q.buffers);
    a.free(q.slots);
    a.destroy(q);
}

export fn goublk_close() void {
    const s = session.?;
    session = null;
    _ = s.ctrl.close();
    driver.allocator().destroy(s);
}
