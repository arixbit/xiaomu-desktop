"""Desktop release provenance. Never tag, upload or publish from this module."""
import argparse
from contextlib import contextmanager
import datetime
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
from build_lock import locked
from local_build import REPORT, TARGETS, atomic_json, file_hash, release_files, require
from release_platform import PLATFORMS, build_platform

REPOSITORY = "arixbit/xiaomu-desktop"
DRIVERS = ("scripts/release.py", "scripts/release_platform.py", "scripts/local_build.py",
           "scripts/build_lock.py")


def git(*args, cwd=None):
    return subprocess.check_output(["git", *args], cwd=cwd, text=True, timeout=120).strip()


def environment():
    # Do not let a parent workspace, Git hook or local Go overlay select other sources.
    for key in ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY"):
        require(not os.environ.get(key), f"请先移除进程环境中的 {key}")
    os.environ.update(GOWORK="off", GOFLAGS="-mod=readonly", GIT_NO_REPLACE_OBJECTS="1",
                      GIT_TERMINAL_PROMPT="0")
    for key in ("MYGO_LDFLAGS", "MYGO_INSPECTOR"):
        os.environ.pop(key, None)


def authority():
    # Git expands url.*.insteadOf in get-url. Check the effective destination,
    # and pass that URL explicitly so a concurrent origin change cannot redirect Git.
    urls = git("remote", "get-url", "--all", "origin").splitlines()
    require(len(urls) == 1, "origin 必须只有一个权威地址")
    url = urls[0]
    repo = re.escape(REPOSITORY) + r"(?:\.git)?"
    if not re.fullmatch(r"https://github\.com/" + repo, url):
        match = (re.fullmatch(r"git@([\w.-]+):" + repo, url) or
                 re.fullmatch(r"ssh://git@([\w.-]+)/" + repo, url))
        require(match, "origin 必须指向 GitHub 的 " + REPOSITORY)
        settings = subprocess.check_output(["ssh", "-G", "git@" + match[1]],
                                           text=True, timeout=15, stderr=subprocess.DEVNULL)
        host = dict(line.split(" ", 1) for line in settings.splitlines() if " " in line)
        require((host.get("hostname"), host.get("port")) in
                {("github.com", "22"), ("ssh.github.com", "443")}, "SSH 别名未指向 GitHub")
    require(git("ls-remote", "--get-url", url) == url, "权威地址被二次改写")
    return url


def remote(url, version=None):
    require(authority() == url, "origin 在发布期间已变化")
    refs = ["refs/heads/main"]
    if version:
        refs.extend([f"refs/tags/v{version}", f"refs/tags/v{version}^{{}}"])
    lines = git("ls-remote", url, *refs).splitlines()
    found = {name: sha for sha, name in (line.split() for line in lines)}
    main = found.get(refs[0])
    require(main, "无法读取 origin/main，禁止使用缓存分支")
    tag = found.get(refs[2], found.get(refs[1])) if version else None
    return main, tag


def fetch(url, commit):
    # Pin the advertised object even when another worktree updates origin/main.
    git("fetch", "--no-tags", "--no-write-fetch-head", url, commit)
    require(git("rev-parse", commit + "^{commit}") == commit, "远端提交不符")


def version_tuple(version):
    require(re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version), "版本号应为 X.Y.Z")
    return tuple(map(int, version.split(".")))


def check_mount(path):
    if path.parts[1:2] == ("Volumes",):
        require(len(path.parts) > 3 and os.path.ismount(Path(*path.parts[:3])),
                "目标卷未挂载，请先检查外置磁盘")


def prepare(path, version=None):
    require(not os.path.lexists(path), "worktree 路径已存在，请选择新目录")
    path = path.resolve()
    check_mount(path)
    if version is not None:
        version_tuple(version)
    url = authority()
    main, tag = remote(url, version)
    require(not tag, "远端已有同版本标签")
    fetch(url, main)
    entries = DRIVERS if version else ("scripts/build-test.sh",)
    require(set(git("ls-tree", "--name-only", main, "--", *entries).splitlines()) == set(entries),
            "远端 main 尚未包含所需构建入口，请先合入构建工具")
    if version:
        current = json.loads(git("show", main + ":mygo.json"))["version"]
        require(version_tuple(version) > version_tuple(current), "新版本必须高于远程 main")
        branch = ["-b", "release/v" + version]
    else:
        branch = ["--detach"]
    git("worktree", "add", *branch, str(path), main)
    require(git("rev-parse", "HEAD", cwd=path) == main and
            not git("status", "--porcelain", "--untracked-files=all", cwd=path),
            "新 worktree 源码异常")
    require(remote(url, version) == (main, None), "准备期间远端已变化，请检查新 worktree")
    if version:
        private = Path(git("rev-parse", "--absolute-git-dir", cwd=path))
        atomic_json(private / "xiaomu-release.json", dict(base=main, version=version, origin=url))
    return main


