"""Build one platform from the checked snapshot supplied by release.py."""
import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

PLATFORMS = ("darwin", "windows", "linux")


def build_platform(root, platform, out, sign, key, key_file):
    macos = platform == "darwin"
    architectures = ("arm64", "amd64") if macos else ("amd64", "arm64")
    config = json.loads((root / "mygo.json").read_bytes())
    version = config["version"]
    slug = config.get("slug") or "xiaomu"
    name = config.get("name") or "Xiaomu"
    targets = ",".join(f"{platform}/{arch}" for arch in architectures)
    options = ["-skip-notarize"] if macos else []
    try:
        signing_key = key or Path(key_file).read_text().strip()
    except (OSError, UnicodeError):
        sys.exit("无法读取更新签名密钥，请检查 XIAOMU_UPDATE_KEY_FILE 或 MYGO_UPDATER_PRIVATE_KEY。")
    if not signing_key:
        sys.exit("更新签名密钥为空，发布构建已停止。")
    command = ["go", "tool", "mygo", "build", "-platform", targets, *options, "-o", str(out)]
    if sign:
        command.extend(["-sign", sign])
    subprocess.run(command, cwd=root, check=True, timeout=3600,
                   env=dict(os.environ, MYGO_UPDATER_PRIVATE_KEY=signing_key))

    if macos:
        # MyGo no longer produces the manual-install ZIP automatically. Package each
        # signed app bundle with ditto to preserve permissions, symlinks and signatures.
        for arch in architectures:
            platform_dir = out / f"darwin-{arch}"
            app_bundle = platform_dir / f"{name}.app"
            zip_path = platform_dir / f"{slug}-{version}-macos-{arch}.zip"
            if app_bundle.is_dir():
                zip_res = subprocess.run(
                    ["ditto", "-c", "-k", "--sequesterRsrc", "--keepParent", str(app_bundle), str(zip_path)]
                )
                if zip_res.returncode:
                    sys.exit(zip_res.returncode)

        # Reuse the v0.9.8 manifest so legacy Universal installs can upgrade in two hops.
        bridge_src = root / "scripts/update-darwin-universal-bridge.json"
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
        bridge_dir.mkdir()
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
    for system in PLATFORMS[:PLATFORMS.index(platform) + 1]:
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

    check_artifacts(out / "darwin-universal", ["update-darwin-universal.json"])

    if missing:
        sys.exit("发布构建不完整，以下产物缺失或为空：\n  " + "\n  ".join(missing))
    if arch_errors:
        sys.exit("架构校验失败，产物包含非预期的二进制架构：\n  " + "\n  ".join(arch_errors))
    # MyGo's per-build checksums omit manifests and are overwritten by each build.
    # Finalize only local artifacts; the helper needs just the public key.
    subprocess.run(["go", "run", "./scripts/finalize-updates", out, version,
                    config["updates"]["publicKey"], *release_files], cwd=root, check=True, timeout=300)
