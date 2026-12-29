# 发布维护

小幕从 v0.3.0 起使用 MyGo 原生更新器。macOS、Windows、Linux 的 amd64 和 arm64 共用发行页，每次正式发布都要附上六份分架构清单、对应的完整更新包和固定的 macOS Universal 桥接清单。MyGo 用内置 Ed25519 公钥校验更新包的 SHA-256 摘要签名，验证通过后才替换应用。更新包签名与安装器代码签名、公证各自独立。

## 桌面更新源迁移（计划从 v0.11.6 起）

- 六个目标均先查 `https://dl.arixbit.me/desktop/stable/update-<target>.json`，其中 `<target>` 为 `<os>-<arch>`。主域网络失败或清单不可用时，先查 `https://xiaomu.arixbit.me/desktop/stable/update-<target>.json`。两个域名都不可用才查 GitHub 的 `releases/latest/download/update-<target>.json`。仅 macOS 在 GitHub 分架构清单返回 404 时继续查询原 GitHub Universal 桥。MyGo 只提供高于当前版本的更新。
- 初始 stable 和退回 v0.11.5 时，六份分架构清单跳转到 GitHub v0.11.5 对应的原清单。接受该版本同平台、同架构的原始 GitHub 包地址，不再查询 latest。Universal 跳转始终保留。
- 新清单内的完整包地址为 `https://dl.arixbit.me/desktop/v<version>/xiaomu-<version>-<os>-<arch>.tar.gz`。两域清单逐字节相同，内部 `url` 始终写 dl。客户端先精确核对 HTTPS 地址、版本、平台与文件名，再按命中的清单源选择下载地址，保持清单原字节。
- 从 dl 取得清单时，包按 dl、官网同路径、本仓库 `releases/download/v<version>/` 同名附件的顺序尝试。官网清单命中时直接从官网取包，再回退 GitHub。两域清单都失败而 GitHub 命中时直接使用对应 GitHub 包。跨源续传沿用同一清单地址、版本、签名和大小。禁止 HTTPS 降级，取消后停止请求。响应超长或签名错误时拒绝安装，不以换源绕过校验。
- **v0.11.5 只从 GitHub latest 查清单，但此次升级就会按 v0.11.6 新清单中的 dl 地址下载包。** 旧程序没有新加的 GitHub 包回退能力。安装新版后才优先查 dl stable。不改写任何已发布版本的附件。

## 签名密钥

公钥在 `mygo.json` 的 `updates.publicKey` 中；私钥只保存在维护者本机：

`~/Library/Application Support/Xiaomu/release-keys/mygo-update.key`

请将这份私钥备份到自己的密码管理器或安全离线备份。后续版本必须沿用同一密钥；丢失或更换会让已安装 App 无法验证后续更新。不要把私钥提交到仓库、发布附件或写入日志。`.gitignore` 已忽略 `mygo-update.key`。

## 正式构建与来源核验

“打正式版本”只准备本地构建和来源记录。“发布新版本”还需按下文核验 PR、标签、附件和发布授权。脚本不会自动提交、推送、合并、打标签、上传或切换 stable。普通测试和指定最新 main 的测试见[本地构建说明](local-build.md)。

### 1. 从远程 main 准备版本

在 macOS 上从仓库根目录执行，脚本只接受 `arixbit/xiaomu-desktop` 的 GitHub HTTPS 或 SSH 地址。SSH 别名须经 `ssh -G` 解析到 `github.com` 的 22 端口或 `ssh.github.com` 的 443 端口。要求单一有效拉取地址，准备后切换地址需要重新准备。不要在远程地址中嵌入凭据。将示例中的 X.Y.Z 换成高于主线的新版本。工作目录必须尚不存在。

```sh
python3 -B scripts/release.py prepare X.Y.Z ../xiaomu-release-vX.Y.Z
cd ../xiaomu-release-vX.Y.Z
```

