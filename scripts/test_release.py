"""Real local Git histories, disposable worktrees and simulated build tools."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

# Only redirect the already validated GitHub transport. All Git operations run
# against real disposable repositories with network protocols disabled.
ORIGIN = "https://github.com/arixbit/xiaomu-desktop.git"
TEST_GIT = r"""#!/bin/sh
if [ "$1" = ls-remote ] && [ "$2" = "$FIXTURE_URL" ]; then
    shift 2
    exec "$REAL_GIT" ls-remote "$HOME/remote" "$@"
fi
if [ "$1" = fetch ] && [ "$4" = "$FIXTURE_URL" ]; then
    if [ -n "$DURING_FETCH" ]; then printf changed > "$DURING_FETCH"; fi
    exec "$REAL_GIT" fetch --no-tags --no-write-fetch-head "$HOME/remote" "$5"
fi
exec "$REAL_GIT" "$@"
"""


FAKE_GO = r'''#!/usr/bin/env python3
import hashlib, os, sys
from pathlib import Path

a = sys.argv[1:]
assert os.getenv("GOWORK") == "off"
assert os.getenv("GOFLAGS") == "-mod=readonly"
assert not os.getenv("MYGO_LDFLAGS")
assert not os.getenv("XIAOMU_UPDATE_KEY_FILE")
assert ("MYGO_UPDATER_PRIVATE_KEY" in os.environ) == (a[0] == "tool")
if a == ["version"]:
    print("go version go1.27.4 darwin/arm64")
elif a[0] == "list":
    print("v0.11.1")
elif a[0] == "run":
    assert a[1] == "./scripts/finalize-updates"
    entries = {}
    for path in map(Path, a[5:]):
        digest = hashlib.sha256(path.read_bytes()).hexdigest()
        assert entries.setdefault(path.name, digest) == digest
    Path(a[2], "SHA256SUMS").write_text("".join(f"{v}  {k}\n" for k,v in entries.items()))
elif a[0] == "tool":
    assert a[:4] == ["tool","mygo","build","-platform"]
    if os.getenv("FAIL_BUILD"):
        sys.exit(17)
    output = Path(a[a.index("-o")+1])
    source = Path("feature.go")
    assert not source.stat().st_mode & 0o222
    if os.getenv("RESTORE_SOURCE"):
        data = source.read_bytes()
        source.chmod(0o644)
        source.write_text("old")
        source.write_bytes(data)
        source.chmod(0o444)
    if os.getenv("EDIT_WORKTREE"):
        path = Path(os.environ["EDIT_WORKTREE"])
        data = path.read_bytes()
        path.write_text("old")
    with (Path.home()/"inputs").open("a") as log:
        print(Path.cwd(), source.read_text(), file=log)
    if os.getenv("EDIT_WORKTREE"):
        path.write_bytes(data)
    for platform in a[4].split(","):
        system, arch = platform.split("/")
        target = platform.replace("/", "-")
        folder = output/target
        folder.mkdir()
        names = [f"update-{target}.json", f"xiaomu-1.0.1-{target}.tar.gz"]
        if system == "darwin":
            (folder/"Xiaomu.app").mkdir()
            names.append(f"xiaomu-1.0.1-{arch}.dmg")
        elif system == "windows":
            names.append(f"xiaomu-setup-1.0.1-{arch}.exe")
        else:
            (folder/"xiaomu").write_bytes(b"\x7fELF"+bytes(14)+(b">\0" if arch=="amd64" else b"\xb7\0"))
            cpu = "x86_64" if arch == "amd64" else "aarch64"
            names.extend([f"xiaomu_1.0.1_{arch}.deb", f"xiaomu-1.0.1-1.{cpu}.rpm","install.sh"])
        for name in names:
            (folder/name).write_text(name)
    if os.getenv("EDIT_SOURCE"):
        Path("feature.go").chmod(0o644)
        Path("feature.go").write_text("changed")
    if os.getenv("MOVE_REMOTE"):
        import subprocess
        subprocess.run(["git", "-C", os.environ["MOVE_REMOTE"], "commit", "--allow-empty", "-qm", "later"],
                       check=True)
else:
    raise AssertionError(a)
'''


class Release(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.remote = self.root / "remote"
        self.repo = self.root / "developer"
        self.work = self.root / "release"
        self.out = self.work / "build/release"
        self.env = dict(HOME=str(self.root), PATH=str(self.root) + ":" + os.environ["PATH"],
                        GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                        GIT_AUTHOR_NAME="fixture", GIT_AUTHOR_EMAIL="test@example.com",
                        GIT_COMMITTER_NAME="fixture", GIT_COMMITTER_EMAIL="test@example.com",
                        MYGO_UPDATER_PRIVATE_KEY="fixture", MYGO_LDFLAGS="ignore",
                        XIAOMU_UPDATE_KEY_FILE="unused", GIT_ALLOW_PROTOCOL="file",
                        REAL_GIT=shutil.which("git"), FIXTURE_URL=ORIGIN, TMPDIR=str(self.root))
        scripts = self.remote / "scripts"
        scripts.mkdir(parents=True)
        for name in ("release.py", "release_platform.py", "local_build.py", "build_lock.py", "build-release-common.sh",
                     "build-release.sh", "build-release-windows.sh", "build-release-linux.sh",
                     "update-darwin-universal-bridge.json"):
            shutil.copyfile(Path("scripts") / name, scripts / name)
        (scripts / "check-local.sh").write_text(
            'test -z "$MYGO_UPDATER_PRIVATE_KEY" && test -z "$FAIL_CHECK" && pwd > "$HOME/checked-dir" && echo passed >> "$HOME/checks"\n')
        (scripts / "build-test.sh").write_text('git rev-parse HEAD\nprintf "%s\\n" "$@"\n')
        (self.remote / ".gitignore").write_text("/build/\n")
        self.manifest = {"name": "Xiaomu", "out": "build", "version": "1.0.0", "updates": {"publicKey": "fixture"}}
        (self.remote / "mygo.json").write_text(json.dumps(self.manifest))
        self.git(self.remote, "init", "-q", "-b", "main")
        self.commit(self.remote)
        self.git(self.root, "clone", "-q", str(self.remote), str(self.repo))
        # The developer's main and origin/main are both stale, with unrelated edits.
        (self.remote / "feature.go").write_text("new")
        self.base = self.commit(self.remote)
        (self.repo / "README.md").write_text("local only")
        self.git(self.repo, "remote", "set-url", "origin", ORIGIN)
        for tool, data in (("git", TEST_GIT), ("go", FAKE_GO), ("ditto", '#!/bin/sh\necho zip > "$6"\n')):
            path = self.root / tool
            path.write_text(data)
            path.chmod(0o700)

    def git(self, cwd, *args):
        return subprocess.check_output(["git", *args], cwd=cwd, env=self.env, timeout=15, text=True).strip()

    def commit(self, cwd):
        self.git(cwd, "add", "-A")
        self.git(cwd, "commit", "-qm", "fixture")
        return self.git(cwd, "rev-parse", "HEAD")

    def run_cmd(self, cwd, *args, error=None):
        if args[0] == sys.executable:
            cmd = list(args)
        elif args[0].endswith(".sh"):
            cmd = ["sh", *args]
        else:
            cmd = [sys.executable, "-B", "scripts/release.py", *args]
        run = subprocess.run(cmd, cwd=cwd, env=self.env, capture_output=True, text=True, timeout=30)
        if error is None:
            self.assertEqual(run.returncode, 0, run.stderr)
        else:
            self.assertNotEqual(run.returncode, 0)
            self.assertIn(error, run.stderr)
        return run.stdout

    def prepare(self):
        self.run_cmd(self.repo, "prepare", "1.0.1", str(self.work))
        self.assertEqual(self.git(self.work, "rev-parse", "HEAD"), self.base)
        self.assertEqual((self.work / "feature.go").read_text(), "new")
        self.assertEqual((self.repo / "README.md").read_text(), "local only")
        self.manifest["version"] = "1.0.1"
        (self.work / "mygo.json").write_text(json.dumps(self.manifest))
        return self.commit(self.work)

    def build(self, script="build", error=None):
        return self.run_cmd(self.work, script, "-o", str(self.out), error=error)

    def archive(self, error=None):
        return self.run_cmd(self.work, sys.executable, "-B", "scripts/local_build.py",
                            "--archive", self.out, error=error)

    def integrate(self, sha):
        self.git(self.remote, "fetch", "-q", str(self.repo), sha)
        tree = self.git(self.work, "rev-parse", "HEAD^{tree}")
        merge = self.git(self.remote, "commit-tree", tree, "-p", self.base, "-p", sha, "-m", "fixture PR")
        self.git(self.remote, "update-ref", "refs/heads/main", merge)
        return merge

    def test_provenance_merge_and_archive(self):
        sha = self.prepare()
        self.build()
        report = self.out / "release-info.json"
        data = json.loads(report.read_bytes())
        self.assertEqual((data["base"], data["commit"]), (self.base, sha))
        self.assertEqual(data["tree"], self.git(self.work, "rev-parse", "HEAD^{tree}"))
        self.assertEqual(data["platforms"], ["darwin", "windows", "linux"])
        self.assertEqual((self.root / "checks").read_text(), "passed\n")
        self.assertNotIn(str(self.root), report.read_text())
        self.assertNotIn("fixture", report.read_text())
        self.assertNotIn(report.name, (self.out / "SHA256SUMS").read_text())
        self.assertEqual(len(data["artifacts"]), 26)  # install.sh appears twice.
        for item in data["artifacts"]:
            payload = (self.out / item["path"]).read_bytes()
            self.assertEqual((item["size"], item["sha256"]), (len(payload), hashlib.sha256(payload).hexdigest()))
        self.build("verify", error="尚未合入")
        merge = self.integrate(sha)
        verified = json.loads(self.build("verify"))
        self.assertEqual(verified["main"], merge)
        uploads = verified["attachments"]
        self.assertEqual(len(uploads), 25)
        self.assertEqual(len({Path(item["path"]).name for item in uploads}), 25)
        for item in uploads:
            path = Path(item["path"])
            self.assertTrue(path.is_absolute())
            self.assertIn(dict(item, path=str(path.relative_to(self.out))), data["artifacts"])
        self.run_cmd(self.work, "verify", "-o", self.out, "--require-tag", error="标签")
        self.git(self.remote, "tag", "-a", "v1.0.1", "-m", "fixture", sha)
        self.run_cmd(self.work, "verify", "-o", self.out, "--require-tag")
        self.archive()
        dest = self.work / "build/archives/1.0.1"
        self.assertEqual(report.read_bytes(), (dest / report.name).read_bytes())
        self.git(self.remote, "tag", "-f", "v1.0.1", self.base)
        self.build("verify", error="标签")
        later = self.git(self.remote, "commit-tree", data["tree"], "-p", merge, "-m", "later")
        self.git(self.remote, "update-ref", "refs/heads/main", later)
        self.build("verify", error="变化")

    def test_main_test_and_offline_failure(self):
        output = self.run_cmd(self.repo, "test-main", "darwin-arm64", self.work, "--hold")
        self.assertEqual(output.splitlines(), [self.base, "darwin-arm64", "--hold"])
        self.assertFalse(self.git(self.work, "branch", "--show-current"))
        self.run_cmd(self.repo, "prepare", "1.0.1", self.work, error="已存在")
        self.run_cmd(self.repo, "prepare", "1.0.0", self.root / "old", error="高于")
        self.remote.rename(self.root / "unavailable")
        self.run_cmd(self.repo, "prepare", "1.0.1", self.root / "other", error="停止")
        self.assertFalse((self.root / "other").exists())

    def test_dirty_or_reverted_release_rejected(self):
        self.run_cmd(self.repo, "scripts/build-release.sh", "-o", "build/out", error="prepare")
        self.prepare()
        path = self.work / "feature.go"
        path.write_text("reverted")
        self.build("scripts/build-release.sh", error="不干净")
        self.git(self.work, "add", "feature.go")
        self.build(error="不干净")
        self.commit(self.work)
        self.build(error="版本资料")
        self.assertFalse(self.out.exists())

    def test_checks_and_existing_output(self):
        self.prepare()
        self.env["FAIL_CHECK"] = "yes"
        self.build(error="check-local")
        self.assertFalse(self.out.exists())
        self.out.mkdir(parents=True)
        sentinel = self.out / "manual"
        sentinel.write_text("keep")
        self.build(error="全新")
        self.assertEqual(sentinel.read_text(), "keep")

    def test_out_of_order_and_mixed_commits(self):
        self.prepare()
        self.build("scripts/build-release-linux.sh", error="按顺序")
        self.build("scripts/build-release.sh")
        (self.work / "CHANGELOG.md").write_text("change")
        self.commit(self.work)
        self.build("scripts/build-release-windows.sh", error="源码")
        self.assertFalse((self.out / "windows-amd64").exists())

    def test_moved_remote_and_modified_artifact(self):
        self.prepare()
        self.build("scripts/build-release.sh")
        (self.out / "darwin-arm64/xiaomu-1.0.1-arm64.dmg").write_text("modified")
        self.build("scripts/build-release-windows.sh", error="不一致")
        (self.remote / "feature.go").write_text("later")
        self.commit(self.remote)
        self.build("scripts/build-release-windows.sh", error="main 已变化")

    def test_source_changed_during_build(self):
        self.prepare()
        self.env["EDIT_SOURCE"] = "1"
        self.build(error="快照内容已变化")
        self.assertFalse((self.out / "release-info.json").exists())

    def test_main_changes_during_build(self):
        self.prepare()
        self.env["MOVE_REMOTE"] = str(self.remote)
        self.build(error="main 已变化")
        self.assertFalse((self.out / "release-info.json").exists())

    def test_changed_report_and_bytes_after_merge(self):
        sha = self.prepare()
        self.build()
        self.integrate(sha)
        report = self.out / "release-info.json"
        original = report.read_bytes()
        data = json.loads(original)
        data["artifacts"][0]["size"] += 1
        report.write_text(json.dumps(data))
        self.build("verify", error="不匹配")
        self.archive(error="不匹配")
        self.assertFalse((self.work / "build/archives/1.0.1").exists())
        report.write_bytes(original)
        (self.out / data["artifacts"][0]["path"]).write_bytes(b"other")
        self.build("verify", error="不一致")

    def test_hidden_changes_and_manifest_overrides(self):
        self.prepare()
        self.git(self.work, "update-index", "--assume-unchanged", "feature.go")
        (self.work / "feature.go").write_text("old")
        self.build(error="隐藏")
        self.git(self.work, "update-index", "--no-assume-unchanged", "feature.go")
        (self.work / "feature.go").write_text("new")
        self.manifest["main"] = "./elsewhere"
        (self.work / "mygo.json").write_text(json.dumps(self.manifest))
        self.commit(self.work)
        self.build(error="仅允许修改版本")
        self.assertFalse(self.out.exists())

    def test_future_platform_directory_rejected(self):
        self.prepare()
        self.build("scripts/build-release.sh")
        path = self.out / "linux-amd64"
        path.mkdir()
        (path / "manual").write_text("keep")
        self.build("scripts/build-release-windows.sh", error="拒绝复用")
        self.assertFalse((self.out / "windows-amd64").exists())
        self.assertEqual((path / "manual").read_text(), "keep")

    def assert_snapshot_inputs(self):
        root = (self.root / "checked-dir").read_text().strip()
        self.assertNotEqual(Path(root), self.work)
        self.assertEqual((self.root / "inputs").read_text().splitlines(), [root + " new"] * 3)
        self.assertFalse(Path(root).exists())

    def test_concurrent_worktree_edit_and_restore(self):
        sha = self.prepare()
        self.env["EDIT_WORKTREE"] = str(self.work / "feature.go")
        self.build()
        self.assert_snapshot_inputs()
        self.integrate(sha)
        self.build("verify")

    def test_snapshot_ignores_checkout_conversions(self):
        (self.repo / ".git/info/attributes").write_text("feature.go filter=convert\n")
        self.git(self.repo, "config", "filter.convert.smudge", "sed s/new/old/g")
        self.git(self.repo, "config", "filter.convert.clean", "sed s/old/new/g")
        self.run_cmd(self.repo, "prepare", "1.0.1", self.work)
        self.assertEqual((self.work / "feature.go").read_text(), "old")
        self.manifest["version"] = "1.0.1"
        (self.work / "mygo.json").write_text(json.dumps(self.manifest))
        self.commit(self.work)
        self.build()
        self.assert_snapshot_inputs()

    def test_snapshot_transient_write_rejected(self):
        self.prepare()
        self.env["RESTORE_SOURCE"] = "1"
        self.build(error="快照内容已变化")
        self.assertFalse((self.out / "release-info.json").exists())

    def test_untrusted_origin_and_rewrite(self):
        for url in ("https://example.com/arixbit/xiaomu-desktop.git",
                    ORIGIN + "/other", "https://github.com/other/xiaomu-desktop", str(self.remote)):
            self.git(self.repo, "remote", "set-url", "origin", url)
            self.run_cmd(self.repo, "prepare", "1.0.1", self.work, error="origin")
        self.git(self.repo, "remote", "set-url", "origin", ORIGIN)
        self.git(self.repo, "config", "url." + str(self.remote) + ".insteadOf", ORIGIN)
        self.run_cmd(self.repo, "test-main", "darwin-arm64", self.work, error="origin")
        self.assertFalse(self.work.exists())

    def test_ssh_alias_and_changed_origin(self):
        alias = "git@fixture-alias:arixbit/xiaomu-desktop.git"
        ssh = self.root / "ssh"
        ssh.write_text('#!/bin/sh\ntest "$1" = -G || exit 1\necho hostname github.com\necho port 22\n')
        ssh.chmod(0o700)
        self.git(self.repo, "remote", "set-url", "origin", alias)
        self.env["FIXTURE_URL"] = alias
        sha = self.prepare()
        self.git(self.repo, "remote", "set-url", "origin", ORIGIN)
        self.build(error="origin")
        self.git(self.repo, "remote", "set-url", "origin", alias)
        ssh.write_text("#!/bin/sh\necho hostname example.com\necho port 22\n")
        self.build(error="SSH")
        ssh.write_text("#!/bin/sh\necho hostname github.com\necho port 22\n")
        self.build()
        self.integrate(sha)
        self.git(self.repo, "remote", "set-url", "origin", str(self.remote))
        self.build("verify", error="origin")
        self.archive(error="origin")

    def test_old_driver_cannot_report_success(self):
        (self.repo / "scripts/build-release-common.sh").write_text("exit 0\n")
        self.run_cmd(self.repo, "build", "-o", self.out, error="prepare")
        self.prepare()
        (self.work / "scripts/build-release-common.sh").write_text("exit 0\n")
        self.build(error="不干净")
        self.assertFalse(self.out.exists())

    def test_prepare_rejects_main_missing_platform_driver(self):
        (self.remote / "scripts/release_platform.py").rename(self.remote / "obsolete.py")
        self.commit(self.remote)
        self.run_cmd(self.repo, "prepare", "1.0.1", self.work, error="构建入口")
        self.assertFalse(self.work.exists())

    def test_no_success_without_report(self):
        self.prepare()
        code = """import sys