def clean(commit):
    require(git("rev-parse", "HEAD") == commit and
            not git("status", "--porcelain", "--untracked-files=all"),
            "发布提交已改变或工作区不干净，请停止构建")
    require(not any(line[0] != "H" for line in git("ls-files", "-v").splitlines()),
            "发布工作区不能隐藏已跟踪文件的修改")
    require(not git("ls-files", "--others", "--ignored", "--exclude-standard",
                    "--", "cmd", "internal", "resources", "scripts", "xiaomu-icon"),
            "源码或资源目录含被 Git 忽略的额外文件，请检查独立工作区")


def source(private):
    marker = private / "xiaomu-release.json"
    require(marker.is_file(), "请先用 scripts/release.py prepare 创建独立发布 worktree")
    meta = json.loads(marker.read_bytes())
    require("origin" in meta, "旧发布记录未绑定 origin，请重新 prepare")
    base, version, url = meta["base"], meta["version"], meta["origin"]
    require(url == authority(), "origin 与准备时不匹配")
    require(git("branch", "--show-current") == "release/v" + version,
            "发布分支、预约版本或 mygo.json 不匹配")
    commit = git("rev-parse", "HEAD")
    clean(commit)
    require(git("merge-base", base, commit) == base, "发布提交没有包含准备时的 main")
    # An ancestry check alone allows reverting a feature on the release branch.
    allowed = {"CHANGELOG.md", "README.md", "mygo.json", "docs/index.html", "docs/llms.txt",
               f"docs/releases/v{version}.md", "resources/THIRD_PARTY_NOTICES.txt"}
    changes = set(git("diff", "--no-renames", "--name-only", base, commit).splitlines())
    require("mygo.json" in changes and changes <= allowed,
            "发布分支只允许更新版本资料，功能改动请先合入 main")
    expected = json.loads(git("show", base + ":mygo.json"))
    require(version_tuple(version) > version_tuple(expected["version"]), "版本没有递增")
    expected["version"] = version
    require(json.loads(git("show", commit + ":mygo.json")) == expected, "mygo.json 仅允许修改版本")
    return url, dict(repository=REPOSITORY, base=base, commit=commit,
                     tree=git("rev-parse", commit + "^{tree}"), version=version)


def check_base(info, url):
    main, tag = remote(url, info["version"])
    require(main == info["base"] and not tag, "远程 main 已变化或版本已有标签，停止并重新核对")
    clean(info["commit"])


def raw_files(commit):
    # Never run checkout filters, export-subst or export-ignore on build inputs.
    listing = subprocess.check_output(["git", "ls-tree", "-rz", commit], timeout=60)
    entries = []
    for record in listing.rstrip(b"\0").split(b"\0"):
        meta, name = record.split(b"\t", 1)
        mode, kind, oid = meta.split()
        path = Path(os.fsdecode(name))
        require(mode in (b"100644", b"100755") and kind == b"blob" and not path.is_absolute()
                and ".." not in path.parts and ".git" not in path.parts, "发布树只允许普通文件")
        entries.append((path, mode, oid))
    data = io.BytesIO(subprocess.check_output(["git", "cat-file", "--batch"], timeout=90,
                                              input=b"".join(oid + b"\n" for _, _, oid in entries)))
    for path, mode, oid in entries:
        actual, kind, size = data.readline().split()
        require(actual == oid and kind == b"blob", "无法读取发布对象")
        content = data.read(int(size))
        require(data.read(1) == b"\n", "发布对象不完整")
        yield path, content, 0o555 if mode == b"100755" else 0o444


@contextmanager
def snapshot(commit):
    # Preserve Git metadata for Go VCS stamping and git ls-files in check-local.
    objects = git("rev-parse", "--path-format=absolute", "--git-path", "objects")
    with tempfile.TemporaryDirectory(prefix="xiaomu-release-") as tmp:
        root = Path(tmp).resolve()
        git("init", "-q", "--template=", cwd=root)
        (root / ".git/objects/info").mkdir(exist_ok=True)
        (root / ".git/objects/info/alternates").write_text(objects + "\n")
        git("read-tree", commit, cwd=root)
        git("update-ref", "--no-deref", "HEAD", commit, cwd=root)
        files = {}
        for path, content, mode in raw_files(commit):
            dest = root / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            with dest.open("xb") as f:
                f.write(content)
            dest.chmod(mode)
            files[dest] = content, dest.stat().st_ctime_ns

        def check():
            require(git("rev-parse", "HEAD", cwd=root) == commit and
                    not git("ls-files", "--others", cwd=root), "发布快照含额外文件或提交已变化")
            for dest, (content, changed) in files.items():
                require(not dest.is_symlink() and dest.is_file() and dest.stat().st_ctime_ns == changed
                        and dest.read_bytes() == content,
                        "发布快照内容已变化")

        # Never execute a converted or stale release driver from this worktree.
        for path in DRIVERS:
            require(Path(path).read_bytes() == files[root / path][0], "发布工具与 Git 提交不一致")
        check()
        yield root, check


