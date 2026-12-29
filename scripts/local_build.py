"""Local POSIX packaging. Only committed, unchanged inventory entries can expire."""
import argparse
from contextlib import contextmanager, ExitStack
import datetime
import hashlib
import json
import os
from pathlib import Path
import platform
import plistlib
import re
import secrets
import stat
import subprocess
import sys
import uuid

from build_lock import locked, workspace_lock

PROJECT = "xiaomu-desktop"
REPORT = "release-info.json"
TARGETS = [f"{system}-{arch}" for system in ("darwin", "windows", "linux")
           for arch in ("amd64", "arm64")]
ID = re.compile("[0-9a-f]{32}")
HASH = re.compile("[0-9a-f]{64}")
DIR_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW


def require(ok, message):
    if not ok:
        raise ValueError(message)


def git(*args):
    return subprocess.check_output(["git", *args], text=True, timeout=30).strip()


def config(path):
    try:
        path.lstat()
    except FileNotFoundError:
        return None, 2
    require(stat.S_ISREG(path.lstat().st_mode), "build.env 必须为普通文件")
    values = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        key, sep, value = line.partition("=")
        require(sep and key in ("XIAOMU_STORAGE_ROOT", "XIAOMU_TEST_KEEP")
                and key not in values, "build.env 字段无效或重复")
        values[key] = value
    raw = values.get("XIAOMU_STORAGE_ROOT", "")
    require(re.fullmatch(r"/Volumes/[\w .-]+", raw) and Path(raw).name not in ("", ".", "..")
            and Path(raw).parent == Path("/Volumes"), "需要 /Volumes 下的单独挂载卷")
    keep = values.get("XIAOMU_TEST_KEEP", "2")
    require(re.fullmatch("[1-9][0-9]*", keep), "XIAOMU_TEST_KEEP 必须为正整数")
    return Path(raw), int(keep)


def volume(root, common):
    require(sys.platform == "darwin" and root.resolve(strict=True) == root
            and os.path.ismount(root), "外置卷未挂载或路径异常")
    info = plistlib.loads(subprocess.check_output(
        ["/usr/sbin/diskutil", "info", "-plist", root], timeout=15))
    require(info.get("MountPoint") == str(root) and info.get("VolumeName") == root.name
            and info.get("FilesystemType") == "apfs" and info.get("Internal") is False
            and info.get("WritableVolume") is True and os.access(root, os.W_OK),
            "需要同名、可写、外置的 APFS 挂载卷")
    identity = str(uuid.UUID(info["VolumeUUID"]))
    pin = common / "xiaomu-storage.uuid"
    with locked(common / "xiaomu-storage.lock"):
        if not os.path.lexists(pin):
            with pin.open("x") as f:
                f.write(identity)
        require(stat.S_ISREG(pin.lstat().st_mode) and pin.read_text() == identity,
                "外置卷 UUID 与本仓库首次使用记录不符")


def mkdirs(root, *parts):
    device = root.stat().st_dev
    for part in parts:
        require(re.fullmatch(r"[a-zA-Z0-9_.-]+", part) and part not in (".", ".."), "非法路径")
        root = root / part
        root.mkdir(mode=0o700, exist_ok=True)
        s = root.lstat()
        require(stat.S_ISDIR(s.st_mode) and s.st_dev == device, f"拒绝链接或跨卷目录 {root}")
    return root


def storage(root, out, release=False):
    if root is None:
        return mkdirs(Path.cwd(), out, "archives" if release else "tests")
    volume(root, Path(git("rev-parse", "--git-common-dir")))
    return mkdirs(root, "Releases" if release else "Builds", PROJECT)


def digest(f):
    h = hashlib.sha256()
    for chunk in iter(lambda: f.read(1024 * 1024), b""):
        h.update(chunk)
    return h.hexdigest()


def file_hash(path):
    require(stat.S_ISREG(path.lstat().st_mode) and path.stat().st_size, f"文件为空或异常 {path}")
    with path.open("rb") as f:
        return digest(f)


def installers(target, version):
    system, arch = target.split("-")
    if system == "darwin":
        return [f"xiaomu-{version}-{arch}.dmg"]
    if system == "windows":
        return [f"xiaomu-setup-{version}-{arch}.exe"]
    rpm = "x86_64" if arch == "amd64" else "aarch64"
    return [f"xiaomu_{version}_{arch}.deb", f"xiaomu-{version}-1.{rpm}.rpm",
            f"xiaomu-{version}-{target}.tar.gz"]