脚本在线查询远端 main 和版本标签，按完整提交号创建独立的 `release/vX.Y.Z` 分支及 worktree，在该 worktree 的 Git 私有目录记录基准和远端地址。旧记录未绑定地址时需重新准备。远程不可用、版本已打标签、目录或分支冲突时停止。原工作区的改动不参与打包。不要从旧功能分支复制源码或复用其他 worktree 的记录。

在新 worktree 中更新 `mygo.json` 的顶层 version、`CHANGELOG.md`、`README.md`、`resources/THIRD_PARTY_NOTICES.txt` 和 `docs/releases/vX.Y.Z.md`，按需同步 `docs/index.html` 和 `docs/llms.txt`。核对预期功能的 PR 已合入基准，按授权提交版本资料。脚本只允许这些文件发生变化，业务修改应先通过其他 PR 合入 main。正式构建前保留干净工作区，构建期间不要切分支或并行修改文件。

### 2. 锁定提交并构建六个目标

```sh
python3 -B scripts/release.py build -o build/releases/vX.Y.Z
```

统一入口直接执行前置检查、各平台构建和结果核验，只有完整记录与全部附件吻合才返回报告路径。三个原有平台入口也可在同一发布 worktree 依次调用，均执行相同检查。两种方式任选其一。首步必须指定尚不存在的输出目录。后续步骤必须继续使用同一路径。

```sh
sh scripts/build-release.sh -o build/releases/vX.Y.Z
sh scripts/build-release-windows.sh -o build/releases/vX.Y.Z
sh scripts/build-release-linux.sh -o build/releases/vX.Y.Z
```

统一构建从发布提交的 Git 对象读取原始文件，绕开检出过滤器。检查和六个目标使用同一份私有临时快照。跟踪文件只读，MyGo 仍可在快照中临时生成 Windows 资源。分开调用平台入口时，各次按锁定的提交和源码树重建相同内容的快照。脚本在检查和编译前后核对文件字节、变更时间及额外文件，异常即停止。正常退出或捕获的失败会清理本次临时快照，不删除原 worktree 和历史产物。

首次构建会运行 `sh scripts/check-local.sh`（离线打包回归、Go 测试、vet 和竞态检查）。每个平台核对远程基准、Git 提交与源码树、工作区状态、工具链版本、输出目录身份及已有附件的 SHA-256。使用独立进程环境禁用父级 go.work 和本机 GOFLAGS 覆盖。不得跳过检查、覆盖版本或用 MyGo 直接上传。

中断或失败的输出目录保留供核查，不得混入下一批次。修复问题后从 macOS 步骤开始，选择全新目录，例如 `build/releases/vX.Y.Z-retry1`。远端 main 前进时先停止并核对新增提交，确认后重新准备独立 worktree 和构建。旧分支同名时先由维护者保留并改名，不自动删除或强制覆盖。

完整构建成功后查看 `release-info.json`。记录包含基准 main、构建提交、源码树、版本号、Go/MyGo 版本、时间、检查结果、平台及附件相对路径、大小和哈希。它仅供内部核验和本地归档，不加入公开附件或 SHA256SUMS。不要删除发布 worktree 或其 Git 私有记录，直至完成核验和归档。

### 3. 合并版本 PR 后再核验

按授权提交版本 PR。合并后，在原发布 worktree 中，准备 GitHub 草稿前及公开 latest 前都执行以下检查。

```sh
python3 -B scripts/release.py verify -o build/releases/vX.Y.Z
```

远端 main 必须为本次构建提交本身，或以原基准和构建提交为两个父提交的正常合并提交，且源码树完全一致。压缩合并、变基重写、额外提交或附件变化都会中止。未建标签时草稿的目标必须指定输出的完整 commit，不能使用浮动分支名。标签存在时必须指向构建提交。公开后、切换 stable 前再次核对实际标签。

```sh
python3 -B scripts/release.py verify -o build/releases/vX.Y.Z --require-tag
```

