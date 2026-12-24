//! What lib-ublk's engine does with each descriptor: refuse it itself, or hand
//! it to the backend, and what it commits. The engine and the fake driver are
//! lib-ublk's own. scripts/libublk-abi.py builds this beside a copy of src/.
const std = @import("std");
const e = @import("engine.zig");
const u = @import("uapi.zig");
const Fake = @import("fake.zig").Fake;
const c = e.c;
const a = std.heap.page_allocator;

const capacity: u64 = 1 << 20;
const max_io: u32 = 128 * 1024;
const last = capacity / 512;
// Library parameter bits: VOLATILE_CACHE 1, READ_ONLY 2, FUA 4, ZERO_RANGES 8.
const param_sets = [_]u32{ 1 | 8, 1 | 4 | 8, 1 | 2 | 8, 1 | 2 | 4 | 8 };
const block_sizes = [_]u32{ 512, 1024, 2048, 4096 };
const ops = [_]u32{ 0, 1, 2, 3, 4, 5, 6, 13, 99 };
const op_flags = [_]u32{ 0, 1 << 13, 1 << 15 }; // wire FUA and NOUNMAP
const sector_counts = [_]u32{ 0, 1, 7, 8, 256, 257, 264, 0xffffffff };
const starts = [_]u64{ 0, 1, 7, 8, last - 8, last, last + 1, (1 << 54) + 8, std.math.maxInt(u64) };

fn say(comptime f: []const u8, args: anytype) void {
    var line: [256]u8 = undefined;
    const s = std.fmt.bufPrint(&line, f, args) catch unreachable;
    _ = std.os.linux.write(1, s.ptr, s.len);
}

fn ok(rc: i32) void {
    if (rc != 0) std.debug.panic("rc {d}", .{rc});
}

/// One line per descriptor: delivered, the range the backend saw, the result.
fn one(q: *e.Queue, io: *Fake, flags: u32, logical: u32, desc: u.IoDesc) !void {
    io.deliver(0, desc, 0);
    var tokens: [1]u64 = undefined;
    var count: u32 = 0;
    ok(q.step(&tokens, &count));
    var info = std.mem.zeroes(c.ublk_request_info);
    if (count == 1) {
        ok(q.request(tokens[0], &info));
        const op = desc.op_flags & 0xff;
        const known = op == 0 or op == 1 or op == 2 or op == 3 or op == 5;
        ok(q.complete(tokens[0], if (known) 0 else -95, if (op < 2) @intCast(info.length_bytes) else 0));
    }
    const delivered = count;
    ok(q.step(&tokens, &count));
    say("{d} {d} {d} {d} {d} {d} {d} {d} {d}\n", .{ flags, logical, desc.op_flags, desc.sectors, desc.sector, delivered, info.offset_bytes, info.length_bytes, io.submissions[0].?.io.result });
}

fn device(flags: u32, logical: u32) !void {
    const ctrl_io = try Fake.init(a, true, 1);
    const ctrl = try e.Ctrl.init(a, ctrl_io.transport(), 4096);
    var dev: ?*e.Device = null;
    const opts: c.ublk_device_opts = .{ .size = @sizeOf(c.ublk_device_opts), .version = 1, .dev_id = 0xffffffff, .max_io_bytes = max_io, .queues = 1, .depth = 1, .reserved = 0, .required_features = 0, .preferred_features = 0, .max_memory_bytes = 1 << 30 };
    ok(ctrl.add(&opts, &dev, 100));
    const p: c.ublk_params = .{ .size = @sizeOf(c.ublk_params), .version = 1, .flags = flags, .reserved0 = 0, .capacity_bytes = capacity, .logical_block_bytes = logical, .physical_block_bytes = 4096, .reserved = .{ 0, 0 } };
    ok(dev.?.setParams(&p, 100));
    ok(dev.?.verify(100));
    const io = try Fake.init(a, false, 1);
    const q = try e.Queue.init(a, dev.?, io.transport(), io.descriptors, 100, 0);
    ctrl_io.registerQueue(io, dev.?.info.id);
    ok(q.prime());
    ok(dev.?.start(100));
    for (ops) |op| for (op_flags) |f| for (sector_counts) |n| for (starts) |s| {
        try one(q, io, flags, logical, .{ .op_flags = op | f, .sectors = n, .sector = s, .addr = 0 });
    };
}

pub fn main() !void {
    say("# flags logical op_flags nr_sectors start_sector delivered offset length result\n", .{});
    for (param_sets) |flags| for (block_sizes) |logical| try device(flags, logical);
}
