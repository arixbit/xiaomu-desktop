#!/bin/sh
set +x
set -eu

cd "$(dirname "$0")/.."

if [ -z "${MYGO_UPDATER_PRIVATE_KEY:-}" ]; then
  key_file=${XIAOMU_UPDATE_KEY_FILE:-"$HOME/Library/Application Support/Xiaomu/release-keys/mygo-update.key"}
  if [ ! -r "$key_file" ]; then
    printf '%s\n' '缺少更新签名密钥。请设置 XIAOMU_UPDATE_KEY_FILE 或 MYGO_UPDATER_PRIVATE_KEY。' >&2
    exit 1
  fi
  MYGO_UPDATER_PRIVATE_KEY=$(cat "$key_file")
  export MYGO_UPDATER_PRIVATE_KEY
fi

if [ -z "$MYGO_UPDATER_PRIVATE_KEY" ]; then
  printf '%s\n' '更新签名密钥为空，发布构建已停止。' >&2
  exit 1
fi

command -v python3 >/dev/null 2>&1 || {
  printf '%s\n' '需要 python3 来读取 mygo.json 并检查发布产物。' >&2
  exit 1
}

python3 - "$@" <<'PYTHON'
import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path.cwd() / "scripts"))
from build_lock import workspace_lock

platform, *raw_args = sys.argv[1:]
if platform not in ("darwin", "windows", "linux"):
    sys.exit("不支持的发布平台。")
macos = platform == "darwin"
linux = platform == "linux"
platform_name = {"darwin": "macOS", "windows": "Windows", "linux": "Linux"}[platform]
architectures = ("arm64", "amd64") if macos else ("amd64", "arm64")
architecture_label = " 与 ".join(architectures)

build_args = []
with_universal_bridge = False
flags = iter(raw_args)
output_override = ""
for arg in flags:
    if macos and arg in ("-with-universal-bridge", "--with-universal-bridge"):
        with_universal_bridge = True
        continue

    # Go's flag parser stops at -- or at the first positional argument.
    if arg in ("--", "-") or not arg.startswith("-"):
        project = next(flags, ".") if arg == "--" else arg
        if Path(project).resolve() != Path.cwd() or next(flags, None) is not None:
            sys.exit("此脚本只能构建当前小幕项目。")
        build_args.append(arg)
        if arg == "--" and project != ".":
            build_args.append(project)
        break

    option, separator, value = arg.partition("=")
    if option in ("-platform", "--platform"):
        sys.exit(f"{platform_name} 发布固定构建 {architecture_label}，不能指定 -platform。")
    if option in ("-upload", "--upload"):
        sys.exit("请校验本地构建产物后单独上传，不能指定 -upload。")
    build_args.append(arg)
    if option in ("-o", "--o", "-sign", "--sign"):
        if not separator:
            value = next(flags, None)
            if value is None:
                sys.exit(f"{option} 缺少参数。")
            build_args.append(value)
        if option in ("-o", "--o"):
            output_override = value

with open("mygo.json", encoding="utf-8") as manifest:
    config = json.load(manifest)
version = config["version"]
slug = config.get("slug") or "xiaomu"
name = config.get("name") or "Xiaomu"
out = Path(os.path.normpath(output_override or config.get("out") or "dist"))


def build(targets, *options):
    args = build_args if macos else raw_args
    with workspace_lock() as lock:
        result = subprocess.run(["go", "tool", "mygo", "build", "-platform", targets, *options, *args], **lock)
    if result.returncode:
        sys.exit(result.returncode)


targets = ",".join(f"{platform}/{arch}" for arch in architectures)
build_options = ["-skip-notarize"] if macos else []
build(targets, *build_options)

if macos:
    # MyGo no longer produces the manual-install ZIP automatically. Package each
    # signed app bundle with ditto to preserve permissions, symlinks and signatures.
    for arch in architectures:
        platform_dir = out / f"darwin-{arch}"
        app_bundle = platform_dir / f"{name}.app"
        zip_path = platform_dir / f"{slug}-{version}-macos-{arch}.zip"
        if app_bundle.is_dir():
            if zip_path.exists():
                zip_path.unlink()
            zip_res = subprocess.run(
                ["ditto", "-c", "-k", "--sequesterRsrc", "--keepParent", str(app_bundle), str(zip_path)]
            )
            if zip_res.returncode:
                sys.exit(zip_res.returncode)

    if with_universal_bridge:
        build("darwin/universal", "-skip-dmg", "-skip-notarize")
    else:
        # Reuse the v0.9.8 manifest so legacy Universal installs can upgrade in two hops.
        bridge_src = Path("scripts/update-darwin-universal-bridge.json")
        if not bridge_src.is_file():
            sys.exit(f"缺少静态过渡桥接清单：{bridge_src}")
        bridge_meta = json.loads(bridge_src.read_text(encoding="utf-8"))
        sig = base64.b64decode(bridge_meta.get("signature") or "", validate=True)
        if (
            not bridge_meta.get("version")
            or not str(bridge_meta.get("url") or "").startswith("https://")
            or int(bridge_meta.get("size") or 0) <= 0
            or len(sig) != 64
        ):
            sys.exit(f"静态过渡桥接清单校验失败：{bridge_src}")
        bridge_dir = out / "darwin-universal"
        if bridge_dir.exists():
            shutil.rmtree(bridge_dir)
        bridge_dir.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(bridge_src, bridge_dir / "update-darwin-universal.json")

