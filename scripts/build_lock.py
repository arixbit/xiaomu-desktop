"""Coordinate MyGo's transient Windows resources across local packaging commands."""
import os
from pathlib import Path
import stat
import subprocess
import time
from contextlib import contextmanager


@contextmanager
def locked(path, timeout=1800, *, dir_fd=None):
    import fcntl

    flags = os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK
    # Concurrent openat(O_CREAT) on macOS can report ENOENT for the losing opener.
    try:
        fd = os.open(path, flags | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=dir_fd)
    except FileExistsError:
        fd = os.open(path, flags, dir_fd=dir_fd)
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise ValueError("invalid lock file")
        deadline = time.monotonic() + timeout
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise TimeoutError(f"等待构建锁超时 {path}，检查持锁进程，不要删除锁文件")
                time.sleep(0.2)
        yield fd
    finally:
        os.close(fd)


@contextmanager
def workspace_lock():
    # MyGo removes leftover mygo_windows_*.syso before *every* platform.
    if os.name != "posix" or not Path(".git").exists():
        yield {}
        return
    git_dir = subprocess.check_output(["git", "rev-parse", "--git-dir"], text=True, timeout=30).strip()
    with locked(Path(git_dir) / "xiaomu.lock") as fd:
        if any(Path("cmd/xiaomu").glob("mygo_windows_*.syso")):
            raise ValueError("发现已有 MyGo syso，请确认没有构建运行并人工核查残留")
        yield {"pass_fds": (fd,)}