def check_pe(path, machine=None):
    with path.open("rb") as f:
        require(f.read(2) == b"MZ", "无效 PE")
        f.seek(60)
        f.seek(int.from_bytes(f.read(4), "little"))
        require(f.read(4) == b"PE\0\0", "无效 PE 签名")
        cpu = int.from_bytes(f.read(2), "little")
        require(cpu == machine if machine else cpu in (0x14c, 0x8664, 0xaa64), "PE 架构错误")


def verify(out, target, version):
    system, arch = target.split("-")
    folder = out / target
    require(stat.S_ISDIR(folder.lstat().st_mode), "产物目录异常")
    packages = [folder / name for name in installers(target, version)]
    require(not list(folder.glob("update-*.json")), "测试构建出现更新清单")
    sums = (out / "SHA256SUMS").read_text().splitlines()
    artifacts = []
    for package in packages:
        sha = file_hash(package)
        require(f"{sha}  {package.name}" in sums, "MyGo SHA256SUMS 校验失败")
        artifacts.append(dict(name=package.name, path=f"{target}/{package.name}",
                              size=package.stat().st_size, sha256=sha))
    if system == "darwin":
        app = folder / "Xiaomu.app"
        for binary in ("MacOS/Xiaomu", "Resources/libmpv.dylib"):
            cpu = subprocess.check_output(["lipo", "-archs", app / "Contents" / binary],
                                          text=True, timeout=30).strip()
            require(cpu == ("arm64" if arch == "arm64" else "x86_64"), "Mach-O 架构错误")
        for args in (["codesign", "--verify", "--deep", "--strict", app],
                     ["hdiutil", "verify", packages[0]]):
            subprocess.run(args, check=True, stdout=sys.stderr, timeout=180)
    elif system == "windows":
        for name in ("Xiaomu.exe", "mpv-2.dll"):
            check_pe(folder / name, 0xaa64 if arch == "arm64" else 0x8664)
        check_pe(packages[0])  # NSIS bootstrap may itself be x86.
    else:
        with (folder / "xiaomu").open("rb") as f:
            elf = f.read(20)
        require(elf[:4] == b"\x7fELF" and int.from_bytes(elf[18:], "little")
                == (183 if arch == "arm64" else 62), "ELF 架构错误")
        for path, magic in zip(packages, (b"!<arch>\n", b"\xed\xab\xee\xdb", b"\x1f\x8b")):
            with path.open("rb") as f:
                require(f.read(len(magic)) == magic, "Linux 安装包格式错误")
    return artifacts


def build(stage, target, version, lock):
    env = os.environ.copy()
    for key in ("MYGO_UPDATER_PRIVATE_KEY", "XIAOMU_UPDATE_KEY_FILE"):
        env.pop(key, None)
    tool = subprocess.check_output(["go", "tool", "-n", "mygo"], text=True,
                                   timeout=600, env=env).strip()
    subprocess.run([tool, "build", "-platform", target.replace("-", "/"), "-o", stage,
                    "-skip-notarize", "-sign", "-"], check=True, env=env,
                   timeout=1800, stdout=sys.stderr, **lock)
    return verify(stage, target, version)


def inventory(fd, prefix=""):
    """Snapshot via directory descriptors. Never traverse a link or mount."""
    entries = {}
    device = os.fstat(fd).st_dev
    for name in sorted(os.listdir(fd)):
        path = prefix + name
        s = os.stat(name, dir_fd=fd, follow_symlinks=False)
        require(s.st_dev == device, "跨卷文件")
        if name == ".DS_Store":
            require(stat.S_ISREG(s.st_mode) and s.st_nlink == 1, "Finder 元数据类型异常")
        if stat.S_ISDIR(s.st_mode):
            child = os.open(name, DIR_FLAGS, dir_fd=fd)
            try:
                require(os.path.samestat(s, os.fstat(child)), "目录已替换")
                entries[path] = [s.st_ino]
                entries.update(inventory(child, path + "/"))
            finally:
                os.close(child)
        else:
            require(stat.S_ISREG(s.st_mode) and s.st_nlink == 1, f"拒绝链接或特殊文件 {path}")
            with os.fdopen(os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                                   dir_fd=fd), "rb") as f:
                require(os.path.samestat(s, os.fstat(f.fileno())), "文件已替换")
                entries[path] = [s.st_ino, s.st_size, s.st_mtime_ns, digest(f)]
    return entries


def payload(entries):
    # Finder files stay in the deletion inventory, after the same safety checks.
    return {path: entry for path, entry in entries.items() if Path(path).name != ".DS_Store"}