核验在远程查询前后都比对 Git 私有记录、来源报告和全部附件。准备上传时只使用本次核验返回的附件路径、大小与 SHA-256，同名的两份 `install.sh` 只上传一份。逐一比对草稿上实际文件的字节与此次核验结果，再进行镜像和公开。核验成功后文件仍可被外部程序改写，勿按扩展名扫描上传，文件有变化必须中止。脚本不操作线上发布，仍须按下文验证线上附件与客户端升级。任何一步失败都不得继续对外发布。

### 平台产物和签名

脚本默认读取上述私钥路径，也可用 `XIAOMU_UPDATE_KEY_FILE` 指定路径，或让 CI 从密钥库注入 `MYGO_UPDATER_PRIVATE_KEY`。缺少密钥时脚本会停止；MyGo 会拒绝与公钥不匹配的密钥。脚本固定分架构构建 `darwin/arm64`（Apple Silicon）与 `darwin/amd64`（Intel）两套独立包，并在所选输出目录检查全部 DMG、ZIP、签名更新包、更新清单及单架构二进制，缺少或架构不符都会失败。普通 `go tool mygo build` 仍可用于本地测试，但缺少私钥时不会生成在线更新附件，不能直接用作公开发布。

默认构建还会把仓库内固化的 2 KB `v0.9.8` 签名桥接清单（`scripts/update-darwin-universal-bridge.json`，其 `url` 固定指向 `v0.9.8` Release 内保留的 `xiaomu-0.9.8-darwin-universal.tar.gz`）自动复制到 `<输出目录>/darwin-universal/update-darwin-universal.json`。后续版本（`v0.9.9+`）**无需再构建或上传 47 MB Universal 更新包**，只需在每次 Release 一并上传这份 2 KB 的 `update-darwin-universal.json`（且不删除 `v0.9.8` Release），即可让仍停留在 `v0.3.0–v0.9.7` 的旧版 macOS 用户永久自动两跳升级（先升 `v0.9.8` 桥梁版，重启后再自动升至最新单架构轻量版），不会遇到 404 断更。正式发布保持桥接清单原字节，不使用 `--with-universal-bridge`。

Windows 发布用 `sh scripts/build-release-windows.sh -o build/releases/vX.Y.Z`，同样需要上述更新签名密钥。脚本固定构建 `windows/amd64` 与 `windows/arm64`（均由 `mygo-player v0.6.2` 自动随包内置对应架构的 `mpv-2.dll`），并在所选输出目录检查安装包、签名更新包及更新清单，缺少任一产物都会失败。验证后按下节上传附件。

Linux 发布用 `sh scripts/build-release-linux.sh -o build/releases/vX.Y.Z`，同样需要上述更新签名密钥。脚本固定构建 `linux/amd64` 与 `linux/arm64`，并在所选输出目录检查 `.deb`、`.rpm`、`tar.gz`、`install.sh`、签名更新包、更新清单与 ELF 架构，缺少或架构不符都会失败。

Windows 上 MyGo 会自动下载 NSIS，macOS/Linux 上需要 `makensis`。安装包未做代码签名，用户首次安装会遇到 SmartScreen 提示。`scripts/installer.nsh` 按固定文件名清理小幕的安装文件，安装目录为空时才移除。新增 Windows 打包资源时同步维护卸载列表。

## 发布附件

从干净的发布提交构建 macOS（`darwin/arm64` 与 `darwin/amd64`）、Windows（`windows/amd64` 与 `windows/arm64`）与 Linux（`linux/amd64` 与 `linux/arm64`）包，通过 PR 合并，并将 Release 标签指向用于构建的提交。验证 App 版本、正式图标、各自单架构与签名后，准备以下文件：

