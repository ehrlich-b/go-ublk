//! Print every wire constant and struct layout in lib-ublk's src/uapi.zig.
//! scripts/libublk-abi.py builds this beside a copy of that file.
const std = @import("std");
const u = @import("uapi.zig");

fn say(comptime f: []const u8, args: anytype) void {
    var line: [4096]u8 = undefined;
    const s = std.fmt.bufPrint(&line, f, args) catch unreachable;
    _ = std.os.linux.write(1, s.ptr, s.len);
}

/// The value of every field, nested ones included, as decimals.
fn values(comptime path: []const u8, v: anytype) void {
    inline for (std.meta.fields(@TypeOf(v))) |f| {
        const name = path ++ "." ++ f.name;
        if (@typeInfo(f.type) == .@"struct")
            values(name, @field(v, f.name))
        else
            say("value {s} {d}\n", .{ name, @field(v, f.name) });
    }
}

/// A struct whose every byte differs from its neighbours, so that a field moved
/// or resized anywhere shows in its image.
fn image(comptime name: []const u8, comptime T: type) void {
    var v: T = undefined;
    for (std.mem.asBytes(&v), 0..) |*b, i| b.* = @truncate(i + 1);
    // len and types say which blocks a parameter record carries: BASIC and DISCARD.
    if (T == u.Params) {
        v.len = 60;
        v.types = 3;
    }
    values(name, v);
    say("image {s} {x}\n", .{ name, std.mem.asBytes(&v) });
}

pub fn main() void {
    @setEvalBranchQuota(10000);
    inline for (@typeInfo(u).@"struct".decls) |d| {
        const v = @field(u, d.name);
        switch (@typeInfo(@TypeOf(v))) {
            .int, .comptime_int => say("const {s} {d}\n", .{ d.name, v }),
            .type => {
                // MapGeometry is the engine's arithmetic, not a wire struct.
                if (!std.mem.eql(u8, d.name, "MapGeometry")) {
                    say("sizeof {s} {d}\n", .{ d.name, @sizeOf(v) });
                    inline for (std.meta.fields(v)) |f| say("field {s}.{s} {d} {d}\n", .{ d.name, f.name, @offsetOf(v, f.name), @sizeOf(f.type) });
                    image(d.name, v);
                }
            },
            .@"fn" => {},
            else => @compileError("unhandled declaration " ++ d.name),
        }
    }
}
