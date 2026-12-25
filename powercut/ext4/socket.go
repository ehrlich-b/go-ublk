// Package ext4 runs device-free power-cut experiments on regular files with
// dynamically linked e2fsprogs on 64-bit Linux.
package ext4

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"ublk.ehrlich.dev/go-ublk/powercut"
)

//go:embed shim/io.c
var shim []byte

// Lab owns a private scratch directory and one independently compiled shim.
// Use it serially. The Go program does not link to C.
type Lab struct {
	dir string
}

func NewLab() (*Lab, error) {
	dir, err := os.MkdirTemp("", "powercut-")
	if err != nil {
		return nil, err
	}
	l := &Lab{dir: dir}
	cmd := exec.Command("cc", "-O2", "-Wall", "-Wextra", "-Werror", "-shared", "-fPIC", "-o", "io.so", "-x", "c", "-")
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(shim)
	if out, err := cmd.CombinedOutput(); err != nil {
		l.Close()
		return nil, fmt.Errorf("compile shim: %w: %s", err, out)
	}
	return l, nil
}

func (l *Lab) Close() error { return os.RemoveAll(l.dir) }

// serve handles one process. Sync acknowledges writes already in the overlay.
// The recovery itself is never subject to a second power cut.
func serve(conn *os.File, im *powercut.Image) error {
	defer conn.Close()
	var header [24]byte
	var buf []byte
	read := false
	for {
		_, err := io.ReadFull(conn, header[:])
		if err == io.EOF && read {
			return nil
		}
		if err != nil {
			return fmt.Errorf("image socket (read=%v): %w", read, err)
		}
		op := binary.NativeEndian.Uint64(header[:])
		off := int64(binary.NativeEndian.Uint64(header[8:]))
		size := binary.NativeEndian.Uint64(header[16:])
		if size > 16<<20 {
			return fmt.Errorf("oversized request: %d", size)
		}
		if size > uint64(cap(buf)) {
			buf = make([]byte, size)
		}
		buf = buf[:size]
		var n int
		switch op {
		case 0:
			n, err = im.ReadAt(buf, off)
			if err == io.EOF {
				err = nil
			}
			read = read || n > 0
		case 1:
			if _, err = io.ReadFull(conn, buf); err != nil {
				return err
			}
			n, err = im.WriteAt(buf, off)
		case 2, 3:
			if size != 0 {
				return errors.New("invalid sync request")
			}
		default:
			return fmt.Errorf("unknown socket operation %d", op)
		}
		if err != nil {
			n = -int(unix.EIO)
		}
		binary.NativeEndian.PutUint64(header[:], uint64(n))
		if _, err = conn.Write(header[:8]); err != nil {
			return err
		}
		if op == 0 && n > 0 {
			if _, err = conn.Write(buf[:n]); err != nil {
				return err
			}
		}
	}
}

type result struct {
	stdout, stderr bytes.Buffer
	exit           int
}

// run uses ordinary file I/O for the brute-force oracle and fixture tools.
// Lazy recovery and *all* of its observers share the same Image.
func (l *Lab) run(d *disk, tool string, args ...string) (*result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	path, err := exec.LookPath(tool)
	if err != nil {
		path = filepath.Join("/usr/sbin", tool)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = l.dir
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LD_PRELOAD=")
	r := new(result)
	cmd.Stdout, cmd.Stderr = &r.stdout, &r.stderr
	if d != nil {
		cmd.ExtraFiles = []*os.File{d.file}
	}
	if d != nil && d.lazy != nil {
		fds, socketErr := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if socketErr != nil {
			return nil, socketErr
		}
		parent := os.NewFile(uintptr(fds[0]), "server")
		child := os.NewFile(uintptr(fds[1]), "client")
		cmd.ExtraFiles = append(cmd.ExtraFiles, child)
		cmd.Env = append(cmd.Env, "LD_PRELOAD=./io.so")
		err = cmd.Start()
		child.Close()
		if err != nil {
			parent.Close()
			return nil, err
		}
		socketErr = serve(parent, d.lazy)
		err = cmd.Wait()
		if socketErr != nil {
			return nil, fmt.Errorf("%s %v: %w: %s", tool, args, socketErr, r.stderr.String())
		}
	} else {
		err = cmd.Run()
	}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 || exit.ExitCode() > fsckStatus || tool != "e2fsck" {
			return nil, fmt.Errorf("%s %v: %w: %s", tool, args, err, r.stderr.String())
		}
		r.exit = exit.ExitCode()
	}
	return r, nil
}