- `xiaomu-<版本>-arm64.dmg` / `xiaomu-<版本>-amd64.dmg`：macOS Apple Silicon / Intel 手动安装镜像。
- `xiaomu-<版本>-macos-arm64.zip` / `xiaomu-<版本>-macos-amd64.zip`：macOS 可选手动安装压缩包。
- `xiaomu-<版本>-darwin-arm64.tar.gz` / `xiaomu-<版本>-darwin-amd64.tar.gz`：macOS 更新器下载的对应架构签名更新包。
- `update-darwin-arm64.json` / `update-darwin-amd64.json`：与各架构更新包配套的版本、说明、大小和签名。
- `update-darwin-universal.json`：由构建脚本自动从 `scripts/update-darwin-universal-bridge.json` 复用的 2 KB 固定桥接清单（指向 `v0.9.8` Release 内的 Universal 归档，无需再上传新的 Universal `.tar.gz`），保障 `v0.3.0–v0.9.7` 旧版 macOS 永久两跳自动更新不碰 404。
- `xiaomu-setup-<版本>-amd64.exe` / `xiaomu-setup-<版本>-arm64.exe`：Windows x64 / ARM64 安装包（NSIS，内置对应架构 `mpv-2.dll`）。
- `xiaomu-<版本>-windows-amd64.tar.gz` / `xiaomu-<版本>-windows-arm64.tar.gz`：Windows x64 / ARM64 更新器下载的签名更新包。
- `update-windows-amd64.json` / `update-windows-arm64.json`：与 Windows 各架构更新包配套的版本、说明、大小和签名。
- `xiaomu_<版本>_amd64.deb` / `xiaomu_<版本>_arm64.deb`：Debian / Ubuntu x64 与 ARM64 安装包。
- `xiaomu-<版本>-1.x86_64.rpm` / `xiaomu-<版本>-1.aarch64.rpm`：Fedora 等发行版 x64 与 ARM64 安装包。
- `xiaomu-<版本>-linux-amd64.tar.gz` / `xiaomu-<版本>-linux-arm64.tar.gz`：Linux x64 / ARM64 免安装归档兼签名更新包。
- `update-linux-amd64.json` / `update-linux-arm64.json`：与 Linux 各架构更新包配套的版本、说明、大小和签名。
- `install.sh`：Linux 一键安装脚本。
- `SHA256SUMS`：所有上传附件（除校验文件自身）的 SHA-256。

三套脚本依次使用同一个全新的版本目录。MyGo 的 `updates.github` 保留原仓库和公钥，`deltas` 为 0。MyGo 每次构建生成的临时校验文件不含清单。脚本末尾调用 `scripts/finalize-updates`，核验版本、原始地址、大小和包签名，只将新分架构清单的 GitHub 包 URL 换成对应的 dl 版本化 URL，保持签名、说明和其他字段原样。已经定稿的清单不再写入。每次按目录内已构建的平台重新汇总哈希，同名的 `install.sh` 必须逐字节一致。

只使用三平台全部构建成功后的最终 `SHA256SUMS`。检查它覆盖上列所有附件，包括六份最终清单和固定桥接清单。GitHub 草稿、CNB 和 stable 均使用相同字节，禁止上传时重写 URL、签名或重新打包。不得使用 MyGo 的 `-upload`。如校验失败，停止发布。

## 安装行为

更新窗口使用原生 `ui`，默认每天检查、由用户确认安装。用户在更新窗口勾选自动下载安装后，后续更新才会自动下载并于下次启动生效。安装完成时会保存播放历史。

App 必须已移出只读 DMG，并能写入所在目录。开发构建和没有写入权限的安装不会自动检查，手动检查会显示不可更新的原因。v0.2.0 及更早版本没有更新器，需手动安装一次新版本。v0.3.0 至 v0.9.7 的 macOS Universal 包会从最新 Release 读取这 2 KB 的 `update-darwin-universal.json` 并自动先升级到 `v0.9.8` 过渡桥梁版；重启进入 `v0.9.8` 后，macOS 应用内更新器按实际运行芯片动态请求 `update-darwin-arm64.json` 或 `update-darwin-amd64.json`（若单架构清单缺失则自动回退 `update-darwin-universal.json`，且不会降级），随后自动升级到最新单架构轻量包。因此只要不删除 `v0.9.8` Release 且后续版本持续随附这份 2 KB 桥接清单，老版本用户无论间隔多久都不会因 404 中断更新。