def tools(root):
    return dict(go=subprocess.check_output(["go", "version"], cwd=root, text=True, timeout=30).strip(),
                mygo=subprocess.check_output(["go", "list", "-m", "-f", "{{.Version}}",
                                              "github.com/egoist/mygo"], cwd=root, text=True, timeout=60).strip())


def artifacts(out, version, platforms):
    files = []
    expected = {}
    for target, name in release_files(version):
        if target.split("-")[0] not in platforms:
            continue
        path = out / target / name
        require(not path.parent.is_symlink(), "附件目录不能是链接")
        digest = file_hash(path)
        require(expected.setdefault(name, digest) == digest, "同名附件内容不一致")
        files.append(dict(path=f"{target}/{name}", size=path.stat().st_size, sha256=digest))
    sums = out / "SHA256SUMS"
    digest = file_hash(sums)
    require(sorted(sums.read_text().splitlines()) == sorted(f"{v}  {k}" for k, v in expected.items()),
            "SHA256SUMS 与产物不一致")
    if "darwin" in platforms:
        require(expected["update-darwin-universal.json"] ==
                file_hash(Path("scripts/update-darwin-universal-bridge.json")), "固定桥接清单不一致")
    files.append(dict(path=sums.name, size=sums.stat().st_size, sha256=digest))
    return files


def state_file(private, out):
    return private / ("release-" + hashlib.sha256(os.fsencode(out)).hexdigest() + ".json")


def check_output(out, state):
    require(out.resolve() == out and out.is_dir() and
            [out.stat().st_dev, out.stat().st_ino] == state["directory"], "发布目录已替换")
    require(artifacts(out, state["info"]["version"], state["info"]["platforms"]) ==
            state["info"]["artifacts"], "已完成的平台附件发生变化")


def complete(private, out, state):
    info = state["info"]
    report = out / REPORT
    require(not state.get("building") and info["platforms"] == list(PLATFORMS)
            and info["verification"] == "passed" and out.resolve() == out
            and json.loads(state_file(private, out).read_bytes()) == state
            and not report.is_symlink() and report.is_file() and json.loads(report.read_bytes()) == info,
            "发布记录不完整或不匹配")
    # A large installer may change while later files are still being hashed.
    paths = [state_file(private, out), report, out / "SHA256SUMS"]
    paths.extend(out / target / name for target, name in release_files(info["version"]))

    def stamps():
        stats = (p.lstat() for p in paths)
        return [(s.st_dev, s.st_ino, s.st_size, s.st_ctime_ns, s.st_mtime_ns) for s in stats]

    before = stamps()
    check_output(out, state)
    require(stamps() == before, "核验期间附件或记录发生变化")
    return before


def output_ready(out, state):
    require(out.resolve() == out and [out.stat().st_dev, out.stat().st_ino] == state["directory"],
            "发布目录已替换")
    require(not os.path.lexists(out / REPORT), "来源记录已存在")
    for target in [*TARGETS, "darwin-universal"]:
        if target.split("-")[0] not in state["info"]["platforms"]:
            require(not os.path.lexists(out / target), "目标目录已存在，拒绝复用")