sys.path.insert(0, "scripts")
import release
write = release.atomic_json
release.atomic_json = lambda path, data: None if path.name == release.REPORT else write(path, data)
release.main()
"""
        self.run_cmd(self.work, sys.executable, "-B", "-c", code, "build", "-o", self.out,
                     error="发布记录不完整")

    def test_changed_artifact_during_remote_verification(self):
        sha = self.prepare()
        self.build()
        self.integrate(sha)
        self.git(self.remote, "tag", "v1.0.1", sha)
        self.env["DURING_FETCH"] = str(self.out / "darwin-arm64/xiaomu-1.0.1-arm64.dmg")
        self.run_cmd(self.work, "verify", "-o", self.out, "--require-tag", error="不一致")

    def test_changed_earlier_file_during_final_hash_pass(self):
        sha = self.prepare()
        self.build()
        self.integrate(sha)
        code = """import sys
sys.path.insert(0, "scripts")
import release
digest = release.file_hash
passes = 0
def late_edit(path):
    global passes
    if path.name == "SHA256SUMS":
        passes += 1
        if passes == 2:
            (path.parent / "darwin-arm64/xiaomu-1.0.1-arm64.dmg").write_text("changed")
    return digest(path)
release.file_hash = late_edit
release.main()
"""
        self.run_cmd(self.work, sys.executable, "-B", "-c", code, "verify", "-o", self.out,
                     error="核验期间附件或记录发生变化")

    def test_archive_requires_merge_and_original_report(self):
        sha = self.prepare()
        self.build()
        self.archive(error="尚未合入")
        self.integrate(sha)
        report = self.out / "release-info.json"
        info = json.loads(report.read_bytes())
        info["commit"] = self.base
        report.write_text(json.dumps(info))
        self.archive(error="不匹配")
        report.rename(self.root / "moved")
        self.archive(error="不完整")
        self.run_cmd(self.work, sys.executable, "-B", "scripts/local_build.py",
                     "--archive-legacy", "1.0.1", self.out, error="历史版本")
        self.assertFalse((self.work / "build/archives/1.0.1").exists())

    def test_failed_build_and_disallowed_flags(self):
        self.prepare()
        for flag in ("-upload", "-version=1.0.9", "--with-universal-bridge", "-debug"):
            self.run_cmd(self.work, "scripts/build-release.sh", "-o", self.out, flag, error="unrecognized")
        self.env["FAIL_BUILD"] = "1"
        self.build(error="停止")
        self.assertFalse((self.out / "release-info.json").exists())
        self.build("scripts/build-release-windows.sh", error="中断")
        self.build(error="全新")