## CNB 镜像同步

CNB 仓库为 `https://cnb.cool/arixbit/xiaomu-releases`。GitHub 保留权威代码和正式 Release，CNB 保存同一批已验证文件的公开下载副本。CNB 桌面端 Release 使用 `desktop-vX.Y.Z` 标签，移动端 Release 使用 `mobile-vX.Y.Z` 标签。

### 桌面端发布清单

与 `xiaomu-website/README.md` 同步。官网仓库的 `tools` 命令只生成本地候选，联网验证、部署和发布需另行授权。保留各阶段完整快照，任何校验失败都停止推进。

1. **准备 GitHub 草稿。** 在干净提交上运行 `go test ./...` 和 `go vet ./...`，构建三平台全部目标并核对大小、签名与最终 `SHA256SUMS`。草稿共 25 份附件，包括 16 个包（12 个手动包与 6 个更新包共用两份 Linux 归档）、6 份分架构清单、原 Universal 桥接清单、`SHA256SUMS` 和 `install.sh`。保存 `github.json`（`draft: true`）与六份已验签的原始清单。
2. **验证全部 25 份 CNB 附件。** 将同字节副本上传至对应 `desktop-vX.Y.Z`。每份都用公开 HTTPS 直链匿名完整 GET，最终须返回 200，按实际字节核对大小和 SHA-256 与 GitHub 草稿一致。另发匿名 `Range: bytes=0-0`，核对 206、`Content-Range: bytes 0-0/<总字节数>` 和首字节。将全部实测结果保存为 `mirror.json`，禁止使用临时签名地址或记录令牌。
3. **用 `-stage` 预置并验证 16 条版本化路由。** GitHub 保持草稿。以当前生产目录完整副本为 `-previous`，差异仅允许新增 16 条同版本同名 CNB 包规则和绑定 25 份附件的摘要注释。保留历史路径、旧清单、当前 stable 文件和跳转，首次预置保留 v0.11.5 的七条清单跳转。两个域名共用同一份 `downloads/` 和 `_redirects`。将同一预置快照部署至 `https://dl.arixbit.me` 和 `https://xiaomu.arixbit.me` 后，**每个域名分别**匿名验证全部 16 条 302、最终文件大小、SHA-256、Range 206 和断点内容，复核两端旧 stable 均未动。任一域名尚未就绪都不公开 latest。
4. **公开同一份 GitHub 草稿为 latest。** 先在原发布 worktree 重跑上文的 `verify`，通过后再公开。公开后执行 `verify --require-tag` 并验证旧客户端从 GitHub 查清单、按清单从 dl 下载的链路，核对同版本备用包。以公开后的真实附件快照更新 `github.json`（`draft: false`），保留原 `mirror.json` 和六份原始清单。
5. **用 `-promote` 切换 stable。** 以实际已部署的预置目录为 `-previous`，复核镜像记录、签名和预置摘要。仅允许更新 `downloads.json`、六份分架构清单和对应 stable 规则。保留 Universal 规则。在获授权的预览环境验证两域清单字节一致、匿名跨域、缓存、升级、主域失效后的官网回退、GitHub 兜底与续传后，在两个域名上同步切换，再更新官网下载入口并记录每份 CNB 附件的 `download_count`。

保留 GitHub 全部历史 Release、标签、旧清单和附件，特别是 v0.11.5 及 v0.9.8 桥接资源。回退 stable 时两个域名一起恢复上次快照的 `desktop/stable/` 和对应跳转，保留所有版本化路由和摘要，确保已取得新清单的客户端仍能下载。移动端更新源独立迁移。
