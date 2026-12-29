"""Offline fixtures only. Run from the repository root."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import nullcontext
import fcntl
import json
import os
from pathlib import Path
import plistlib
import shutil
import subprocess
import tempfile
from threading import Event
import unittest
from unittest.mock import patch
import uuid

import local_build as b


VERSION = "1.2.3"


def fake_build(stage, target, version, lock):
    folder = stage / target
    folder.mkdir()
    artifact = folder / b.installers(target, version)[0]
    artifact.write_bytes(stage.name.encode())
    return [dict(name=artifact.name, path=f"{target}/{artifact.name}",
                 size=artifact.stat().st_size, sha256=b.file_hash(artifact))]


class LocalBuild(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name).resolve()
        self.folder = b.mkdirs(self.root, "Builds", b.PROJECT, "windows-arm64")
        def fake_git(*args):
            return str(self.root) if "--git-common-dir" in args else "fixture"

        for key, value in (("build", fake_build), ("git", fake_git),
                           ("workspace_lock", nullcontext)):
            mock = patch.object(b, key, value)
            mock.start()
            self.addCleanup(mock.stop)

    def run_build(self, held=False):
        return b.publish(self.folder, VERSION, 2, held)

    def read_index(self):
        with b.locked_index(self.folder) as check:
            return b.read_index(self.folder, check)

    def test_config(self):
        env = self.root / "build.env"
        self.assertEqual(b.config(env), (None, 2))
        with patch.object(Path, "cwd", return_value=self.root):
            self.assertEqual(b.storage(None, "build"), self.root / "build/tests")
        env.write_text("# OK\nXIAOMU_STORAGE_ROOT=/Volumes/Example Disk\nXIAOMU_TEST_KEEP=3")
        self.assertEqual(b.config(env), (Path("/Volumes/Example Disk"), 3))
        for value in ("", "/Volumes/..", "/Volumes/foo/link", "/Volumes/../other",
                      "/", "$(touch bad)", "/Volumes/x\nXIAOMU_TEST_KEEP=0",
                      "/Volumes/x\nXIAOMU_STORAGE_ROOT=/Volumes/y"):
            env.write_text("XIAOMU_STORAGE_ROOT=" + value)
            with self.assertRaises(ValueError):
                b.config(env)

    def test_volume(self):
        missing = self.root / "missing"
        with self.assertRaises((ValueError, OSError)):
            b.volume(missing, self.root)
        self.assertFalse(missing.exists())
        info = dict(MountPoint=str(self.root), VolumeName=self.root.name,
                    FilesystemType="apfs", Internal=False, WritableVolume=True,
                    VolumeUUID=str(uuid.uuid4()))
        with patch.object(b.sys, "platform", "darwin"), patch("os.path.ismount", return_value=True), \
                patch("subprocess.check_output", side_effect=lambda *a, **kw: plistlib.dumps(info)):
            b.volume(self.root, self.root)
            for key, value in (("WritableVolume", False), ("Internal", True),
                               ("VolumeUUID", str(uuid.uuid4())), ("VolumeName", "wrong")):
                with patch.dict(info, {key: value}), self.assertRaises(ValueError):
                    b.volume(self.root, self.root)

    def test_retention_failure_and_isolation(self):
        other = [self.root / "Releases", self.root / "Builds/other",
                 self.folder.parent / "windows-amd64", self.folder.parent / "linux-arm64"]
        for d in other:
            d.mkdir()
            (d / "manual.exe").write_bytes(b"keep")
        first, second, third = [self.run_build() for _ in range(3)]
        self.assertFalse(Path(first["paths"][0]).exists())
        before = (self.folder / "index.json").read_bytes()
        data = json.loads(before)
        self.assertEqual([data["latest"], data["previous"]], [third["id"], second["id"]])
        with patch.object(b, "build", side_effect=ValueError), self.assertRaises(ValueError):
            self.run_build()
        self.assertEqual(before, (self.folder / "index.json").read_bytes())
        for x in (second, third):
            self.assertEqual(b.file_hash(Path(x["paths"][0])), x["artifacts"][0]["sha256"])
        for d in other:
            self.assertEqual((d / "manual.exe").read_bytes(), b"keep")

    def test_hold_install_and_unlock(self):
        held = self.run_build(True)
        for _ in range(3):
            self.run_build()
        result = b.change_hold(self.folder, held["id"], True)
        self.assertEqual(result["paths"], held["paths"])
        self.assertEqual(Path(result["paths"][0]).read_text(), ".pending-" + held["id"])
        self.assertEqual(result["installation"], "manual")
        b.change_hold(self.folder, held["id"], False, held["hold_token"])
        self.assertTrue(Path(result["paths"][0]).exists())
        b.change_hold(self.folder, held["id"], False, result["hold_token"])
        self.run_build()
        self.assertFalse(Path(result["paths"][0]).exists())

    def test_install_reservation(self):
        self.folder = b.mkdirs(self.folder.parent, "darwin-arm64")
        first, second = self.run_build(True), self.run_build(True)
        sessions = {}

        def reserve(x, action):
            if action == "unpin":
                return b.change_hold(self.folder, x["id"], False, x["hold_token"])
            result = b.installation(self.folder, x["id"], action, x["hold_token"],
                                    sessions.get(x["id"]) if action == "end" else None)
            if action == "begin":
                sessions[x["id"]] = result["session"]
            return result
        with patch.object(b, "git", return_value=str(self.root)), patch.object(b.sys, "platform", "darwin"):
            with patch.object(b.platform, "machine", return_value="x86_64"), self.assertRaises(ValueError):
                reserve(first, "begin")
            with patch.object(b.platform, "machine", return_value="arm64"):
                self.assertEqual(reserve(first, "begin")["paths"], first["paths"])
                for x, action in ((second, "begin"), (first, "unpin"), (second, "end")):
                    with self.assertRaises(ValueError):
                        reserve(x, action)
                reserve(first, "end")
                self.assertTrue(reserve(second, "begin")["held"])
                reserve(second, "end")
                self.assertFalse(reserve(second, "unpin")["held"])

    def test_concurrent_commit_and_cleanup(self):
        pending = self.folder / ".pending-manual"
        pending.mkdir()
        with ThreadPoolExecutor(max_workers=4) as pool:
            results = list(pool.map(lambda _: self.run_build(), range(8)))
        ids = {r["id"] for r in results}
        self.assertEqual(len(ids), 8)
        live = {r["id"] for r in self.read_index()}
        self.assertEqual(len(live), 2)
        self.assertEqual(live, {i for i in ids if (self.folder / i).exists()})
        self.assertTrue(pending.exists())

    def test_pending_modified_while_waiting_for_index(self):
        old = [self.run_build(), self.run_build()]
        before = (self.folder / "index.json").read_bytes()
        waiting = Event()
        flock = fcntl.flock

        def observe(*args, **kwargs):
            try:
                return flock(*args, **kwargs)
            except BlockingIOError:
                waiting.set()
                raise

        with ThreadPoolExecutor(max_workers=1) as pool, patch.object(fcntl, "flock", observe):
            with b.locked(self.folder / ".index.lock"):
                job = pool.submit(self.run_build, True)
                self.assertTrue(waiting.wait(5))
                package, = self.folder.glob(".pending-*/*/*.exe")
                # Keep size and timestamps unchanged. Only a new digest detects this.
                stamp = package.stat()
                package.write_bytes(b"x" * stamp.st_size)
                os.utime(package, ns=(stamp.st_atime_ns, stamp.st_mtime_ns))
            with self.assertRaisesRegex(ValueError, "变化"):
                job.result(timeout=5)
        self.assertEqual((self.folder / "index.json").read_bytes(), before)
        self.assertEqual(len(b.status(self.folder)["unindexed"]), 1)
        for item in old:
            self.assertEqual(b.file_hash(Path(item["paths"][0])), item["artifacts"][0]["sha256"])
        self.run_build()

    def test_pending_directory_swapped_at_rename(self):
        self.run_build()
        before = (self.folder / "index.json").read_bytes()
        rename = os.rename

        def swap(src, dst, **kwargs):
            if str(src).startswith(".pending-"):
                rename(self.folder / src, self.root / "original")
                (self.folder / src).mkdir()
                (self.folder / src / "notes").write_text("personal")
            rename(src, dst, **kwargs)

        with patch.object(os, "rename", swap), self.assertRaises(ValueError):
            self.run_build()
        self.assertEqual((self.folder / "index.json").read_bytes(), before)
        notes, = self.folder.glob("*/notes")
        self.assertEqual(notes.read_text(), "personal")

    def test_target_replaced_before_expiry(self):
        first = self.run_build()
        self.run_build()
        backup = self.root / "Releases"
        expire = b.expire

        def move(*args):
            self.folder.rename(backup)
            self.folder.mkdir()
            (self.folder / "index.json").write_text("personal")
            expire(*args)

        with patch.object(b, "expire", move), self.assertRaises((ValueError, OSError)):
            self.run_build()
        self.assertEqual((self.folder / "index.json").read_text(), "personal")
        self.assertTrue((backup / first["id"] / first["artifacts"][0]["path"]).is_file())
        self.assertEqual(json.loads((backup / "index.json").read_bytes())["builds"][-1]["cleanup"], "queued")

    def test_ancestor_redirected_during_cleanup(self):
        first = self.run_build()
        self.run_build()
        moved = self.root / "moved"
        foreign = self.root / "Releases"
        other = foreign / self.folder.name
        other.mkdir(parents=True)
        (other / "index.json").write_text("personal")
        cleanup = b.cleanup_tree

        def redirect(*args):
            self.folder.parent.rename(moved)
            self.folder.parent.symlink_to(foreign)
            cleanup(*args)

        with patch.object(b, "cleanup_tree", redirect), self.assertRaises((ValueError, OSError)):
            self.run_build()
        self.assertEqual((other / "index.json").read_text(), "personal")
        tree, = (moved / self.folder.name).glob(".cleanup-*/tree")
        self.assertTrue((tree / first["artifacts"][0]["path"]).is_file())

    def test_target_redirected_while_flushing_index(self):
        first = self.run_build()
        stamp = (self.folder / "index.json").read_bytes()
        moved = self.root / "moved"
        foreign = self.root / "Releases"
        foreign.mkdir()
        (foreign / "index.json").write_text("personal")
        fsync = os.fsync

        def redirect(fd):
            fsync(fd)
            self.folder.rename(moved)
            self.folder.symlink_to(foreign)

        with patch.object(os, "fsync", redirect), self.assertRaises((ValueError, OSError)):
            b.change_hold(self.folder, first["id"], True)
        self.assertEqual((foreign / "index.json").read_text(), "personal")
        self.assertEqual((moved / "index.json").read_bytes(), stamp)

    def test_foreign_and_replaced_files(self):
        outside = self.root / "outside"
        outside.write_text("safe")
        for kind in ("extra", "symlink", "changed"):
            x = self.run_build()
            artifact = Path(x["paths"][0])
            if kind == "extra":
                (artifact.parent / "personal").write_text("safe")
            elif kind == "symlink":
                artifact.unlink()
                artifact.symlink_to(outside)
            else:
                artifact.write_text("changed")
            with self.assertRaises(ValueError):
                b.change_hold(self.folder, x["id"], True)
            self.run_build()
            self.run_build()
            self.assertTrue(artifact.exists())
            self.assertEqual(outside.read_text(), "safe")

    def test_foreign_file_before_commit(self):
        def injected(stage, *args):
            artifacts = fake_build(stage, *args)
            (stage / "notes.txt").write_text("private")
            return artifacts

        with patch.object(b, "build", injected), self.assertRaises(ValueError):
            self.run_build()
        self.assertFalse(self.read_index())
        self.assertEqual(next(self.folder.glob("*/notes.txt")).read_text(), "private")

    def test_swapped_parent(self):
        original = self.folder.parent
        moved = original.with_name("moved")
        x = self.run_build()
        original.rename(moved)
        original.symlink_to(moved)
        with self.assertRaises(OSError):
            b.open_directory(self.folder)
        self.assertTrue(Path(x["paths"][0]).exists())

    def test_links_and_traversal(self):
        (self.root / "alias").symlink_to(self.folder)
        with self.assertRaises(ValueError):
            b.mkdirs(self.root, "alias", "child")
        for name in ("../bad", "/bad", ".."):
            with self.assertRaises(ValueError):
                b.mkdirs(self.root, name)
            with self.assertRaises(ValueError):
                b.change_hold(self.folder, name, False)
        with b.locked_index(self.folder) as check:
            b.save(self.folder, [dict(id="../Releases", held=False, snapshot="0"*64)], check)
        with self.assertRaises(ValueError):
            self.run_build()

    def test_lock_timeout_and_recovery(self):
        path = self.root / "lock"
        with b.locked(path), self.assertRaises(TimeoutError):
            with b.locked(path, timeout=0):
                self.fail()
        with b.locked(path, timeout=0):
            pass

    def test_legacy_archive(self):
        version = "0.11.9"
        src = b.mkdirs(self.root, "release")
        dest = b.mkdirs(self.root, "archives")
        hashes = {}
        for target, name in b.release_files(version):
            path = b.mkdirs(src, target) / name
            if target == "darwin-universal":
                shutil.copyfile(Path("scripts/update-darwin-universal-bridge.json"), path)
            else:
                path.write_text(name)
            hashes[name] = b.file_hash(path)
        sums = src / "SHA256SUMS"
        sums.write_text("".join(f"{value}  {name}\n" for name, value in hashes.items()))
        with self.assertRaisesRegex(ValueError, "历史版本"):
            b.archive(dest, src, "0.11.10", legacy=True)
        b.archive(dest, src, version, legacy=True)
        self.assertEqual(sums.read_bytes(), (dest / version / sums.name).read_bytes())
        with self.assertRaises(ValueError):
            b.archive(dest, src, version, legacy=True)
        (src / "linux-arm64/install.sh").write_text("changed")
        with self.assertRaises(ValueError):
            b.archive(b.mkdirs(self.root, "another"), src, version, legacy=True)
        self.assertFalse((self.root / "another" / version).exists())

    def test_shell_entry(self):
        # Two real shell processes share a disposable Git repo and stub MyGo.
        scripts = b.mkdirs(self.root, "scripts")
        for name in ("build-test.sh", "local_build.py", "build_lock.py"):
            shutil.copyfile(Path("scripts") / name, scripts / name)
        (self.root / "mygo.json").write_text(json.dumps(dict(version=VERSION, out="build")))
        env = dict(os.environ, HOME=str(self.root), PATH=str(self.root) + ":" + os.environ["PATH"],
                   MYGO_UPDATER_PRIVATE_KEY="fixture", XIAOMU_UPDATE_KEY_FILE="fixture",
                   GIT_CONFIG_NOSYSTEM="1")
        for args in (["init", "-q"], ["-c", "user.name=Test", "-c", "user.email=test@example.com",
                                   "commit", "--allow-empty", "-qm", "fixture"]):
            subprocess.run(["git", *args], cwd=self.root, env=env, check=True)
        go = self.root / "go"
        go.write_text("""#!/bin/sh