def check_layout(entries, target, version):
    # Never enroll arbitrary additions to a pending directory in future cleanup.
    allowed = set(installers(target, version))
    if target.startswith("darwin-"):
        allowed.add("install.sh")
        allowed.update("Xiaomu.app/Contents/" + name for name in (
            "Info.plist", "PkgInfo", "_CodeSignature/CodeResources", "MacOS/Xiaomu",
            "Resources/AppIcon.icns", "Resources/icon.png", "Resources/Credits.html",
            "Resources/THIRD_PARTY_NOTICES.txt", "Resources/libmpv.dylib"))
    else:
        allowed.update((".mygo-files", "icon.png", "THIRD_PARTY_NOTICES.txt"))
        if target.startswith("windows-"):
            allowed.update(("Xiaomu.exe", "mpv-2.dll", "install.ps1"))
        else:
            allowed.update(("xiaomu", "libmpv.so", "install.sh", "PKGBUILD", "xiaomu.xml",
                            "xiaomu.desktop", "xiaomu.png", "xiaomu-256x256.png", "xiaomu-512x512.png"))
    paths = {target + "/" + name for name in allowed}
    dirs = {str(p) for name in paths for p in Path(name).parents}
    for name, details in payload(entries).items():
        require(name in (dirs if len(details) == 1 else paths | {"build-info.json", "SHA256SUMS"}),
                f"发现未识别的构建文件，停止登记 {name}")


def snapshot(entries):
    require("build-info.json" in entries, "缺少构建记录")
    return hashlib.sha256(json.dumps(payload(entries), sort_keys=True).encode()).hexdigest()


