// Linux, 64-bit. Only the scratch inode is virtual, including after reopen.
// The single-threaded client inherits its private Unix stream on fd 4.
#define _GNU_SOURCE
#include <errno.h>
#include <stdint.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <unistd.h>

static struct stat image;

__attribute__((constructor)) static void init(void) {
    if (fstat(3, &image) || !S_ISREG(image.st_mode))
        _exit(125);
}

static int target(int fd) {
    struct stat s;
    return fd != 4 && fstat(fd, &s) == 0 &&
           s.st_dev == image.st_dev && s.st_ino == image.st_ino;
}

static void transfer(int sending, void *p, size_t n) {
    while (n) {
        ssize_t k = sending ? send(4, p, n, MSG_NOSIGNAL) : recv(4, p, n, 0);
        if (k < 0 && errno == EINTR)
            continue;
        if (k <= 0)
            _exit(125);
        p = (char *)p + k;
        n -= k;
    }
}

// Native-endian words: opcode, offset, size, optional write payload.
// Reply: signed result, then that many bytes for a successful read.
enum { READ, WRITE, SYNC, DATASYNC };
static ssize_t request(int op, off64_t off, void *buf, size_t n) {
    uint64_t header[] = {op, off, n};
    int64_t result;
    transfer(1, header, sizeof header);
    if (op == WRITE)
        transfer(1, buf, n);
    transfer(0, &result, sizeof result);
    if (result < 0) {
        errno = -result;
        return -1;
    }
    if ((uint64_t)result > n)
        _exit(125);
    if (op == READ)
        transfer(0, buf, result);
    return result;
}

ssize_t pread64(int fd, void *buf, size_t n, off64_t off) {
    return target(fd) ? request(READ, off, buf, n) :
                        syscall(SYS_pread64, fd, buf, n, off);
}

ssize_t pwrite64(int fd, const void *buf, size_t n, off64_t off) {
    return target(fd) ? request(WRITE, off, (void *)buf, n) :
                        syscall(SYS_pwrite64, fd, buf, n, off);
}

ssize_t pread(int fd, void *buf, size_t n, off_t off) {
    return pread64(fd, buf, n, off);
}

ssize_t pwrite(int fd, const void *buf, size_t n, off_t off) {
    return pwrite64(fd, buf, n, off);
}

// Also cover seek + read/write fallbacks.
static ssize_t sequential(int fd, int op, void *buf, size_t n) {
    off_t off = lseek(fd, 0, SEEK_CUR);
    if (off < 0)
        return -1;
    ssize_t k = request(op, off, buf, n);
    if (k > 0 && lseek(fd, k, SEEK_CUR) < 0)
        return -1;
    return k;
}

ssize_t read(int fd, void *buf, size_t n) {
    return target(fd) ? sequential(fd, READ, buf, n) :
                        syscall(SYS_read, fd, buf, n);
}

ssize_t write(int fd, const void *buf, size_t n) {
    return target(fd) ? sequential(fd, WRITE, (void *)buf, n) :
                        syscall(SYS_write, fd, buf, n);
}

int fsync(int fd) {
    return target(fd) ? request(SYNC, 0, NULL, 0) : syscall(SYS_fsync, fd);
}

int fdatasync(int fd) {
    return target(fd) ? request(DATASYNC, 0, NULL, 0) : syscall(SYS_fdatasync, fd);
}
