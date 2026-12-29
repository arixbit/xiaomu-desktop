# 桌面测试包与本地归档

在 macOS 开发机上，可用 `scripts/build-test.sh` 管理测试包。脚本需要 POSIX sh、Python 3 标准库、Git 和项目锁定的 Go/MyGo，无需外置磁盘。日常开发、直接打包和 Windows 原生开发仍可使用[原有工具链](development.md)。

## 生成测试包

按目标系统和架构选择一条命令。每次生成独立的 Build ID，默认按目标保留最近两次校验成功的构建。需要稍后安装或继续使用时，加 `--hold` 并保存返回的凭据。打包不会自动安装或发布。

```sh
sh scripts/build-test.sh darwin-arm64
sh scripts/build-test.sh darwin-amd64
sh scripts/build-test.sh windows-amd64
sh scripts/build-test.sh windows-arm64
sh scripts/build-test.sh linux-amd64
sh scripts/build-test.sh linux-arm64
```

macOS 产出 ad hoc 签名 App 和 DMG，需要 macOS、lipo、codesign、hdiutil。Windows 需要已有 makensis，缺失安装包即失败。Linux 提供 deb、rpm 与普通 tar.gz。MyGo 可能下载缺失的播放器运行库，GOPROXY 仅控制 Go 模块，离线时先确认依赖缓存和联网授权。测试子进程剔除更新私钥环境变量，禁止配置文件私钥、上传和公证，不制作签名更新附件。MyGo 生成的 install.sh、install.ps1 可能联网取正式版，禁止用来安装测试包。测试版沿用应用标识和内置更新逻辑，注意与日常用户数据、自动更新隔离。

## 测试最新 main

普通测试包和修复后的验证包使用当前工作区，包含本地编辑。明确要求“打最新 main 测试包”时，指定一个全新的 worktree 路径，按需添加 `--hold`。

```sh
python3 -B scripts/release.py test-main darwin-arm64 ../xiaomu-main-test
```

命令按[发布规范](releasing.md)检查 origin 的 GitHub 地址，实时读取 main，在独立 worktree 中检出对应提交并调用相同的测试脚本。检查返回的 commit、dirty 和 paths。原工作区不变。未配置外置盘时，包留在新 worktree 的 build/tests 中，各 worktree 分开轮换。使用和安装结束前保留该目录，后续管理命令在该 worktree 内执行。用完后先核实没有保留、安装或未备份文件，再按授权处理临时 worktree。

## 可选的外置盘

`scripts/build-test.sh` 读取仓库外的 `~/.config/xiaomu/build.env`。没有这个文件时，脚本使用 `mygo.json` 的 `out` 目录（当前为 `build/`）。如果其他项目已配置这个共享文件，本脚本也会使用它。启用时请将示例卷名替换为实际卷名。

```ini
XIAOMU_STORAGE_ROOT=/Volumes/ExampleDisk
XIAOMU_TEST_KEEP=2
```

UTF-8，每行一个字面赋值，可有空行和整行 # 注释。无 export、引号、变量替换或命令执行。卷路径必填，保留数为正整数，省略取 2。要求同名、真实挂载、可写的外置 APFS 卷。不创建挂载点。首次使用请先人工确认卷身份，首次通过检查的 UUID 存入本地 Git common dir 的 xiaomu-storage.uuid，关联 worktree 共用。全新克隆需重新确认。更换磁盘须停掉所有构建，人工核对新盘后移走该记录，重新绑定。检查失败即停止，不切换到本地。注意全局 Go 缓存也可能独立依赖挂载卷。

| 内容 | 已配置，相对卷根 | 无文件，相对仓库 |
| --- | --- | --- |
| 测试 | Builds/xiaomu-desktop/目标/ | build/tests/目标/ |
| 正式归档 | Releases/xiaomu-desktop/版本/目标/ | build/archives/版本/目标/ |
| 正式校验文件 | Releases/xiaomu-desktop/版本/SHA256SUMS | build/archives/版本/SHA256SUMS |

切换前先结束安装并处理仍需使用的保留。移走共享文件即可停用外置存储，历史文件留在原处，其他读取此文件的项目也会受影响。直接调用 MyGo 和正式构建脚本均不读取此配置。

## 使用一次构建

命令成功时 stdout 仅一行 JSON，日志走 stderr。索引提交后，若仅清理结果写回失败，仍返回本次产物和凭据。cleanup_pending 包含待核查的旧 Build ID，非空时用 --status 检查，勿重复打包代替核查。检查退出码，保存本次 id、target、paths（绝对路径）和 artifacts（文件名、相对路径、大小及 SHA-256）。每个 ID 目录有 build-info.json、MyGo 校验文件与目标子目录。不要扫描文件或解析 latest 来选择安装包。

每次 `--hold` 构建或用准确 ID 执行 `--pin` 都会新增一份独立保留。返回的 `hold_token` 只展示一次，索引只保存摘要。每位使用者应单独领取和保管凭据，禁止共享、打印或写入项目和日志。以下示例在关闭 shell 跟踪的独立会话中运行。