def build(out, platforms, sign, key, key_file):
    private = Path(git("rev-parse", "--absolute-git-dir"))
    out = out.absolute()
    require(out.resolve() == out, "发布目录不能经过链接或包含路径穿越")
    check_mount(out)
    state_path = state_file(private, out)
    with locked(private / "xiaomu-release.lock"):
        url, info = source(private)
        check_base(info, url)
        offset = PLATFORMS.index(platforms[0])
        if not offset:
            require(not os.path.lexists(out) and not state_path.exists(), "必须使用全新发布目录")
        else:
            require(state_path.is_file(), "请在同一 worktree 和输出目录中按顺序构建")
            state = json.loads(state_path.read_bytes())
            require(not state.get("building") and state["info"]["platforms"] == list(PLATFORMS[:offset])
                    and state["origin"] == url and all(state["info"][k] == v for k, v in info.items()),
                    "构建中断、顺序不符或源码与工具链变化，请使用全新目录")
            info = state["info"]
            check_output(out, state)

        with snapshot(info["commit"]) as (root, check):
            if not offset:
                info["tools"] = tools(root)
                subprocess.run(["sh", "scripts/check-local.sh"], cwd=root, check=True, timeout=3600)
                check()
                check_base(info, url)
                check_mount(out)
                out.mkdir(mode=0o700, parents=True)
                info.update(checks={"check-local.sh": "passed"}, platforms=[], artifacts=[])
                state = dict(info=info, origin=url, directory=[out.stat().st_dev, out.stat().st_ino])

            for platform in platforms:
                require(platform == PLATFORMS[len(info["platforms"])] and tools(root) == info["tools"],
                        "构建顺序或工具链发生变化")
                output_ready(out, state)
                check()
                state["building"] = platform
                atomic_json(state_path, state)
                build_platform(root, platform, out, sign, key, key_file)
                check()
                info["platforms"].append(platform)
                output_ready(out, state)
                files = artifacts(out, info["version"], info["platforms"])
                require(all(item in files for item in info["artifacts"] if item["path"] != "SHA256SUMS"),
                        "构建期间已完成的附件被修改")
                info["artifacts"] = files
                check_base(info, url)
                del state["building"]
                if platform == PLATFORMS[-1]:
                    info["time"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
                    info["verification"] = "passed"
                atomic_json(state_path, state)

        if platforms[-1] == PLATFORMS[-1]:
            check_output(out, state)
            atomic_json(out / REPORT, info)
            complete(private, out, state)
            return dict(report=str(out / REPORT), commit=info["commit"])
        return dict(platform=platforms[-1], commit=info["commit"])


@contextmanager
def verified_output(out, require_tag):
    private = Path(git("rev-parse", "--absolute-git-dir"))
    out = out.absolute()
    with locked(private / "xiaomu-release.lock"):
        state = json.loads(state_file(private, out).read_bytes())
        info = state["info"]
        url, expected = source(private)
        require(state["origin"] == url and all(info[k] == v for k, v in expected.items()),
                "来源记录与发布提交不匹配")
        before = complete(private, out, state)
        main, tag = remote(url, info["version"])
        fetch(url, main)
        require(main == info["commit"] or git("show", "-s", "--format=%P", main).split() ==
                [info["base"], info["commit"]], "远程 main 尚未合入本次发布，或已发生其他变化")
        require(git("rev-parse", main + "^{tree}") == info["tree"], "main 与构建源码树不同")
        require(tag == info["commit"] or (not tag and not require_tag), "远端版本标签缺失或未指向构建提交")
        require(remote(url, info["version"]) == (main, tag), "核验期间远端发生变化")
        clean(info["commit"])
        require(complete(private, out, state) == before, "远程核验期间附件或记录发生变化")
        # The two Linux install.sh copies have identical bytes. Upload each name once.
        attachments = {}
        for item in info["artifacts"]:
            path = out / item["path"]
            attachments.setdefault(path.name, dict(item, path=str(path)))
        yield info, dict(version=info["version"], commit=info["commit"], main=main, tag=tag,
                         verified=True, attachments=list(attachments.values()))


def verify(out, require_tag):
    with verified_output(out, require_tag) as (_, result):
        return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("prepare", "test-main"):
        p = commands.add_parser(name)
        if name == "prepare":
            p.add_argument("version")
        else:
            p.add_argument("target", choices=TARGETS)
            p.add_argument("--hold", action="store_true")
        p.add_argument("worktree", type=Path)
    for name in ("build", "build-platform", "verify"):
        p = commands.add_parser(name, allow_abbrev=False)
        p.add_argument("-o", "--o", required=True, type=Path)
        if name == "build-platform":
            p.add_argument("platform", choices=PLATFORMS)
        if name != "verify":
            p.add_argument("-sign", "--sign")
        if name == "verify":
            p.add_argument("--require-tag", action="store_true")
    args = parser.parse_args()
    os.chdir(Path(__file__).resolve().parent.parent)
    environment()
    key = os.environ.pop("MYGO_UPDATER_PRIVATE_KEY", "")
    key_file = os.environ.pop("XIAOMU_UPDATE_KEY_FILE", "") or (
        Path.home() / "Library/Application Support/Xiaomu/release-keys/mygo-update.key")
    if args.command == "prepare":
        base = prepare(args.worktree, args.version)
        print(json.dumps(dict(base=base, worktree=str(args.worktree.absolute()))))
    elif args.command == "test-main":
        prepare(args.worktree)
        command = ["sh", "scripts/build-test.sh", args.target]
        subprocess.run(command + (["--hold"] if args.hold else []), cwd=args.worktree, check=True)
    elif args.command in ("build", "build-platform"):
        platforms = PLATFORMS if args.command == "build" else (args.platform,)
        print(json.dumps(build(args.o, platforms, args.sign, key, key_file)))
    else:
        print(json.dumps(verify(args.o, args.require_tag)))


if __name__ == "__main__":
    try:
        main()
    except (KeyError, TypeError, OSError, ValueError, subprocess.SubprocessError) as exc:
        sys.exit(f"发布检查停止：{exc}")
