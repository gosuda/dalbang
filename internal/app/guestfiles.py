"""Reach the files under the working directory without following a link.

dalbang's Files and the agent's file tools run this as the desktop user,
in the guest's root directory. Each name of a path is opened relative to the directory before it
with O_NOFOLLOW, so a symbolic link anywhere on the path fails the walk
instead of leading out of it, even when the link appears during the walk.

    list NAME...        the entries of directory NAME..., each as four
                        NUL-terminated fields: name, kind, size and mtime
    read NAME...        a line with the size, mtime and number of names
                        (hard links) of regular file NAME..., then its bytes
    write NAME...       file NAME... made from the frames on stdin, each a
                        line with its length and then that many bytes, the
                        last of length 0; then a line with its size, mtime
                        and number of names
    rewrite NAME...     as write, making each missing directory on the way
                        and giving the file the mode of the regular file it
                        replaces, as a write into that file would keep it

Exit status 3: a name is missing. 4: a name is of the wrong kind, or a link.
5: stdin ended before the last frame, so nothing was written. 6: the user
may not read or write there.
"""

import errno
import os
import secrets
import stat
import sys
from typing import BinaryIO, NoReturn

MISSING = 3
WRONG_KIND = 4
CUT_SHORT = 5
DENIED = 6

# A directory the walk passes is opened with O_PATH, which needs only the
# search permission the kernel's own walk needs; only a directory listed is
# opened to read. O_PATH is Linux's, as the guest is.
PASS = os.O_PATH | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
LIST = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
CHUNK = 1 << 16
MAX_LENGTH_DIGITS = 20


def exit_for(err: OSError) -> NoReturn:
    """Exit with the status of an error a walk can meet, or raise it."""
    if err.errno == errno.ENOENT:
        sys.exit(MISSING)
    if err.errno in (errno.ENOTDIR, errno.EISDIR, errno.ELOOP):
        sys.exit(WRONG_KIND)
    if err.errno in (errno.EACCES, errno.EPERM):
        sys.exit(DENIED)
    raise err


def walk(names: list[str], make: bool = False) -> int:
    """Return a descriptor of directory names, opened one name at a time,
    each made first if it is missing and make is set."""
    fd = os.open(".", PASS)
    for name in names:
        if make:
            try:
                os.mkdir(name, dir_fd=fd)
            except FileExistsError:
                pass
            except OSError as err:
                exit_for(err)
        fd = step(fd, name, PASS)
    return fd


def step(fd: int, name: str, flags: int) -> int:
    """Return a descriptor of name in directory fd, which it closes."""
    try:
        inner = os.open(name, flags, dir_fd=fd)
    except OSError as err:
        exit_for(err)
    os.close(fd)
    return inner


def kind(mode: int) -> bytes:
    if stat.S_ISREG(mode):
        return b"file"
    if stat.S_ISDIR(mode):
        return b"dir"
    if stat.S_ISLNK(mode):
        return b"link"
    return b"other"


def entry_line(st: os.stat_result) -> bytes:
    return b"%d %d %d\n" % (st.st_size, st.st_mtime_ns, st.st_nlink)


def list_dir(names: list[str]) -> None:
    out = sys.stdout.buffer
    with os.scandir(step(walk(names[:-1]), names[-1], LIST)) as entries:
        for entry in entries:
            try:
                st = entry.stat(follow_symlinks=False)
            except FileNotFoundError:
                continue
            except OSError as err:
                exit_for(err)
            fields = (os.fsencode(entry.name), kind(st.st_mode), b"%d" % st.st_size, b"%d" % st.st_mtime_ns)
            out.write(b"".join(field + b"\0" for field in fields))


def read_file(names: list[str]) -> None:
    parent = walk(names[:-1])
    try:
        fd = os.open(names[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC, dir_fd=parent)
    except OSError as err:
        exit_for(err)
    st = os.fstat(fd)
    if not stat.S_ISREG(st.st_mode):
        sys.exit(WRONG_KIND)
    out = sys.stdout.buffer
    out.write(entry_line(st))
    left = st.st_size
    while left > 0:
        chunk = os.read(fd, min(left, CHUNK))
        if not chunk:
            break
        out.write(chunk)
        left -= len(chunk)


def copy_frames(src: BinaryIO, dst: BinaryIO) -> bool:
    """Copy the frames of src to dst; return whether the last one came."""
    while True:
        line = src.readline(MAX_LENGTH_DIGITS + 1)
        if not line.endswith(b"\n") or not line[:-1].isdigit():
            return False
        length = int(line)
        if length == 0:
            return True
        data = src.read(length)
        if len(data) != length:
            return False
        dst.write(data)


def write_file(names: list[str], rewrite: bool = False) -> None:
    parent = walk(names[:-1], rewrite)
    name = names[-1]
    mode = None
    try:
        old = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if stat.S_ISDIR(old.st_mode):
            sys.exit(WRONG_KIND)
        if rewrite and stat.S_ISREG(old.st_mode):
            mode = stat.S_IMODE(old.st_mode)
    except FileNotFoundError:
        pass
    except OSError as err:
        exit_for(err)
    temp = ".dalbang-upload-" + secrets.token_hex(8)
    try:
        fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o666, dir_fd=parent)
    except OSError as err:
        exit_for(err)
    try:
        with os.fdopen(fd, "wb") as dst:
            if mode is not None:
                os.fchmod(dst.fileno(), mode)
            if not copy_frames(sys.stdin.buffer, dst):
                sys.exit(CUT_SHORT)
            dst.flush()
            st = os.fstat(dst.fileno())
        os.rename(temp, name, src_dir_fd=parent, dst_dir_fd=parent)
    except BaseException as err:
        os.unlink(temp, dir_fd=parent)
        if isinstance(err, OSError):
            exit_for(err)
        raise
    sys.stdout.buffer.write(entry_line(st))


OPS = {
    "list": list_dir,
    "read": read_file,
    "write": write_file,
    "rewrite": lambda names: write_file(names, rewrite=True),
}

OPS[sys.argv[1]](sys.argv[2:])