```sh
set +x
RESULT=$(sh scripts/build-test.sh darwin-arm64 --hold) || exit 1
# 若为已有构建增加一份独立保留，改用以下命令获取 RESULT
# RESULT=$(sh scripts/build-test.sh darwin-arm64 --pin "$ID") || exit 1
ID=$(printf '%s' "$RESULT" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])') || exit 1
TOKEN=$(printf '%s' "$RESULT" | python3 -c 'import json,sys; print(json.load(sys.stdin)["hold_token"])') || exit 1
unset RESULT
# 以下两条仅在明确授权本机安装时执行，手动安装位于二者之间
BOOKING=$(printf '%s\n' "$TOKEN" | sh scripts/build-test.sh darwin-arm64 --begin-install "$ID") || exit 1
SESSION=$(printf '%s' "$BOOKING" | python3 -c 'import json,sys; print(json.load(sys.stdin)["session"])') || exit 1
printf '%s\n' "$BOOKING"
# 核对 reserved-manual 和 paths，手动安装。确认安装进程退出后才执行下一条
printf '%s\n' "$TOKEN" | sh scripts/build-test.sh darwin-arm64 --end-install "$ID" --session "$SESSION" || exit 1
# 本使用者不再需要时解除自己的保留，检查 released 和 held
printf '%s\n' "$TOKEN" | sh scripts/build-test.sh darwin-arm64 --unpin "$ID" || exit 1
# 确认 released=true 后
unset TOKEN
```

三个凭据命令只从标准输入读取一行，禁止用命令行参数传递。--unpin 仅移除匹配的保留。同一令牌再次解除或错误令牌返回 released=false，不影响别人。构建已清理时会拒绝操作。held 表示是否仍有任何保留。安装期间不得解除安装者的保留，其他使用者可以独立解除自己的保留。安装结束不会自动解除保留。每次开始安装都产生新的 session，结束时须匹配本次会话和保留凭据。不要在迟到的结束请求中改用后来查询到的新会话 ID。

本机安装前核对系统、架构和物理设备，使用 --begin-install 校验本次内容并取得 reserved-manual 和准确路径。它只支持匹配的 POSIX 主机，Git common dir 的 xiaomu-install.json 独占本机，主机记录和目标索引均绑定安装者的凭据摘要及本轮会话 ID。安装失败时保留测试包和脱敏错误。独立克隆、Windows 或异机安装须由目标机操作者确认设备和独占操作，不能确认则停止。本项目无自动安装命令。仅用返回的 DMG 手动复制 App、运行对应 Windows setup 或使用匹配发行版的本地包。不要擅自覆盖已有应用、卸载、清数据或改签名。

## 并发、保留和恢复

MyGo v0.11.1 用 -o 直接写入目标目录下唯一 .pending-ID。测试与正式打包按 worktree 使用文件锁，保护 MyGo 在源码目录中临时写入和清扫的 syso。不要在同一 worktree 并行执行绕过锁的裸 MyGo 命令或修改源码。正式版本目录只交给一个发布者。不同 worktree 可并行，目标目录的 .index.lock 串行提交和保留变更。锁等候上限 30 分钟，内核在最后的持有进程退出后释放，超时检查进程，不删锁文件。

取得索引锁后，脚本在登记前再次核对构建目录身份和完整快照（含文件 SHA-256）。复核失败时不更新索引、不清理旧包，已改名的目录可在 `--status` 的 `unindexed` 中查到。索引写入和清理都绑定同一目标目录。若目标目录、上级路径或锁被替换，立即停止。此时不要安装或直接重试，先停掉相关进程，核实并恢复原目录，再查原索引和隔离区。

按校验成功提交顺序原子替换 index.json，保留最近 N 次以及所有仍有保留的构建。清理任务不占 latest、previous 或保留名额。过期目录先核对原快照，再在同卷原子移入专用的 .cleanup-随机值/tree，复核根身份和完整快照。清理期间验证目录仍连接在隔离区内。逐文件移到隔离区的随机名称、核对实际移入对象后再删除，不在原公开路径执行删除。隔离目录仅供脚本访问，使用 0700 权限。它无法隔离同一系统账户下主动篡改隔离区的进程。仅精确名为 .DS_Store、同卷、单硬链接的普通文件可随 Finder 改变，不计入内容快照，清理时仍逐项核查。未知文件、其他隐藏文件、链接、特殊文件和目录替换会阻止清理。MyGo 或资源升级导致产物变化时，先审查新文件再同步 scripts/local_build.py 的 check_layout 白名单。

```sh
sh scripts/build-test.sh darwin-arm64 --status
# 仅在核实原因并确认授权后，对单个已登记的清理任务重试
sh scripts/build-test.sh darwin-arm64 --retry-cleanup "$ID"
```