release_files = []
missing = []
arch_errors = []
lipo_bin = shutil.which("lipo") if macos else None


def check_artifacts(platform_dir, names):
    for filename in names:
        artifact = platform_dir / filename
        release_files.append(artifact)
        if not artifact.is_file() or artifact.stat().st_size == 0:
            missing.append(str(artifact))


def check_architectures(platform_dir, *expected):
    if not lipo_bin:
        return
    for rel in (f"{name}.app/Contents/MacOS/{name}", f"{name}.app/Contents/Resources/libmpv.dylib"):
        binary = platform_dir / rel
        if not binary.is_file():
            continue
        probe = subprocess.run([lipo_bin, "-archs", str(binary)], capture_output=True, text=True)
        got = probe.stdout.strip()
        matches = got == expected[0] if len(expected) == 1 else set(got.split()) == set(expected)
        if probe.returncode != 0 or not matches:
            arch_errors.append(f"{binary}: 期望 {' '.join(expected)}，实际 {got or probe.stderr.strip()}")


def check_linux_architecture(platform_dir, arch):
    expected = {"amd64": 0x3E, "arm64": 0xB7}[arch]
    binary = platform_dir / slug
    if not binary.is_file():
        missing.append(str(binary))
        return
    header = binary.read_bytes()[:20]
    if len(header) < 20 or header[:4] != b"\x7fELF":
        arch_errors.append(f"{binary}: 非有效 ELF 二进制")
        return
    machine = int.from_bytes(header[18:20], "little")
    if machine != expected:
        arch_errors.append(f"{binary}: 期望 ELF machine 0x{expected:x} ({arch})，实际 0x{machine:x}")


# MyGo may skip NSIS without failing, so validate all platform installers too.
for system in ("darwin", "windows", "linux"):
    if system != platform and not any((out / f"{system}-{arch}").is_dir() for arch in architectures):
        continue
    for arch in architectures:
        target = f"{system}-{arch}"
        if system == "darwin":
            installers = (f"{slug}-{version}-{arch}.dmg", f"{slug}-{version}-macos-{arch}.zip")
        elif system == "linux":
            rpm_arch = "x86_64" if arch == "amd64" else "aarch64"
            installers = (f"{slug}_{version}_{arch}.deb", f"{slug}-{version}-1.{rpm_arch}.rpm", "install.sh")
        else:
            installers = (f"{slug}-setup-{version}-{arch}.exe",)
        platform_dir = out / target
        check_artifacts(platform_dir, (*installers, f"{slug}-{version}-{target}.tar.gz", f"update-{target}.json"))
        if system != platform:
            continue
        if macos:
            check_architectures(platform_dir, "arm64" if arch == "arm64" else "x86_64")
        elif system == "linux":
            check_linux_architecture(platform_dir, arch)

if macos or (out / "darwin-universal").is_dir():
    platform_dir = out / "darwin-universal"
    artifacts = ["update-darwin-universal.json"]
    if with_universal_bridge:
        artifacts.insert(0, f"{slug}-{version}-darwin-universal.tar.gz")
    check_artifacts(platform_dir, artifacts)
    if with_universal_bridge:
        check_architectures(platform_dir, "x86_64", "arm64")

if missing:
    sys.exit("发布构建不完整，以下产物缺失或为空：\n  " + "\n  ".join(missing))
if arch_errors:
    sys.exit("架构校验失败，产物包含非预期的二进制架构：\n  " + "\n  ".join(arch_errors))
# MyGo's per-build checksums omit manifests and are overwritten by each build.
# Finalize only local artifacts; the helper needs just the public key.
os.environ.pop("MYGO_UPDATER_PRIVATE_KEY", None)
subprocess.run(["go", "run", "./scripts/finalize-updates", out, version,
                config["updates"]["publicKey"], *release_files], check=True)
PYTHON
