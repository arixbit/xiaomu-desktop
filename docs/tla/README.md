# 小幕状态机与 TLA+ 验证

本清单将用户操作、后台任务完成、取消、超时和关闭视为状态转换。模型使用 Leslie Lamport 的 TLA+，由 TLC 对配置限定的状态空间做广度优先遍历。模型将文件系统、HTTP、播放器和原生 UI 回调抽象成事件。性质依赖各模型的状态上界、事件粒度和公平性假设，Go 回归测试用来核对实际入口的行为。[TLC 项目与命令行说明](https://github.com/tlaplus/tlaplus/blob/master/USE.md)

## 复跑

准备 Java 以及 TLA+ 官方发布的 `tla2tools.jar`。本次使用 v1.7.4 发布包，运行时显示 TLC 2.19。脚本逐个执行本目录的同名 `.tla` 和 `.cfg`，状态文件写入临时目录，遇到模型错误会退出。部分受限环境需允许运行时打开本机临时套接字。[TLA+ v1.7.4](https://github.com/tlaplus/tlaplus/releases/tag/v1.7.4)

```sh
scripts/check-tla.sh /path/to/tla2tools.jar
go test ./...
go vet ./...
```

如果 Java 不在默认路径，可以在命令前设置 `JAVA=/path/to/java`。

模型的 `Init` 定义初始状态，`Next` 枚举允许的转换。各 `.cfg` 指定有限上界和检查项。用 `WF_vars` 声明的弱公平意味着一个持续可执行的步骤最终会执行。配置关掉 TLC 默认死锁检查时，表示模型允许终态停止或空闲等待，涉及结束的约束仍通过显式的时序性质检查。

## 状态转换清单

下表以能跨调用观察到状态的流程为单位。网络或原生依赖内部的转换按边界列出。纯数据转换、格式解析和绘制通常没有跨调用状态，例如单份播放单解析、颜色选择和布局计算。

| 流程与入口 | 命令、回调和状态转换 | 模型 |
| --- | --- | --- |
| 应用生命周期、启动恢复与返回栈（`main.go`、`system_events.go`、`nav.go`、`browser.go`） | 启动、恢复记录、排队与处理外部打开、推入和弹出页面、隐藏、激活、退出、关闭资源 | [NavigationOwnership](NavigationOwnership.tla) 抽象启动路由、路由栈、站点与私人媒体页所有权 |
| 通用 UI 任务槽（`browser.go` 的 `runUntil`、`cancelJob`、`close`） | 开始、抢占、取消、截止、后台返回、界面队列提交或丢弃和清理 | [JobSlot](JobSlot.tla) 覆盖单槽最多三次指令，搜索与页面另查各自的状态 |
| 片源和内容页（`browser.go`、`source_profiles.go`、`source_store.go`、`sources.go`、`library.go`、`discovery.go`、`detail.go`） | 导入草稿、加载与缓存恢复、切源、刷新、取消、栏目切换、分页、详情成功或失败。后台结果按任务代次使用 | [NavigationOwnership](NavigationOwnership.tla) 覆盖刷新与页面所有权，[DiscoveryPagination](DiscoveryPagination.tla) 覆盖发现页缓存写入。配置数据、栏目分页和详情展示只盘点 |
| 搜索与建议（`library.go`、`search_suggest.go`、`private_search.go`） | 提交、替换、停止、跨站批次回传、私人源检索、选择结果。短词建议、历史字典与最终结果分开 | [SearchLifecycle](SearchLifecycle.tla) 覆盖任务归属、批次、结束与停止。建议和排序只盘点 |
| 媒体服务器与 NAS（`media_server.go`、`smb.go`、`internal/mediaserver`、`internal/smb`） | 填表、连接、取消、保存或写盘失败、移除。浏览状态包括库、目录、分页、文件搜索及连接关闭 | [LibraryConnection](LibraryConnection.tla)、[NavigationOwnership](NavigationOwnership.tla)、[RuntimeSMB](RuntimeSMB.tla) 覆盖对话框、浏览任务和 SMB 连接/文件生命周期 |
| 点播、外部打开与直播（`detail.go`、`system_events.go`、`live_ui.go`、`live_epg.go`、`main.go`） | 选择源或集、解析、直播列表恢复、选频道、回看、打开引擎。新选择使在途旧结果失效 | [PlaybackIntent](PlaybackIntent.tla) 覆盖播放意图及列表归属。EPG 缓存和时区只盘点 |
| 播放恢复、换线与自动连播（`playback_failover.go`、`playback_recovery.go`、`player_sources.go`、`auto_next.go`、`player_extra.go`、`player_ui.go`） | 线路失败、候选切换、等待首帧、登录后重试、线路耗尽。结尾动作包括续播、结束、片尾跳过、自动下一集、循环和睡眠 | [PlaybackRouteWalk](PlaybackRouteWalk.tla)、[PlaybackCompletion](PlaybackCompletion.tla) 覆盖换线预算与睡眠挡住自动下一集 |
| 播放附属任务与原生控制（`player_extra.go`、`danmaku.go`、`seek_preview.go`、`sniff.go`、`player_pointer.go`、`now_playing.go`、`playback_power.go`） | 弹幕和字幕的来源选择与加载，预览目标替换、缓存和释放，嗅探结果、取消与超时，以及手势、全屏/小窗、媒体键和播放防睡眠 | 只盘点，部分入口有 Go 测试 |
| 局部文件、封面和扩展服务（`poster.go`、`local_poster*.go`、`internal/localart`、`internal/tmdb`、`tools/poster-worker`） | 本地路径或在线标题匹配、候选、任务取消、缓存命中或失效、请求合并、限流退避 | 只盘点，Worker 有本地测试 |
| 网盘授权（`pan_auth.go`、`pan_ui.go`） | 打开隔离窗口、轮询、候选验证、失败后重试、取消或截止、换登录对象、退出账号、发布当前供应商结果 | [PanLogin](PanLogin.tla) 覆盖回调归属、登录释放、并行设置修改。凭据保存错误按现有语义在 UI 报告 |
| 用户记录与反馈（`history.go`、`continue_watching.go`、`favorites.go`、`follow_series.go`、`feedback.go`、`preferences.go`、`series_skip.go`） | 播放记录、续播、删除与撤销、追剧刷新及持久化、应用偏好、通知排队、确认到期和恢复 | [FollowingRefresh](FollowingRefresh.tla) 覆盖单个追剧条目的代次、已删除/新添加条目、前台刷新和发布条件。历史、反馈与偏好只盘点 |
| 片源测速和状态保存（`source_latency.go`、`latency_writer.go`、`source_health.go`） | 开始测速、取消、批次提交、健康标记过期与恢复。持久化可正常写入、失败时保留待写快照、关闭时刷盘 | [SiteHealthWriter](SiteHealthWriter.tla) 覆盖健康状态快照，测速写入器只盘点 |
| 应用更新（`updates.go`、MyGo updater） | 更新状态订阅、架构清单、404 通用回退、临时失败及退避、取消或截止、交给框架下载及安装 | [UpdateManifest](UpdateManifest.tla) 覆盖清单回退、重试及最终结果。安装、签名和系统重启依赖 MyGo |
| 配置拉取和脚本执行（`internal/config`、`internal/source`、`internal/drpy`、`internal/fongmi`） | 配置及多仓的加载、取消和关闭。脚本初始化、进入执行槽、等待、完成、返回异步结果和释放 | [RuntimeConfigRead](RuntimeConfigRead.tla) 覆盖同键共享请求、等待者和过期结果，[RuntimeScript](RuntimeScript.tla) 覆盖脚本执行槽、取消与观察者回收 |
| 站点扫描（`internal/library`、`internal/source/budget.go`） | 入队、工作槽与共享预算、执行、取消、回传、按结果类别更新缓存和冷却 | [LibraryScan](LibraryScan.tla) 覆盖预算、冷却证据、取消后退出 |
| 本地代理（`internal/proxy`） | 会话建立或关闭、数据请求、分片校验、首片失败回退、后续失败终止、链接快照刷新及请求合并 | [ProxyRange](ProxyRange.tla)、[ProxyRefresh](ProxyRefresh.tla) 覆盖分片提交和并发刷新。HTTP 协议及其底层调度仍靠 Go 回归 |
| 远端资源解析（`internal/resolve`、`internal/pan`、`internal/alist`、`internal/danmaku`、`internal/subtitle`、`internal/douban`、`internal/httpx`） | 网页解析和回退、分享令牌、文件列表和直链、弹幕/字幕提供方查询、HTTP 超时、响应读取和本机缓存 | 只盘点，网络响应和第三方接口作为边界 |
| 命令行、构建和发布（`cmd/xiaomu-probe`、`internal/probe`、`scripts/build-release*.sh`、`.github/workflows`） | 探针参数、配置、扫描和报告。构建流水线依次处理各架构的构建、签名、打包和发布 | 只盘点，本轮在本地验证 |

## 验证结果

TLC 2.19 使用单工作线程和指纹索引 0 跑完 18 个模型，共检查 **101,629 个不同状态**。每个模型的待探索队列均已清空，该数字是独立模型的状态数之和。

| 模型配置 | 生成状态 | 不同状态 |
| --- | ---: | ---: |
| [DiscoveryPagination](DiscoveryPagination.cfg) | 2,106 | 783 |
| [FollowingRefresh](FollowingRefresh.cfg) | 31,648 | 1,311 |
| [JobSlot](JobSlot.cfg) | 56,578 | 11,468 |
| [LibraryConnection](LibraryConnection.cfg) | 11,351 | 1,380 |
| [LibraryScan](LibraryScan.cfg) | 7,224 | 1,672 |
| [NavigationOwnership](NavigationOwnership.cfg) | 72,173 | 4,944 |
| [PanLogin](PanLogin.cfg) | 17,805 | 4,596 |
| [PlaybackCompletion](PlaybackCompletion.cfg) | 137,514 | 3,264 |
| [PlaybackIntent](PlaybackIntent.cfg) | 286,283 | 30,656 |
| [PlaybackRouteWalk](PlaybackRouteWalk.cfg) | 2,902 | 1,620 |
| [ProxyRange](ProxyRange.cfg) | 81 | 41 |
| [ProxyRefresh](ProxyRefresh.cfg) | 563 | 202 |
| [RuntimeConfigRead](RuntimeConfigRead.cfg) | 15,605 | 5,729 |
| [RuntimeSMB](RuntimeSMB.cfg) | 8,157 | 2,000 |
| [RuntimeScript](RuntimeScript.cfg) | 88,968 | 22,272 |
| [SearchLifecycle](SearchLifecycle.cfg) | 96,615 | 9,488 |
| [SiteHealthWriter](SiteHealthWriter.cfg) | 407 | 170 |
| [UpdateManifest](UpdateManifest.cfg) | 39 | 33 |

以下配置开关用来重放已确认的旧行为。修改临时副本的 `.cfg`，以同名 `.tla` 运行 TLC。正常配置已启用修复。

| 模型 | 反例开关 | 观察到的失败 |
| --- | --- | --- |
| PlaybackIntent | `ClaimLivePlayback = FALSE`、`GuardResume = FALSE` | 旧点播覆盖直播或回看，恢复频道与本次频道表错配 |
| PlaybackRouteWalk、PlaybackCompletion | `CarryResolveHops = FALSE`、`SuppressAfterSleep = FALSE` | 跨阶段重置换线计数，睡眠暂停后又跳到下一集 |
| NavigationOwnership | `LegacySiteRefresh = TRUE`、`LegacySharedSlot = TRUE`、`LegacyRestore = TRUE` | 站点会话丢失、媒体加载失去任务、启动恢复抢占导航 |
| LibraryConnection | `LegacyDismiss = TRUE`、`LegacyWrite = TRUE` | 关闭对话框后仍提交连接，写盘失败时内存与磁盘分叉 |
| DiscoveryPagination | `LegacyCache = TRUE` | 旧分页覆盖新榜单缓存 |
| PanLogin | `Repaired = FALSE` | 取消后的结果仍发布。临时移除 `CurrentLoginOnly` 可单独重放会话截止后未释放 |
| ProxyRange、ProxyRefresh、LibraryScan | `ValidateRanges = FALSE`、`CoalesceRefresh = FALSE`、`CacheOnlyAttempts = FALSE` | 拼入未经验证的字节、刷新同时有多名执行者、没访问的站点被冷却 |
| UpdateManifest、SiteHealthWriter | `Repaired = FALSE` | 通用清单失败被主清单 404 掩盖，写入失败后丢弃最新待保存快照 |

`go test ./...` 和 `go vet ./...` 均通过。新增 Go 回归使用本地夹具。macOS 另用临时生成的媒体验证了 VideoToolbox 解码、本地多轨 MKV、经过代理的 HEVC、HTTP-FLV 直播和真实帧的进度条预览。macOS arm64 和 amd64 应用构建通过。Windows x64 和 ARM64 均交叉编译了测试二进制，尚未在 Windows 上运行。

代理的刷新合并由代理层测试直接验证。当前普通播放入口未配置 `SessionConfig.Refresh`。

`go test -race ./internal/...` 与本次变更的定向竞态回归均通过。桌面竞态套件单次运行到最小窗口测试时达到 Go 默认的 10 分钟总时限。该测试和后续 9 个用例另行用 `-race` 补跑并通过。

## 如何读结果

每个模型都含具体的变量和动作。模型检查覆盖配置范围内的交错顺序，无法推导从未建模的输入或实现分支。跨模块组合、无上界消息队列、真实平台回调顺序、操作系统异常和服务端内部状态仍需要单独的模型、平台验收或实现级测试。下次给异步流程增加新入口时，应一并更新对应动作和覆盖该入口的回归测试。