- --status 列出成功记录、hold_count（独立凭据数）、legacy（旧版额外保留）、installing、session、原目录是否存在及清理状态。quarantine 给出清理预留目录名，quarantines 列出实际存在的隔离区名称。原目录不存在时仍须核查隔离区。pending 是可能在建、失败或中断的 .pending-ID 名称，unindexed 包括提交中断或旧版遗留的无索引 ID。列出名称不证明归属或任务已退出。它们不能用重试命令删除。
- 清理前先登记 queued，失败记 blocked，成功后才移除记录。后续构建不会自动重试。确认任务停止、核查准确路径、build-info.json 与 SHA256SUMS。用户确认后将误放的文件移到安全位置，再按 ID 重试。重试重新核对原快照与归属，完整隔离树可继续清理。原目录和登记隔离区均不存在时只结清记录。若有孤立文件、部分删除或隔离树身份不符，停止重试并保留现场。禁止按前缀批删。
- 升级前先结束旧安装并停掉旧脚本，所有关联 worktree 应使用新版。v1 和 v2 索引首次写入时升级到 v3，旧脚本不能读取新版索引。v1 的 held=true 转为独立的 legacy 保护，普通 --unpin 不能清除。缺少原始根目录 inode 的旧记录显示 identity_recorded=false，即使重新 --pin 也不自动补录，不参与滚动删除或清理重试。请重新构建再安装，旧目录由用户确认归属后单独处理。

### 安装异常恢复

先锁主机，再锁目标。开始时先写主机预约，再写目标索引。索引写入失败且确认未提交时尝试回滚预约。结束时先清索引状态，再解除主机预约。只要任一记录仍匹配，`--status` 就显示 `installing=true` 并保护对应保留，其他持有者仍可解除自己的保留。不会自动超时释放。

1. 保留原凭据，使用原工作区和存储配置执行 `sh scripts/build-test.sh darwin-arm64 --status`，按实际目标替换架构。核对目标、Build ID 和本轮会话。若开始失败且回滚成功，`host_install` 为空、该构建的 `installing=false`，无需结束会话，可修复写入问题后重新预约。
2. 若回滚或结束时删除预约失败，可能出现 `host_install.matched=false`。确认仅剩本轮主机预约，且安装从未启动或进程已退出。只有原持有者可用原凭据、Build ID 和本轮 session 重试下方命令。开始失败未收到会话 ID 时，须确认 `host_install.session` 确属本次失败预约，不能用后来新建的会话替代。
3. 再查状态，确认原占用已解除，再按需解除自己的保留或预约新构建。若仅剩目标记录、缺少会话或不能确认归属，保留现场并人工核查。禁止删除锁、清空索引或凭时间推断占用已失效。

```sh
set +x
printf '%s\n' "$TOKEN" | sh scripts/build-test.sh darwin-arm64 --end-install "$ID" --session "$SESSION"
```

凭据丢失、旧版保留或旧安装占用需人工恢复。停掉所有相关 worktree 和克隆的构建及安装，确认所有使用者结束，备份索引和安装记录。仅由用户明确授权后离线核对目标、ID、安装记录与持有摘要，解除对应占用或旧版标志，保留其他摘要并按剩余保留重新计算 held。无法区分持有者时保持保护。

## 正式归档与缓存

正式构建遵循[发布维护说明](releasing.md)。归档仅复制已经验证的完整发布产物，不触发构建、上传或发布。

```sh
sh scripts/build-test.sh --archive build/releases/vX.Y.Z
```

新版本须在 **原发布 worktree** 中于版本 PR 合并后执行。命令会访问 GitHub，复用 `release.py verify` 核对权威 main、发布提交、标签（若已存在）、Git 私有记录和 `release-info.json`。在发布锁内复制并比对全部附件和来源记录，任一缺失或不匹配都停止。若已发布，还需按发布规范执行 `verify --require-tag`。

仅当维护者已人工确认无来源记录的历史包时，使用 `sh scripts/build-test.sh --archive-legacy 0.11.9 <历史目录>`，明确填写历史版本号和目录。兼容范围截至 0.11.9，仍须满足六目标附件规范、最终 SHA256SUMS 和固定桥接文件校验。两种归档都要求 Linux 的两份 install.sh 一致，不重新签名、改写清单、覆盖同版本或清理历史。GitHub 仍是权威源。

MyGo 的 `-o` 同时指定平台暂存和 DMG 工作目录。脚本保留现有的 `GOCACHE`、`.mygo/dev` 和系统临时目录设置，不迁移 SDK、模块缓存、证书或历史构建。

## 本地常规检查

在 macOS 上可运行 `sh scripts/check-local.sh`，一次完成打包回归、Go 测试、vet 和竞态检查。只复测打包与发布保护时可运行 `python3 -B -m unittest discover -s scripts -p 'test_*.py'`。打包回归使用临时 Git 仓库、模拟安装和隔离构建目录。
