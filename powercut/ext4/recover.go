package ext4

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"ublk.ehrlich.dev/go-ublk/powercut"
)

// Outcome includes a digest of the recursive listings and named file contents.
// A missing file has no entry in Files, distinct from an empty file.
type Outcome struct {
	Exit  int
	Tree  [32]byte
	Files map[string][]byte
	// Errors holds debugfs diagnostics when an unrepaired filesystem
	// prevents an observation. Missing files are normal observations.
	Errors []string
}

type disk struct {
	file *os.File
	lazy *powercut.Image
}

const diskPath = "/proc/self/fd/3"

// e2fsck combines the bits for corrected errors, reboot, remaining
// inconsistencies and operational errors. A damaged journal can make
// reopening the filesystem impossible (4 | 8).
const (
	unrepaired = 4 | 8
	fsckStatus = 1 | 2 | unrepaired
)

// Lazy repairs the supplied image and observes it through the same overlay.
func (l *Lab) Lazy(im *powercut.Image, names ...string) (Outcome, error) {
	return l.recover(im, nil, names)
}

// Plain repairs a complete regular file, without the shim or socket.
func (l *Lab) Plain(data []byte, names ...string) (Outcome, error) {
	return l.recover(nil, data, names)
}

func (l *Lab) recover(im *powercut.Image, data []byte, names []string) (Outcome, error) {
	var out Outcome
	fd, err := unix.MemfdCreate("powercut", unix.MFD_CLOEXEC)
	if err != nil {
		return out, err
	}
	d := &disk{os.NewFile(uintptr(fd), "powercut"), im}
	defer d.file.Close()
	if im != nil {
		err = d.file.Truncate(im.Size())
	} else {
		_, err = d.file.WriteAt(data, 0)
	}
	if err != nil {
		return out, err
	}
	fsck, err := l.run(d, "e2fsck", "-fy", diskPath)
	if err != nil {
		return out, err
	}
	out.Exit = fsck.exit
	h := sha256.New()
	// debugfs ls has no recursive option. Visit by inode to handle names
	// containing spaces and avoid cycles and command interpolation.
	queue := []int{2}
	seen := make(map[int]bool)
	for len(queue) > 0 {
		ino := queue[0]
		queue = queue[1:]
		if seen[ino] {
			continue
		}
		seen[ino] = true
		r, err := l.run(d, "debugfs", "-R", fmt.Sprintf("ls -p <%d>", ino), diskPath)
		if err != nil {
			return out, err
		}
		if msg := diagnostic(r); msg != "" {
			if out.Exit&unrepaired == 0 {
				return out, fmt.Errorf("list inode %d: %s", ino, msg)
			}
			out.Errors = append(out.Errors, msg)
			fmt.Fprintf(h, "dir-error %d %q\n", ino, msg)
		} else if r.stdout.Len() == 0 {
			return out, fmt.Errorf("empty debugfs listing for inode %d", ino)
		}
		fmt.Fprintf(h, "dir %d %d\n", ino, r.stdout.Len())
		h.Write(r.stdout.Bytes())
		for _, line := range strings.Split(r.stdout.String(), "\n") {
			if line == "" {
				continue
			}
			fields := strings.Split(line, "/")
			if len(fields) < 7 {
				return out, fmt.Errorf("invalid debugfs listing %q", line)
			}
			if strings.HasPrefix(fields[2], "04") && fields[5] != "." && fields[5] != ".." {
				child, err := strconv.Atoi(fields[1])
				if err != nil {
					return out, err
				}
				queue = append(queue, child)
			}
		}
	}
	out.Files = make(map[string][]byte)
	for _, name := range names {
		if !strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\n\r\"") {
			return out, fmt.Errorf("invalid absolute file name %q", name)
		}
		r, err := l.run(d, "debugfs", "-R", `cat "`+name+`"`, diskPath)
		if err != nil {
			return out, err
		}
		if msg := diagnostic(r); msg != "" {
			if strings.Contains(msg, "File not found by ext2_lookup") {
				fmt.Fprintf(h, "missing %q\n", name)
			} else if out.Exit&unrepaired != 0 {
				out.Errors = append(out.Errors, msg)
				fmt.Fprintf(h, "file-error %q %q\n", name, msg)
			} else {
				return out, fmt.Errorf("cat %q: %s", name, msg)
			}
			continue
		}
		out.Files[name] = r.stdout.Bytes()
		fmt.Fprintf(h, "file %q %d\n", name, r.stdout.Len())
		h.Write(r.stdout.Bytes())
	}
	copy(out.Tree[:], h.Sum(nil))
	return out, nil
}

// debugfs often exits zero after a failed command. Strip its version banner.
func diagnostic(r *result) string {
	s := r.stderr.String()
	if strings.HasPrefix(s, "debugfs ") {
		_, s, _ = strings.Cut(s, "\n")
	}
	return strings.TrimSpace(s)
}