def open_directory(path):
    """Reject links even in ancestors replaced while an agent waited for a lock."""
    fd = os.open("/", DIR_FLAGS)
    try:
        for part in path.relative_to("/").parts:
            require(part != "..", "非法目录")
            child = os.open(part, DIR_FLAGS, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def exists_at(parent, name):
    try:
        os.stat(name, dir_fd=parent, follow_symlinks=False)
        return True
    except FileNotFoundError:
        return False


@contextmanager
def directory_at(parent, name):
    fd = os.open(name, DIR_FLAGS, dir_fd=parent)
    try:
        require(os.fstat(fd).st_dev == os.fstat(parent).st_dev, "跨卷目录")
        yield fd
    finally:
        os.close(fd)


def attached(parent, name, fd):
    require(os.path.samestat(os.fstat(fd), os.stat(name, dir_fd=parent, follow_symlinks=False)),
            "目录或锁已移动")


@contextmanager
def locked_index(folder):
    # A directory fd alone stays usable after the whole target is moved.
    # Keep every link from / to the locked file and recheck before mutations.
    with ExitStack() as stack:
        parent = os.open("/", DIR_FLAGS)
        stack.callback(os.close, parent)
        chain = []
        for part in folder.relative_to("/").parts:
            require(part != "..", "非法目录")
            child = os.open(part, DIR_FLAGS, dir_fd=parent)
            stack.callback(os.close, child)
            chain.append((parent, part, child))
            parent = child
        lock = stack.enter_context(locked(".index.lock", dir_fd=parent))
        chain.append((parent, ".index.lock", lock))

        def check():
            for anchor, name, fd in chain:
                attached(anchor, name, fd)
            return parent

        check()
        yield check
        check()


def cleanup_tree(check, quarantine, box, root, entries):
    # Never unlink a name supplied by the build or a public path. Claim each
    # file inside the private directory, then validate the object actually moved.
    chain = [(check(), quarantine, box), (box, "tree", root)]

    def check_chain():
        check()
        for anchor, name, fd in chain:
            attached(anchor, name, fd)

    def remove(folder, prefix):
        for name in os.listdir(folder):
            path = prefix + name
            expected = entries.get(path)
            s = os.stat(name, dir_fd=folder, follow_symlinks=False)
            require(expected and expected[0] == s.st_ino and s.st_dev == os.fstat(root).st_dev,
                    "目录已变化")
            check_chain()
            if len(expected) == 1:
                with directory_at(folder, name) as child:
                    require(os.path.samestat(s, os.fstat(child)), "目录已替换")
                    chain.append((folder, name, child))
                    remove(child, path + "/")
                    check_chain()
                    chain.pop()
                    os.rmdir(name, dir_fd=folder)
            else:
                nonce = uuid.uuid4().hex
                require(not exists_at(box, nonce), "隔离路径冲突")
                os.rename(name, nonce, src_dir_fd=folder, dst_dir_fd=box)
                claimed = os.stat(nonce, dir_fd=box, follow_symlinks=False)
                require(os.path.samestat(s, claimed) and stat.S_ISREG(claimed.st_mode)
                        and claimed.st_nlink == 1 and [claimed.st_size, claimed.st_mtime_ns]
                        == expected[1:3], "文件已替换，保留隔离目录")
                check_chain()
                os.unlink(nonce, dir_fd=box)

    remove(root, "")
    check_chain()
    os.rmdir("tree", dir_fd=box)


def expire(check, record, target):
    parent = check()
    key = record["id"]
    require(ID.fullmatch(key) and not record["held"] and "inode" in record
            and record.get("cleanup") in ("queued", "blocked"), "拒绝清理")
    box_name = ".cleanup-" + record["quarantine"]
    original = exists_at(parent, key)
    if original:
        # Leave pre-existing changes at their original path for inspection.
        with directory_at(parent, key) as source:
            require(os.fstat(source).st_ino == record["inode"], "构建目录已替换")
            require(snapshot(inventory(source)) == record["snapshot"], "清单不一致，保留整个目录")
            attached(parent, key, source)
        os.mkdir(box_name, 0o700, dir_fd=check())
    with directory_at(parent, box_name) as box:
        mode = os.fstat(box)
        require(mode.st_uid == os.geteuid() and not mode.st_mode & 0o077, "隔离目录不私有")
        if original:
            require(not os.listdir(box), "隔离目录非空")
            attached(parent, box_name, box)
            os.rename(key, "tree", src_dir_fd=check(), dst_dir_fd=box)
        require(os.listdir(box) == ["tree"], "隔离目录有异常残留，请人工核查")
        with directory_at(box, "tree") as root:
            require(os.fstat(root).st_ino == record["inode"], "隔离后构建目录身份不符")
            entries = inventory(root)
            require(snapshot(entries) == record["snapshot"], "隔离后清单不一致")
            with os.fdopen(os.open("build-info.json", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                                   dir_fd=root), "rb") as f:
                info = json.load(f)
            require(info.get("type") == "test" and info.get("project") == PROJECT
                    and info.get("target") == target and info.get("id") == key, "构建归属异常")
            cleanup_tree(check, box_name, box, root, entries)
        attached(parent, box_name, box)
        os.rmdir(box_name, dir_fd=check())


def read_index(folder, check):
    parent = check()
    try:
        entry = os.stat("index.json", dir_fd=parent, follow_symlinks=False)
    except FileNotFoundError:
        return []
    require(stat.S_ISREG(entry.st_mode) and entry.st_nlink == 1, "索引路径异常")
    fd = os.open("index.json", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    with os.fdopen(fd, "rb") as f:
        require(os.path.samestat(entry, os.fstat(fd)), "索引已替换")
        data = json.load(f)
    owner = f"{PROJECT}/{folder.name}"
    legacy = data["owner"] == owner + "/v1"
    require(legacy or data["owner"] in (owner + "/v2", owner + "/v3"), "索引归属异常")
    rows = data["builds"]
    seen = set()
    for row in rows:
        key = row["id"]
        require(ID.fullmatch(key) and key not in seen and type(row["held"]) is bool
                and HASH.fullmatch(row["snapshot"]), "构建索引损坏")
        if legacy:
            require(set(row) == {"id", "held", "snapshot"}, "旧版索引字段异常")
            row.update(holds=[], legacy=row["held"])
        require("inode" not in row or (type(row["inode"]) is int and row["inode"] > 0),
                "构建目录身份异常")
        require("quarantine" not in row or ("cleanup" in row and ID.fullmatch(row["quarantine"])),
                "隔离记录异常")
        holds = row["holds"]
        require(isinstance(holds, list) and all(HASH.fullmatch(h) for h in holds)
                and len(set(holds)) == len(holds) and type(row["legacy"]) is bool
                and row["held"] == bool(holds or row["legacy"])
                and ("installing" not in row or row["installing"] in holds)
                and ("session" not in row or ("installing" in row and ID.fullmatch(row["session"])))
                and ("cleanup" not in row or (row["cleanup"] in ("queued", "blocked")
                                              and not row["held"])), "保留或清理状态异常")
        seen.add(key)
    return rows


def save(folder, rows, check):
    ids = [row["id"] for row in rows if not row.get("cleanup")] + [None, None]
    data = dict(owner=f"{PROJECT}/{folder.name}/v3", latest=ids[0], previous=ids[1], builds=rows)
    atomic_json(Path("index.json"), data, check)


def atomic_json(path, data, check=None):
    tmp = path.with_name("." + path.name + "-" + uuid.uuid4().hex)
    parent = check() if check else None
    with os.fdopen(os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600, dir_fd=parent), "w") as f:
        json.dump(data, f)
        f.flush()
        os.fsync(f)
    if check:
        check()
    os.replace(tmp, path, src_dir_fd=parent, dst_dir_fd=parent)


def clean_records(folder, check, rows, candidates):
    for row in candidates:
        try:
            expire(check, row, folder.name)
        except (ValueError, OSError) as exc:
            check()  # Never treat a detached target as an ordinary blocked row.
            row["cleanup"] = "blocked"
            print("需人工核查", folder / row["id"], exc, file=sys.stderr)
        else:
            rows.remove(row)
    if candidates:
        save(folder, rows, check)


def rotate(folder, rows, keep, check):
    # Commit cleanup intent before touching any files. Never automatically
    # retry an interrupted or blocked deletion, even if the path reappears.
    builds = [r for r in rows if not r.get("cleanup")]
    candidates = [r for r in builds[keep:] if not r["held"] and "inode" in r]
    for row in candidates:
        row.update(cleanup="queued", quarantine=uuid.uuid4().hex)
    save(folder, rows, check)  # Commit point for the new build and its holds.
    try:
        clean_records(folder, check, rows, candidates)
    except (OSError, ValueError) as exc:
        check()
        print("构建已提交，清理结果未写回，请用 --status 核查", exc, file=sys.stderr)
        return [r["id"] for r in candidates]
    return [r["id"] for r in candidates if r["cleanup"] == "blocked"]


def retry_cleanup(folder, key):
    require(ID.fullmatch(key), "非法 Build ID")
    with locked_index(folder) as check:
        rows = read_index(folder, check)
        row = next((r for r in rows if r["id"] == key and r.get("cleanup")), None)
        require(row and not row["held"] and "inode" in row, "只可重试身份已登记的清理任务")
        if "quarantine" not in row:  # v2 cleanup intent
            row["quarantine"] = uuid.uuid4().hex
            save(folder, rows, check)
        parent = check()
        if not exists_at(parent, key) and not exists_at(parent, ".cleanup-" + row["quarantine"]):
            # The process may have stopped between rmdir and saving the index.
            rows.remove(row)
            save(folder, rows, check)
            return dict(id=key, cleanup="already-absent")
        clean_records(folder, check, rows, [row])
        require(row not in rows, "清理仍受阻，已保留记录")
        return dict(id=key, cleanup="removed")


@contextmanager
def install_state(folder):
    # Both files are updated under these locks, always host before target.
    common = Path(git("rev-parse", "--git-common-dir"))
    path = common / "xiaomu-install.json"
    with locked(common / "xiaomu-install.lock"), locked_index(folder) as check:
        try:
            mode = path.lstat().st_mode
        except FileNotFoundError:
            active = None
        else:
            require(stat.S_ISREG(mode), "安装占用记录异常")
            active = json.loads(path.read_bytes())
            require(isinstance(active, dict) and active["target"] in TARGETS
                    and ID.fullmatch(active["id"])
                    and ("hold" not in active or HASH.fullmatch(active["hold"]))
                    and ("session" not in active or ("hold" in active and ID.fullmatch(active["session"]))),
                    "安装占用记录损坏")
        yield path, active, check


def host_reserves(active, target, key, ref=None):
    # A legacy reservation without a holder protects the entire build.
    return (active is not None and active["target"] == target and active["id"] == key
            and (ref is None or "hold" not in active or active["hold"] == ref))


def status(folder):
    with install_state(folder) as (_, active, check):
        rows = read_index(folder, check)
        host = None
        if active:
            host = dict(target=active["target"], id=active["id"], session=active.get("session"))
            if active["target"] == folder.name:
                host["matched"] = "session" in active and any(
                    r["id"] == active["id"] and r.get("installing") == active["hold"]
                    and r.get("session") == active["session"] for r in rows)
        known = {r["id"] for r in rows}
        names = sorted(os.listdir(check()))
        builds = []
        for row in rows:
            reserved = host_reserves(active, folder.name, row["id"])
            builds.append(dict(id=row["id"], state=row.get("cleanup", "success"),
                               identity_recorded="inode" in row,
                               quarantine=".cleanup-" + row["quarantine"] if "quarantine" in row else None,
                               present=row["id"] in names, held=row["held"],
                               legacy=row["legacy"], hold_count=len(row["holds"]),
                               installing="installing" in row or reserved,
                               session=row.get("session", active.get("session") if reserved else None)))
        # Names only. An unregistered directory may still be in active use.
        return dict(target=folder.name, directory=str(folder), host_install=host,
                    pending=[n for n in names if n.startswith(".pending-") and ID.fullmatch(n[9:])],
                    unindexed=[n for n in names if ID.fullmatch(n) and n not in known],
                    quarantines=[n for n in names if n.startswith(".cleanup-") and ID.fullmatch(n[9:])],
                    builds=builds)


def token_hash(token):
    require(isinstance(token, str) and HASH.fullmatch(token), "需要本次保留的 hold_token")
    return hashlib.sha256(token.encode()).hexdigest()


def result(folder, info, token):
    return dict(**info, held=bool(token), hold_token=token,
                installation="manual" if token else "hold-first",
                paths=[str(folder / info["id"] / a["path"]) for a in info["artifacts"]])


def publish(folder, version, keep, held):
    key = uuid.uuid4().hex
    stage = folder / (".pending-" + key)
    stage.mkdir(mode=0o700)
    try:
        with workspace_lock() as lock:
            info = dict(id=key, project=PROJECT, version=version, type="test",
                        branch=git("branch", "--show-current") or "DETACHED",
                        commit=git("rev-parse", "HEAD"), dirty=bool(git("status", "--porcelain")),
                        worktree=hashlib.sha256(os.fsencode(Path.cwd())).hexdigest()[:16],
                        target=folder.name, platform=folder.name.split("-")[0],
                        arch=folder.name.split("-")[1])
            info["artifacts"] = build(stage, folder.name, version, lock)
        info["time"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
        with (stage / "build-info.json").open("x") as f:
            json.dump(info, f, indent=2)
        fd = open_directory(stage)
        try:
            entries = inventory(fd)
            check_layout(entries, folder.name, version)
            for a in info["artifacts"]:
                require(entries[a["path"]][3] == a["sha256"], "校验后安装包发生变化")
            token = secrets.token_hex(32) if held else None
            row = dict(id=key, held=held, holds=[token_hash(token)] if held else [],
                       legacy=False, inode=os.fstat(fd).st_ino, snapshot=snapshot(entries))
            with locked_index(folder) as check:
                rows = read_index(folder, check)
                parent = check()
                attached(parent, stage.name, fd)
                require(os.fstat(fd).st_dev == os.fstat(parent).st_dev, "跨卷构建目录")
                require(not exists_at(parent, key), "Build ID 冲突")
                os.rename(stage.name, key, src_dir_fd=parent, dst_dir_fd=parent)
                # The lock wait and rename may have invalidated the first snapshot.
                # Rehash the exact directory being registered before rotating anything.
                attached(check(), key, fd)
                require(snapshot(inventory(fd)) == row["snapshot"], "等待登记期间构建内容已变化")
                attached(check(), key, fd)
                pending = rotate(folder, [row, *rows], keep, check)
                attached(check(), key, fd)
        finally:
            os.close(fd)
        return dict(result(folder, info, token), cleanup_pending=pending)
    except BaseException:
        print("构建未正常完成，核查", stage if stage.exists() else folder / key, file=sys.stderr)
        raise


def find_build(rows, key):
    row = next((r for r in rows if r["id"] == key and not r.get("cleanup")), None)
    require(row, "该构建不在成功记录中")
    return row


def verified_info(folder, row):
    key = row["id"]
    fd = open_directory(folder / key)
    try:
        root = os.fstat(fd)
        require(root.st_dev == folder.stat().st_dev
                and ("inode" not in row or row["inode"] == root.st_ino),
                "构建目录已替换或跨卷")
        entries = inventory(fd)
        require(snapshot(entries) == row["snapshot"], "构建内容已变化")
        with os.fdopen(os.open("build-info.json", os.O_RDONLY | os.O_NOFOLLOW,
                               dir_fd=fd), "rb") as f:
            info = json.load(f)
        require(info["id"] == key and info["target"] == folder.name and info["type"] == "test"
                and info["project"] == PROJECT, "构建目标不符")
        for a in info["artifacts"]:
            require(a["name"] in installers(folder.name, info["version"])
                    and a["path"] == folder.name + "/" + a["name"]
                    and entries[a["path"]][3] == a["sha256"], "安装包校验失败")
        return info
    finally:
        os.close(fd)


def change_hold(folder, key, held, token=None):
    require(ID.fullmatch(key), "非法 Build ID")
    with install_state(folder) as (_, active, check):
        rows = read_index(folder, check)
        row = find_build(rows, key)
        if held:
            token = secrets.token_hex(32)
            info = verified_info(folder, row)
            row["holds"].append(token_hash(token))
            row["held"] = True
            save(folder, rows, check)
            return result(folder, info, token)
        ref = token_hash(token)
        require(ref != row.get("installing") and not host_reserves(active, folder.name, key, ref),
                "安装未结束，不可解除该保留")
        if ref not in row["holds"]:
            return dict(id=key, released=False, held=row["held"])
        verified_info(folder, row)
        row["holds"].remove(ref)
        row["held"] = bool(row["holds"] or row["legacy"])
        save(folder, rows, check)
        return dict(id=key, released=True, held=row["held"])


def remove_reservation(path):
    try:
        path.unlink()
    except OSError as exc:
        raise OSError(f"主机安装占用清除失败，请保留凭据并用 --status 核对本轮会话：{exc}") from exc


def installation(folder, key, action, token, session=None):
    require(ID.fullmatch(key) and action in ("begin", "end"), "非法安装操作")
    ref = token_hash(token)
    with install_state(folder) as (reservation, active, check):
        rows = read_index(folder, check)
        row = find_build(rows, key)
        require(ref in row["holds"], "请使用自己的有效保留")
        if action == "end":
            require(session and ID.fullmatch(session) and active == dict(
                target=folder.name, id=key, hold=ref, session=session), "安装会话不匹配")
            if "installing" in row:
                require(row["installing"] == ref and row.get("session") == session, "索引会话不匹配")
                del row["installing"], row["session"]
                save(folder, rows, check)
            # A host-only entry can remain after interrupted begin or end.
            # Only the matching session and hold may complete its recovery.
            remove_reservation(reservation)
            return dict(target=folder.name, id=key, installation="ended", held=True)
        require(active is None and "installing" not in row, "已有安装占用，请先确认其已结束")
        require("inode" in row, "旧构建缺少根目录身份，请重新构建")
        cpu = {"aarch64": "arm64", "x86_64": "amd64"}.get(platform.machine(), platform.machine())
        require(folder.name == f"{sys.platform}-{cpu}", "目标与本机系统或架构不匹配")
        info = verified_info(folder, row)
        session = uuid.uuid4().hex
        owner = dict(target=folder.name, id=key, hold=ref, session=session)
        atomic_json(reservation, owner)
        row.update(installing=ref, session=session)
        try:
            save(folder, rows, check)
        except (OSError, ValueError):
            # Fail closed on ambiguity. A host-only reservation is visible via
            # --status and remains protected if the rollback itself fails.
            persisted = find_build(read_index(folder, check), key)
            if "installing" not in persisted and json.loads(reservation.read_bytes()) == owner:
                remove_reservation(reservation)
            raise
        response = result(folder, info, token)
        response.pop("hold_token")
        response.update(installation="reserved-manual", session=session)
        return response


def release_files(version):
    for target in TARGETS:
        names = installers(target, version)
        if target.startswith("darwin-"):
            names.append(f"xiaomu-{version}-macos-{target.split('-')[1]}.zip")
        if target.startswith("linux-"):
            names.append("install.sh")
        else:
            names.append(f"xiaomu-{version}-{target}.tar.gz")
        for name in [*names, f"update-{target}.json"]:
            yield target, name
    yield "darwin-universal", "update-darwin-universal.json"


def archive(base, source, version, *, legacy=False):
    if legacy:
        require(re.fullmatch(r"(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)", version)
                and tuple(map(int, version.split("."))) <= (0, 11, 9)
                and not os.path.lexists(source / REPORT), "仅支持无来源记录的历史版本（截至 0.11.9）")
        return copy_archive(base, source, version, None)

    from release import environment, verified_output

    environment()
    os.environ.pop("MYGO_UPDATER_PRIVATE_KEY", None)
    os.environ.pop("XIAOMU_UPDATE_KEY_FILE", None)
    with verified_output(source, require_tag=False) as (info, _):
        require(info["version"] == version, "归档版本不符")
        return copy_archive(base, source, version, info)


def copy_archive(base, source, version, verified):
    import shutil

    source = source.resolve(strict=True)
    sums = source / "SHA256SUMS"
    checksum = file_hash(sums)
    expected = {}
    for line in sums.read_text().splitlines():
        value, sep, name = line.partition("  ")
        require(sep and name not in expected and re.fullmatch("[a-f0-9]{64}", value),
                "SHA256SUMS 无效")
        expected[name] = value
    require(set(expected) == {name for _, name in release_files(version)}, "正式附件清单不完整")
    bridge = "update-darwin-universal.json"
    require(expected[bridge] == file_hash(Path("scripts/update-darwin-universal-bridge.json")), "桥接清单不符")
    dest = base / version
    with locked(base / ".archive.lock"):
        require(not os.path.lexists(dest), "版本归档已存在，禁止覆盖")
        stage = base / (".pending-" + uuid.uuid4().hex)
        stage.mkdir(mode=0o700)
        try:
            copied = []
            for target, name in release_files(version):
                src = source / target / name
                require(stat.S_ISDIR(src.parent.lstat().st_mode)
                        and stat.S_ISREG(src.lstat().st_mode), "正式附件路径异常")
                copy = mkdirs(stage, target) / name
                shutil.copy2(src, copy)
                require(file_hash(copy) == expected[name], f"附件校验不符 {name}")
                copied.append(dict(path=f"{target}/{name}", size=copy.stat().st_size, sha256=expected[name]))
            shutil.copy2(sums, stage / sums.name)
            require(file_hash(stage / sums.name) == checksum, "校验文件已变化")
            copied.append(dict(path=sums.name, size=sums.stat().st_size, sha256=checksum))
            if verified is not None:
                sha = file_hash(source / REPORT)
                shutil.copy2(source / REPORT, stage / REPORT)
                require(file_hash(stage / REPORT) == sha, "来源记录已变化")
                info = json.loads((stage / REPORT).read_bytes())
                require(info == verified and copied == verified["artifacts"], "来源记录与归档附件不符")
            require(not os.path.lexists(dest), "版本归档已存在")
            stage.rename(dest)
        except BaseException:
            print("归档未完成，核查", stage, file=sys.stderr)
            raise
    return dict(type="archive", version=version, path=str(dest), sha256=checksum)


def main():
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("target", choices=TARGETS, nargs="?")
    opts = parser.add_mutually_exclusive_group()
    opts.add_argument("--hold", action="store_true")
    opts.add_argument("--status", action="store_true")
    opts.add_argument("--retry-cleanup", metavar="ID")
    opts.add_argument("--pin", metavar="ID")
    opts.add_argument("--unpin", metavar="ID")
    opts.add_argument("--begin-install", metavar="ID")
    opts.add_argument("--end-install", metavar="ID")
    opts.add_argument("--archive", type=Path, metavar="VERIFIED_RELEASE_DIR")
    opts.add_argument("--archive-legacy", nargs=2, metavar=("VERSION", "DIR"))
    parser.add_argument("--session", metavar="SESSION_ID", help="结束安装时传入本轮会话 ID")
    args = parser.parse_args()
    require((args.session is not None) == (args.end_install is not None),
            "--end-install 必须同时指定 --session")
    if args.archive_legacy:
        args.archive = Path(args.archive_legacy[1])
    require(bool(args.target) != bool(args.archive), "指定单个测试目标或 --archive 目录")
    manifest = json.loads(Path("mygo.json").read_bytes())
    version = manifest["version"]
    require(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version), "非预期版本号")
    root, keep = config(Path.home() / ".config/xiaomu/build.env")
    base = storage(root, manifest.get("out") or "dist", bool(args.archive))
    if args.archive:
        if args.archive_legacy:
            return archive(base, args.archive, args.archive_legacy[0], legacy=True)
        return archive(base, args.archive, version)
    folder = mkdirs(base, args.target)
    if args.status:
        return status(folder)
    if args.retry_cleanup is not None:
        return retry_cleanup(folder, args.retry_cleanup)
    if args.pin is not None:
        return change_hold(folder, args.pin, True)
    for action, key in (("begin", args.begin_install), ("end", args.end_install),
                        ("unpin", args.unpin)):
        if key is not None:
            require(not sys.stdin.isatty(), "请通过标准输入传入自己的 hold_token")
            token = sys.stdin.readline(66).strip()
            if action == "unpin":
                return change_hold(folder, key, False, token)
            return installation(folder, key, action, token, args.session)
    require(not manifest.get("updates", {}).get("privateKey"), "拒绝使用带更新私钥配置的测试项目")
    return publish(folder, version, keep, args.hold)


if __name__ == "__main__":
    try:
        print(json.dumps(main()))
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        sys.exit(f"本地构建停止：{error}")