set -eu
test "$*" = "tool -n mygo"
echo "$PWD/stub"
""")
        stub = self.root / "stub"
        stub.write_text(r'''#!/usr/bin/env python3
import hashlib, os, sys
from pathlib import Path
assert "MYGO_UPDATER_PRIVATE_KEY" not in os.environ and "XIAOMU_UPDATE_KEY_FILE" not in os.environ
assert sys.argv[1:5] == ["build", "-platform", "linux/amd64", "-o"]
out = Path(sys.argv[5])
d = out / "linux-amd64"
d.mkdir()
(d/"xiaomu").write_bytes(b"\x7fELF" + bytes(14) + b">\0")
files = {"xiaomu_1.2.3_amd64.deb": b"!<arch>\n", "xiaomu-1.2.3-1.x86_64.rpm": b"\xed\xab\xee\xdb",
         "xiaomu-1.2.3-linux-amd64.tar.gz": b"\x1f\x8b"}
with (out/"SHA256SUMS").open("w") as f:
    for name, value in files.items():
        (d/name).write_bytes(value)
        print(hashlib.sha256(value).hexdigest(), name, sep="  ", file=f)
''')
        for script in (go, stub):
            script.chmod(0o700)

        def invoke(_):
            raw = subprocess.check_output(["sh", "scripts/build-test.sh", "linux-amd64", "--hold"],
                                          env=env, cwd=self.root, timeout=20)
            return json.loads(raw)

        with ThreadPoolExecutor(max_workers=2) as pool:
            a, c = pool.map(invoke, range(2))
        self.assertNotEqual(a["id"], c["id"])
        for info in (a, c):
            self.assertTrue(info["held"])
            for path in info["paths"]:
                self.assertTrue(Path(path).is_file())
                self.assertIn(info["id"], Path(path).parts)

        def manage(*args, token=""):
            raw = subprocess.check_output(["sh", "scripts/build-test.sh", "linux-amd64", *args],
                                          input=token.encode(), env=env, cwd=self.root, timeout=20)
            return json.loads(raw)
        other = manage("--pin", a["id"])
        self.assertTrue(manage("--unpin", a["id"], token=a["hold_token"])["held"])
        self.assertFalse(manage("--unpin", a["id"], token=a["hold_token"])["released"])
        self.assertFalse(manage("--unpin", a["id"], token=other["hold_token"])["held"])
        self.assertEqual(len(manage("--status")["builds"]), 2)

    def test_finder_before_and_after_publication(self):
        def finder(stage, *args):
            artifacts = fake_build(stage, *args)
            (stage / ".DS_Store").write_bytes(b"before")
            return artifacts

        with patch.object(b, "build", finder):
            x = self.run_build(True)
        root = self.folder / x["id"]
        (root / ".DS_Store").write_bytes(b"after")
        (root / self.folder.name / ".DS_Store").write_bytes(b"finder")
        self.assertFalse(b.change_hold(self.folder, x["id"], False, x["hold_token"])["held"])
        self.run_build()
        self.run_build()
        self.assertFalse(root.exists())
        self.assertEqual(len(self.read_index()), 2)

    def test_finder_is_exact_regular_single_link_only(self):
        outside = self.root / "outside"
        outside.write_text("keep")
        for kind in ("symlink", "hardlink", "fifo", "directory", "unknown"):
            with self.subTest(kind=kind):
                x = self.run_build()
                root = self.folder / x["id"]
                path = root / ".DS_Store"
                if kind == "symlink":
                    path.symlink_to(outside)
                elif kind == "hardlink":
                    os.link(outside, path)
                elif kind == "fifo":
                    os.mkfifo(path)
                elif kind == "directory":
                    path.mkdir()
                else:
                    path.write_text("metadata")
                    (root / ".DS_Store.backup").write_text("personal")
                with self.assertRaises(ValueError):
                    b.change_hold(self.folder, x["id"], True)
                self.run_build()
                self.run_build()
                row = next(r for r in b.status(self.folder)["builds"] if r["id"] == x["id"])
                self.assertEqual(row["state"], "blocked")
                self.assertTrue(path.exists())
                self.assertTrue(Path(x["paths"][0]).is_file())
                self.assertEqual(outside.read_text(), "keep")

    def test_blocked_cleanup_only_retries_by_id(self):
        x = self.run_build()
        root = self.folder / x["id"]
        notes = root / ".notes"
        notes.write_text("keep")
        self.run_build()
        latest = self.run_build()
        for key in (x["id"], latest["id"], "../../unsafe"):
            with self.assertRaises(ValueError):
                b.retry_cleanup(self.folder, key)
        self.assertTrue(notes.exists())
        notes.rename(self.root / "rescued")
        self.run_build()
        self.assertTrue(root.exists())
        self.assertEqual(b.retry_cleanup(self.folder, x["id"])["cleanup"], "removed")
        self.assertFalse(root.exists())
        self.assertEqual((self.root / "rescued").read_text(), "keep")

    def test_crash_during_cleanup_and_pending_lookup(self):
        x = self.run_build()
        self.run_build()
        with patch.object(b, "expire", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            self.run_build()
        with patch.object(b, "build", side_effect=OSError), self.assertRaises(OSError):
            self.run_build()
        orphan = self.folder / uuid.uuid4().hex
        orphan.mkdir()
        data = b.status(self.folder)
        self.assertEqual(data["builds"][-1]["state"], "queued")
        self.assertEqual(data["unindexed"], [orphan.name])
        self.assertEqual(len(data["pending"]), 1)
        with self.assertRaises(ValueError):
            b.retry_cleanup(self.folder, orphan.name)
        b.retry_cleanup(self.folder, x["id"])
        self.assertTrue(orphan.exists())
        self.assertTrue((self.folder / data["pending"][0]).exists())

    def test_root_directory_replaced(self):
        x = self.run_build()
        root = self.folder / x["id"]
        old = self.root / "old"
        root.rename(old)
        root.mkdir()
        for item in old.iterdir():
            item.rename(root / item.name)
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, x["id"], True)
        self.run_build()
        self.run_build()
        self.assertTrue(Path(x["paths"][0]).exists())

    def test_distinct_holders_and_repeated_release(self):
        x = self.run_build(True)
        key = x["id"]
        second = b.change_hold(self.folder, key, True)
        self.assertNotEqual(x["hold_token"], second["hold_token"])
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, key, False)
        for expected in (True, False):
            result = b.change_hold(self.folder, key, False, x["hold_token"])
            self.assertEqual(result["released"], expected)
            self.assertTrue(result["held"])
        self.run_build()
        self.run_build()
        self.assertTrue(Path(x["paths"][0]).exists())
        for data in ((self.folder / "index.json").read_text(), json.dumps(b.status(self.folder)),
                     (self.folder / key / "build-info.json").read_text()):
            self.assertNotIn(second["hold_token"], data)
        self.assertFalse(b.change_hold(self.folder, key, False, second["hold_token"])["held"])
        self.run_build()
        self.assertFalse(Path(x["paths"][0]).exists())

    def test_install_owner_and_concurrent_holders(self):
        self.folder = b.mkdirs(self.folder.parent, "darwin-arm64")
        x = self.run_build(True)
        key, token = x["id"], x["hold_token"]
        with patch.object(b, "git", return_value=str(self.root)), patch.object(b.sys, "platform", "darwin"), \
                patch.object(b.platform, "machine", return_value="arm64"):
            session = b.installation(self.folder, key, "begin", token)["session"]
            with ThreadPoolExecutor(max_workers=4) as pool:
                pins = list(pool.map(lambda _: b.change_hold(self.folder, key, True), range(4)))
                with self.assertRaises(ValueError):
                    b.installation(self.folder, key, "end", pins[0]["hold_token"], session)
                futures = [pool.submit(b.change_hold, self.folder, key, False, pin["hold_token"])
                           for pin in pins]
                futures += [pool.submit(self.run_build) for _ in range(2)]
                for future in futures:
                    future.result()
            row = b.status(self.folder)["builds"][-1]
            self.assertTrue(row["installing"])
            self.assertEqual(row["hold_count"], 1)
            with self.assertRaises(ValueError):
                b.change_hold(self.folder, key, False, token)
            b.installation(self.folder, key, "end", token, session)
            self.assertFalse(b.change_hold(self.folder, key, False, token)["held"])

    def test_legacy_index_preserves_old_hold(self):
        x = self.run_build(True)
        y = self.run_build()
        path = self.folder / "index.json"
        data = json.loads(path.read_bytes())
        data["owner"] = f"{b.PROJECT}/{self.folder.name}/v1"
        data["builds"] = [{k: r[k] for k in ("id", "held", "snapshot")} for r in data["builds"]]
        path.write_text(json.dumps(data))
        self.assertTrue(b.status(self.folder)["builds"][-1]["legacy"])
        self.assertEqual(json.loads(path.read_bytes()), data)
        pin = b.change_hold(self.folder, x["id"], True)
        b.change_hold(self.folder, x["id"], False, pin["hold_token"])
        self.run_build()
        self.run_build()
        self.assertTrue(Path(x["paths"][0]).exists())
        self.assertTrue(Path(y["paths"][0]).exists())
        self.assertTrue(json.loads(path.read_bytes())["owner"].endswith("/v3"))
        self.assertFalse(b.status(self.folder)["builds"][-1]["identity_recorded"])

    def test_cleanup_interrupted_after_directory_removed(self):
        x = self.run_build()
        self.run_build()
        expire = b.expire

        def interrupted(*args):
            expire(*args)
            raise KeyboardInterrupt

        with patch.object(b, "expire", interrupted), self.assertRaises(KeyboardInterrupt):
            self.run_build()
        row = b.status(self.folder)["builds"][-1]
        self.assertFalse(row["present"])
        self.assertEqual(row["state"], "queued")
        self.assertEqual(b.retry_cleanup(self.folder, x["id"])["cleanup"], "already-absent")
        self.assertEqual(len(self.read_index()), 2)

    def test_finder_cross_device_is_rejected(self):
        x = self.run_build(True)
        root = self.folder / x["id"]
        (root / ".DS_Store").write_bytes(b"finder")
        original = os.stat

        def different_device(name, *args, **kwargs):
            s = original(name, *args, **kwargs)
            if name == ".DS_Store":
                fields = list(s)
                fields[2] += 1  # st_dev
                return os.stat_result(fields)
            return s

        with patch.object(os, "stat", different_device), self.assertRaisesRegex(ValueError, "跨卷"):
            b.change_hold(self.folder, x["id"], False, x["hold_token"])
        self.assertEqual(b.status(self.folder)["builds"][0]["hold_count"], 1)

    def test_public_name_recreated_before_unlink(self):
        first = self.run_build()
        self.run_build()
        artifact = Path(first["paths"][0])
        unlink = os.unlink
        claimed = []

        def recreate(name, *, dir_fd):
            # An unrelated writer reuses the public path as deletion begins.
            if not claimed:
                artifact.parent.mkdir(parents=True, exist_ok=True)
                artifact.write_text("personal")
            claimed.append(name)
            unlink(name, dir_fd=dir_fd)

        with patch.object(os, "unlink", recreate):
            self.run_build()
        self.assertTrue(claimed)
        self.assertNotIn(artifact.name, claimed)
        self.assertEqual(artifact.read_text(), "personal")
        self.assertIn(first["id"], b.status(self.folder)["unindexed"])

    def test_file_replaced_during_private_claim(self):
        first = self.run_build()
        self.run_build()
        artifact = Path(first["paths"][0])
        rename = os.rename
        personal = self.root / "personal"
        personal.write_text("keep me")

        def replace(name, dest, **kwargs):
            if name == artifact.name:
                fd = kwargs["src_dir_fd"]
                rename(name, self.root / "original", src_dir_fd=fd)
                rename(personal, name, dst_dir_fd=fd)
            rename(name, dest, **kwargs)

        with patch.object(os, "rename", replace):
            result = self.run_build()
        self.assertEqual(result["cleanup_pending"], [first["id"]])
        row = b.status(self.folder)["builds"][-1]
        self.assertEqual(row["state"], "blocked")
        box = self.folder / row["quarantine"]
        self.assertIn("keep me", [f.read_text() for f in box.iterdir() if f.is_file()])
        self.assertTrue((self.root / "original").exists())
        with self.assertRaises(ValueError):
            b.retry_cleanup(self.folder, first["id"])

    def test_root_moved_outside_before_removal(self):
        first = self.run_build()
        self.run_build()
        outside = self.root / "outside"
        original = b.cleanup_tree

        def move(parent, quarantine, box, root, entries):
            os.rename("tree", outside, src_dir_fd=box)
            original(parent, quarantine, box, root, entries)

        with patch.object(b, "cleanup_tree", move):
            self.run_build()
        row = b.status(self.folder)["builds"][-1]
        self.assertEqual(row["state"], "blocked")
        self.assertTrue((outside / "build-info.json").exists())
        self.assertTrue((outside / first["artifacts"][0]["path"]).exists())

    def test_interrupted_quarantine_can_resume(self):
        first = self.run_build()
        self.run_build()
        with patch.object(b, "cleanup_tree", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            self.run_build()
        status = b.status(self.folder)
        old = status["builds"][-1]
        self.assertFalse(old["present"])
        self.assertEqual(status["quarantines"], [old["quarantine"]])
        self.assertEqual(b.retry_cleanup(self.folder, first["id"])["cleanup"], "removed")
        self.assertFalse(b.status(self.folder)["quarantines"])

    def test_v1_swapped_root_never_auto_adopted(self):
        x = self.run_build()
        key = x["id"]
        record = self.read_index()[0]
        old = {k: record[k] for k in ("id", "held", "snapshot")}
        (self.folder / "index.json").write_text(json.dumps(dict(
            owner=f"{b.PROJECT}/{self.folder.name}/v1", builds=[old], latest=key, previous=None)))
        root = self.folder / key
        moved = self.root / "original"
        root.rename(moved)
        root.mkdir()
        for item in list(moved.iterdir()):
            item.rename(root / item.name)
        pin = b.change_hold(self.folder, key, True)
        b.change_hold(self.folder, key, False, pin["hold_token"])
        self.run_build()
        self.run_build()
        self.assertTrue(Path(x["paths"][0]).exists())
        self.assertFalse(b.status(self.folder)["builds"][-1]["identity_recorded"])
        with self.assertRaises(ValueError):
            b.retry_cleanup(self.folder, key)

    def test_cleanup_save_failure_returns_committed_hold(self):
        old = self.run_build()
        self.run_build()
        save = b.save

        def fail_second(folder, rows, check):
            if len(rows) == 2:
                raise OSError("fixture full")
            save(folder, rows, check)

        with patch.object(b, "save", fail_second):
            result = self.run_build(True)
        self.assertEqual(result["cleanup_pending"], [old["id"]])
        self.assertTrue(Path(result["paths"][0]).exists())
        self.assertEqual(self.read_index()[0]["id"], result["id"])
        self.assertTrue(b.change_hold(self.folder, result["id"], False, result["hold_token"])["released"])
        self.assertEqual(b.retry_cleanup(self.folder, old["id"])["cleanup"], "already-absent")

    def prepare_install(self):
        self.folder = b.mkdirs(self.folder.parent, "darwin-arm64")
        for obj, name, value in ((b.sys, "platform", "darwin"), (b.platform, "machine", lambda: "arm64")):
            mock = patch.object(obj, name, value)
            mock.start()
            self.addCleanup(mock.stop)
        x = self.run_build(True)
        return x["id"], x["hold_token"]

    def test_previous_end_cannot_release_next_installation(self):
        key, token = self.prepare_install()
        first = b.installation(self.folder, key, "begin", token)["session"]
        b.installation(self.folder, key, "end", token, first)
        second = b.installation(self.folder, key, "begin", token)["session"]
        self.assertNotEqual(first, second)
        for stale in (None, first):
            with self.assertRaises(ValueError):
                b.installation(self.folder, key, "end", token, stale)
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, key, False, token)
        self.run_build()
        self.run_build()
        self.assertTrue((self.folder / key).is_dir())
        self.assertEqual(b.status(self.folder)["host_install"]["session"], second)
        b.installation(self.folder, key, "end", token, second)

    def test_failed_install_commit_rolls_back_host(self):
        key, token = self.prepare_install()
        with patch.object(b, "save", side_effect=OSError("fixture full")), self.assertRaises(OSError):
            b.installation(self.folder, key, "begin", token)
        self.assertIsNone(b.status(self.folder)["host_install"])
        self.assertTrue(b.change_hold(self.folder, key, False, token)["released"])
        other = self.run_build(True)
        self.assertTrue(b.installation(self.folder, other["id"], "begin", other["hold_token"])["session"])

    def check_host_only_recovery(self, key, token, peer):
        status = b.status(self.folder)
        host = status["host_install"]
        self.assertFalse(host["matched"])
        self.assertNotIn("installing", self.read_index()[0])
        self.assertTrue(status["builds"][0]["installing"])
        self.assertEqual(status["builds"][0]["session"], host["session"])
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, key, False, token)
        with self.assertRaises(ValueError):
            b.installation(self.folder, key, "end", peer, host["session"])
        self.assertTrue(b.change_hold(self.folder, key, False, peer)["held"])
        other = self.run_build(True)
        with self.assertRaises(ValueError):
            b.installation(self.folder, other["id"], "begin", other["hold_token"])
        b.installation(self.folder, key, "end", token, host["session"])
        self.assertTrue(b.change_hold(self.folder, key, False, token)["released"])
        booking = b.installation(self.folder, other["id"], "begin", other["hold_token"])
        self.assertTrue(b.status(self.folder)["host_install"]["matched"])
        b.installation(self.folder, other["id"], "end", other["hold_token"], booking["session"])
        self.assertIsNone(b.status(self.folder)["host_install"])

    def test_begin_index_write_and_rollback_failure(self):
        key, token = self.prepare_install()
        peer = b.change_hold(self.folder, key, True)["hold_token"]
        reservation = self.root / "xiaomu-install.json"
        replace = os.replace

        def fail_index(src, dst, **kwargs):
            if dst == Path("index.json"):
                self.assertTrue(reservation.is_file())
                raise OSError("index full")
            return replace(src, dst, **kwargs)

        with patch.object(os, "replace", fail_index), \
                patch.object(Path, "unlink", autospec=True, side_effect=OSError("busy")) as unlink, \
                self.assertRaises(OSError):
            b.installation(self.folder, key, "begin", token)
        unlink.assert_called_once_with(reservation)
        self.check_host_only_recovery(key, token, peer)

    def test_end_host_unlink_failure(self):
        key, token = self.prepare_install()
        peer = b.change_hold(self.folder, key, True)["hold_token"]
        session = b.installation(self.folder, key, "begin", token)["session"]
        with patch.object(Path, "unlink", autospec=True, side_effect=OSError("busy")) as unlink, \
                self.assertRaises(OSError):
            b.installation(self.folder, key, "end", token, session)
        unlink.assert_called_once_with(self.root / "xiaomu-install.json")
        self.check_host_only_recovery(key, token, peer)

    def test_interrupted_install_protects_hold_and_recovers(self):
        key, token = self.prepare_install()
        with patch.object(b, "save", side_effect=KeyboardInterrupt), self.assertRaises(KeyboardInterrupt):
            b.installation(self.folder, key, "begin", token)
        host = b.status(self.folder)["host_install"]
        self.assertFalse(host["matched"])
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, key, False, token)
        with self.assertRaises(ValueError):
            b.installation(self.folder, key, "end", token, uuid.uuid4().hex)
        b.installation(self.folder, key, "end", token, host["session"])
        session = b.installation(self.folder, key, "begin", token)["session"]
        with patch.object(Path, "unlink", side_effect=OSError), self.assertRaises(OSError):
            b.installation(self.folder, key, "end", token, session)
        with self.assertRaises(ValueError):
            b.change_hold(self.folder, key, False, token)
        b.installation(self.folder, key, "end", token, session)
        self.assertTrue(b.change_hold(self.folder, key, False, token)["released"])

    def test_v2_upgrade_preserves_holds_and_trusted_identity(self):
        x = self.run_build(True)
        path = self.folder / "index.json"
        data = json.loads(path.read_bytes())
        data["owner"] = f"{b.PROJECT}/{self.folder.name}/v2"
        path.write_text(json.dumps(data))
        self.run_build()
        self.run_build()
        self.assertTrue(Path(x["paths"][0]).exists())
        self.assertTrue(b.status(self.folder)["builds"][-1]["identity_recorded"])
        b.change_hold(self.folder, x["id"], False, x["hold_token"])
        self.run_build()
        self.assertFalse(Path(x["paths"][0]).exists())

    def test_cli_requires_matching_install_session(self):
        from io import StringIO

        key, token = self.prepare_install()
        def invoke(*args):
            with patch.object(b.sys, "stdin", StringIO(token + "\n")), \
                    patch.object(b.sys, "argv", ["build-test.sh", self.folder.name, *args]), \
                    patch.object(Path, "home", return_value=self.root), \
                    patch.object(b, "storage", return_value=self.folder.parent):
                return b.main()

        booking = invoke("--begin-install", key)
        with self.assertRaises(ValueError):
            invoke("--end-install", key)
        with self.assertRaises(ValueError):
            invoke("--end-install", key, "--session", uuid.uuid4().hex)
        self.assertTrue(invoke("--status")["host_install"]["matched"])
        self.assertEqual(invoke("--end-install", key, "--session", booking["session"])["installation"], "ended")
        self.assertTrue(invoke("--unpin", key)["released"])
