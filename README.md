<p align="center">
  <img src="xiaomu-icon/png/xiaomu-icon-light-1024.png" width="120" alt="小幕图标">
</p>

<h1 align="center">小幕 Xiaomu</h1>

<p align="center">
  一个入口，聚合你的所有片源。
</p>

<p align="center">
  小幕是一款免费、开源的原生桌面播放器，支持 macOS、Windows 和 Linux。无需导入片源，即可播放本地视频，连接自己的 Emby / Jellyfin 媒体库，或访问 SMB、OpenList 和 WebDAV 服务器。导入自备的 TVBox 配置和 IPTV 列表后，还可以跨站搜索、选集播放，播放中随时换源。小幕不内置片源或默认配置，所有片源均由用户自行提供。
</p>

<p align="center">
  <strong>📱 小幕移动版 · Xiaomu Mobile</strong><br>
  小幕移动版专为触屏设计，在 Android 和 iOS 上都能跨站搜索、选集续播、看弹幕和 IPTV 直播。<br>
  Designed for touchscreens, Xiaomu Mobile lets you search across sources, choose episodes, resume playback, view danmaku, and stream live IPTV on Android and iOS.
</p>

<p align="center">
  <a href="https://github.com/arixbit/xiaomu-mobile">移动版仓库 · Mobile Repository</a> ·
  <a href="https://ai.arixbit.me/xiaomu/#android">下载 Android 版 · Download for Android</a> ·
  <a href="https://ai.arixbit.me/xiaomu/#ios">下载 iOS 版 · Download for iOS</a>
</p>

<p align="center">
  <a href="https://github.com/arixbit/xiaomu-desktop/releases/latest"><img src="https://img.shields.io/github/v/release/arixbit/xiaomu-desktop" alt="最新版本"></a>
  <img src="https://img.shields.io/badge/macOS-13%2B-000000?logo=apple&amp;logoColor=white" alt="macOS 13+">
  <img src="https://img.shields.io/badge/Windows-10%2F11-0078D6?logo=data%3Aimage%2Fsvg%2Bxml%3Bbase64%2CPHN2ZyB4bWxucz0naHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmcnIHZpZXdCb3g9JzAgMCAyNCAyNCc%2BPHBhdGggZmlsbD0nd2hpdGUnIGQ9J00zIDUuNiAxMC42IDQuNXY3SDN6TTEyLjEgNC4zIDIxIDN2OC41aC04Ljl6TTMgMTNoNy42djdMMyAxOC45ek0xMi4xIDEzSDIxdjguNWwtOC45LTEuM3onLz48L3N2Zz4%3D" alt="Windows 10/11">
  <img src="https://img.shields.io/badge/Linux-supported-FCC624?logo=linux&amp;logoColor=black" alt="Linux">
  <a href="https://github.com/arixbit/xiaomu-desktop/actions/workflows/ci.yml"><img src="https://github.com/arixbit/xiaomu-desktop/actions/workflows/ci.yml/badge.svg" alt="CI 状态"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/arixbit/xiaomu-desktop" alt="开源协议"></a>
  <a href="https://github.com/arixbit/xiaomu-desktop/stargazers"><img src="https://img.shields.io/github/stars/arixbit/xiaomu-desktop" alt="GitHub Star"></a>
  <a href="https://github.com/arixbit/xiaomu-desktop/releases"><img src="https://img.shields.io/github/downloads/arixbit/xiaomu-desktop/total" alt="总下载量"></a>
  <a href="https://awesomemygo.dev/apps/xiaomu-desktop"><img src="https://awesomemygo.dev/badge.svg" alt="Listed on Awesome MyGo" height="20"></a>
</p>

<p align="center">
  <a href="docs/screenshots/1.webp?raw=true"><img src="docs/screenshots/1.webp" alt="首页，展示继续观看、追剧更新和热门榜单" width="100%"></a>
</p>

## 功能

- **本地视频**　双击、拖入或 `⌘O` 打开，MKV、MP4、MOV 等全格式硬解，自动匹配字幕和弹幕，同目录自动连播。
- **私人媒体库**　直连你自己的 Emby / Jellyfin 服务器，浏览海报目录与原文件直播，支持弹幕、剧集连播与账号隔离续播。
- **跨站搜索**　`⌘K` 输入片名，多来源同名影片合并显示，失效站点自动过滤。
- **豆瓣影视分类**　首页「全部分类」进入电影、电视剧、综艺、动漫和纪录片筛选页，可按地区、年份、题材或综艺形态浏览。
- **播放中换源**　不退出播放页切换线路，同集自动续上进度。
- **弹幕**　`D` 键开关，60fps 渲染，本地视频和 Emby / Jellyfin 影片都能自动匹配。
- **字幕与音轨**　多音轨切换、外挂字幕、偏移与在线匹配。
- **网盘与远程存储**　支持视频直链和网盘分享链接，也可通过 AList、OpenList、WebDAV 和 SMB 浏览并播放远程视频。
- **IPTV 直播**　M3U/TXT 频道表，节目单、收藏、回看。
- **追剧提醒**　新集系统通知，片头片尾跳过按剧设置。

**快速上手**　在首页打开本地视频，或在「片源管理 → 媒体库」添加 Emby / Jellyfin、SMB、OpenList 或 WebDAV 服务器。导入自备片源后，也可在顶部搜索框里一起查找片源和私人媒体库里的影片。

## 下载与安装

v0.11.6 优先加载首页可见的海报，改进了选集和播放控制，新增基础 CatVodOpen 支持及在线更新备用下载地址。macOS、Windows 和 Linux 均提供 `x64` 与 `ARM64` 安装包。下载页附有 `SHA256SUMS` 校验文件。

[最新版下载](https://github.com/arixbit/xiaomu-desktop/releases/latest) · [官网备用下载](https://xiaomu.arixbit.me/#install) · [v0.11.6 版本说明](docs/releases/v0.11.6.md)

### macOS

1. Apple Silicon（M 系列）下载 `xiaomu-0.11.6-arm64.dmg` 或 `xiaomu-0.11.6-macos-arm64.zip`，Intel 下载 `xiaomu-0.11.6-amd64.dmg` 或 `xiaomu-0.11.6-macos-amd64.zip`。打开 DMG 或解压 ZIP 后，将 `Xiaomu.app` 移到“应用程序”。
2. 本版使用本地签名，尚无 Developer ID 签名及 Apple 公证。首次打开如被系统拦截，请在确认下载来源后，到“系统设置 → 隐私与安全性”选择“仍要打开”。也可以在终端执行 `xattr -d com.apple.quarantine /Applications/Xiaomu.app` 去掉隔离标记，之后双击即可打开；这会跳过 Gatekeeper 的首次检查，只在你信任下载来源时使用。

### Windows

在 GitHub Releases 按架构下载 `xiaomu-setup-0.11.6-amd64.exe`（Windows x64）或 `xiaomu-setup-0.11.6-arm64.exe`（Windows ARM64），均内置对应架构的 `mpv-2.dll`。按提示安装到当前用户目录，无需管理员权限。安装包未做 Authenticode 签名，首次打开时 SmartScreen 可能提示未知发布者。

### Linux

提供 `x64` 与 `ARM64` 的 `.deb`（Debian / Ubuntu）、`.rpm`（Fedora 等）安装包，以及免安装的 `tar.gz`。也可以用一键脚本安装到当前用户目录，无需 root：

```sh
curl -fsSL https://github.com/arixbit/xiaomu-desktop/releases/latest/download/install.sh | sh
```

打开小幕即可播放本地视频。需要使用自备片源时，可在「片源管理」导入配置，或在「直播」页导入自己的频道列表。

### 移动版 · Mobile

小幕移动版沿用桌面版的片源解析、播放代理和弹幕核心，并针对手机和平板优化了触控操作和播放体验。

Xiaomu Mobile shares the desktop app’s source parsing, playback proxy, and danmaku engine, with an interface designed for phones and tablets.

| 平台 · Platform | 安装方式 · Installation | 下载 · Download |
|---|---|---|
| Android | 直接安装 APK · Install the APK directly | [Android APK](https://ai.arixbit.me/xiaomu/#android) |
| iOS | 需自行签名安装 · Self-signing required | [iOS IPA](https://ai.arixbit.me/xiaomu/#ios) |

移动版独立维护和发布，更多功能及使用说明请访问 [xiaomu-mobile](https://github.com/arixbit/xiaomu-mobile)。

Xiaomu Mobile is maintained and released independently. Visit [xiaomu-mobile](https://github.com/arixbit/xiaomu-mobile) for features and documentation.

## 界面预览

| 直播 | 弹幕播放 |
|---|---|
| [![直播页，按分组浏览频道](docs/screenshots/2.webp)](docs/screenshots/2.webp?raw=true) | [![弹幕播放，展示滚动弹幕和进度条高能密度曲线](docs/screenshots/4.webp)](docs/screenshots/4.webp?raw=true) |

| 影片详情 | 本地视频 |
|---|---|
| [![影片详情页，展示影片简介、片源和分集](docs/screenshots/3.webp)](docs/screenshots/3.webp?raw=true) | [![本地视频播放，右侧展开同目录文件列表](docs/screenshots/9.webp)](docs/screenshots/9.webp?raw=true) |

点击截图查看原图。截图涵盖点播、直播和本地播放，播放内容来自用户自备的片源或本地文件。

<details>
<summary>更多界面截图（5 张）</summary>

| 播放器 | 选集与跳过 |
|---|---|
| [![播放器基础界面，底部显示进度条和播放控件](docs/screenshots/6.webp)](docs/screenshots/6.webp?raw=true) | [![点播播放页，右侧显示选集和片头片尾跳过设置](docs/screenshots/8.webp)](docs/screenshots/8.webp?raw=true) |

| 播放历史 | 追剧 |
|---|---|
| [![播放历史，按日期展示观看记录和续播进度](docs/screenshots/11.webp)](docs/screenshots/11.webp?raw=true) | [![追剧页，展示收藏剧集和更新状态](docs/screenshots/12.webp)](docs/screenshots/12.webp?raw=true) |

<table>
  <tr>
    <th width="50%">进度预览</th>
    <th width="50%"></th>
  </tr>
  <tr>
    <td><a href="docs/screenshots/10.webp?raw=true"><img src="docs/screenshots/10.webp" alt="本地视频播放，悬停进度条查看画面预览"></a></td>
    <td></td>
  </tr>
</table>

</details>

## 常见问题

**macOS 第一次打开被拦截？** 本版是本地签名，没有 Apple 公证。去「系统设置 → 隐私与安全性」点「仍要打开」，或在终端执行 `xattr -d com.apple.quarantine /Applications/Xiaomu.app`。

**Windows 提示未知发布者？** 安装包没做 Authenticode 签名，SmartScreen 里点「更多信息 → 仍要运行」即可。

**导入配置后搜不到东西？** 先确认配置地址能打开、里面有站点。失效站点会被自动过滤，换一条线路或换个配置再试。小幕不内置片源，配置需要自己准备。

**弹幕不显示？** 按 `D` 键或点播放页的「弹幕」开关。本地视频会自动匹配，匹配不到可以手动搜片名。

**播放卡住或黑屏？** 在播放页打开「换源与选集」，换一条线路或换个来源，同集会自动续上进度。

**怎么更新？** 在应用内点击更新提示即可。从 v0.11.5 升级时，首次检查更新仍需连接 GitHub。若检查或下载失败，可到[小幕官网](https://xiaomu.arixbit.me/#install)手动下载安装。使用 v0.3.0–v0.9.7 的 macOS Universal 用户可先升级到 v0.9.8，重启后再更新到本版。

**我的数据存在哪？** 配置、历史、追剧都只存在本机，不上传任何服务器。

## 参与开发

欢迎通过 Issue 和 PR 参与。开发环境、提交前检查和代码约定见 [CONTRIBUTING.md](CONTRIBUTING.md)，构建、探针和真机测试见[开发手册](docs/development.md)，版本改动见[版本说明](docs/releases)。

## 致谢

- [MyGo](https://github.com/egoist/mygo) 与 Egoist：小幕的界面与构建基础。
- [mygo-player](https://github.com/arixbit/mygo-player)：播放后端，提供全格式硬解（libmpv，零 cgo）。

感谢每一位给小幕出过力的人：

- [@smapie](https://github.com/smapie)：报告 Windows 最大化后迷你小窗错乱、追剧进度条百分比错误，并建议片源管理支持多套备用片源——三项均已在 v0.10.4 修复/实现。
- [@juejijianghuaa](https://github.com/juejijianghuaa)：建议支持猫影视 CatVodOpen 配置，v0.11.6 新增基础支持。[Issue #96](https://github.com/arixbit/xiaomu-desktop/issues/96)
- [@soyi](https://github.com/soyi)：建议在 macOS 上按 `⌘W` 关闭主窗口后保留小幕，点击 Dock 图标即可恢复窗口。这项改动已在 v0.11.1 实现。[Issue #101](https://github.com/arixbit/xiaomu-desktop/issues/101)
- [@sunnynie](https://github.com/sunnynie)：提出首页影视细分类需求，已在 v0.11.5 实现「全部分类」筛选页。[Issue #122](https://github.com/arixbit/xiaomu-desktop/issues/122)
- [@rockygao](https://github.com/rockygao)：贡献本地视频封面缓存时间修复，已合入 v0.11.5。[PR #130](https://github.com/arixbit/xiaomu-desktop/pull/130)
- [@cytown](https://github.com/cytown)：报告打开百度网盘分享链接时可能闪退的问题，已在 v0.11.5 修复。[Issue #127](https://github.com/arixbit/xiaomu-desktop/issues/127)
- [@rayhashcell](https://github.com/rayhashcell)：优化首页海报加载和列表自动补充。另在 [PR #134](https://github.com/arixbit/xiaomu-desktop/pull/134) 中为 README 补充 Android 和 iOS 下载入口及中英文安装说明。

以后提交代码、提出好方案、报告 bug 的朋友，都会记在这里。

## 详细功能说明

<details>
<summary>展开查看详细功能说明</summary>

观看与追剧：

- **继续观看**：首页最上方显示最近 6 部的海报、分集和进度，点击直接续播。“从这里移除”仅隐藏首页入口，保留播放历史；再次播放后恢复。
- **追剧**：原收藏自动保留，显示观看进度、最新分集和新集标记；启动或点击“刷新追剧”检查用户已导入的来源，可直接继续观看或看下一集。更新失败保留上次结果，移除配置不会删除追剧。
- **本剧跳过**：播放页的“跳过”页签可设置片头、片尾秒数，按剧保存在本机，后续分集沿用，也可随时关闭。片尾在开启自动下一集且存在下一集时生效。
- **来源记忆**：同剧优先上次实际播放成功的来源和线路，并记录起播等待与播放失败。解析成功不算实播成功；续播严格匹配同一集，播放中仍由用户手动换源。
- **点播恢复**：解析失败，或连续 30 秒没有画面／缓冲没有进度时，提供重试、换线路及可用的换来源入口。超时会暂停当前视频，手动选择后重新解析；保留对应分集与续播位置。
- **播放偏好**：音量、点播播速、自动下一集开关保存在本机，重启与切集后恢复。直播使用正常速度。
- **弹幕**：点击播放页“弹幕”或按 `D` 键即可开关，片源未提供弹幕时自动使用[开源项目的公共弹幕服务](docs/danmaku.md)，无需填写地址或密钥。切集和换源时跟随当前分集重新匹配；也可直接修改片名和集数搜索并手动选择，集数留空可查看全部分集。支持滚动、顶部、底部弹幕，60fps 滚动与四向描边，可调字号、不透明度、滚动速度、显示区域高度、密度（稀疏/适中/密集）与当前分集时间偏移；支持按类型屏蔽（顶部/底部/彩色）、合并短时刷屏、防挡底部字幕、关键词屏蔽及进度条高能密度曲线。滚动速度可设为 `0.25×–1.5×`，默认 `0.5×` 并按画面宽度保持阅读速度一致；显示区域可设为画面上方 `25%–100%`，默认上半屏，偏好保存在本机。暂停、拖动进度和倍速播放时同步，全屏隐藏控件后继续显示。默认关闭，开启后公共服务会收到搜索片名与集数。“服务设置（可选）”可改用自己的弹弹play兼容服务；偏好仅保存在本机。
- **播放防睡眠**：视频播放期间阻止系统因闲置而熄屏或睡眠；暂停、结束、播放失败或离开播放器后恢复正常睡眠，不修改系统电源设置。

现有功能：

- 配置加载：仓库（`urls` 线路列表）或单份配置；带注释和尾逗号的 JSON；JPEG/PNG 里的 `前缀**base64`；HTTP 失败时改走 HTTPS；把 `api`、`ext`、`spider` 的相对路径解析成绝对地址。jar 只解析，不下载、不执行。
- 站点分类：type 0 XML CMS、type 1 JSON CMS、type 3 的 drpy2（`.js`）、FongMi class 与基础 CatVodOpen（`__jsEvalReturn`）、`csp_XBPQ` 文本规则（原生解释）、其他 `csp_` jar（未适配）、`.py`（不支持）。
- drpy2 宿主：QuickJS（`modernc.org/quickjs`，无 cgo）。按 ES 模块加载引擎和 `ext` 规则，并能加载 `assets://js/lib/` 下的 cheerio、crypto-js、jsencrypt、gbk、模板.js。宿主提供 `req`、`joinUrl`、`local.get/set/delete`，以及用 Go 实现的 `pdfh` / `pdfa` / `pd`。
- `xiaomu-probe`：给定配置地址和可选线路名，对前 N 个站点跑 首页 → 分类 → 详情 → 播放，打印通过/失败和耗时。
- 原生片库窗口：导入后自动汇集仓库内各条线路的首页推荐与最近更新；在顶部搜索框输入片名即可跨站搜索，结果陆续显示，同名影片合并为一项并标出来源数；点击海报进入详情页，选择来源和分集播放。搜索优先展示片名精确匹配，支持加载更多结果。单站分类浏览在“片源管理”页。已导入的配置地址和本地脚本目录只保存在本机，重启后恢复。支持 drpy2、type 0/1 CMS、基础 FongMi class、基础 CatVodOpen 和通用 XBPQ；专用 Android jar 自动跳过。后台请求限制并发、逐站超时，并可停止。
- 豆瓣热播：首页提供“实时热门／热门电影／热门剧集／热门综艺／热门动漫／热门短剧／热门纪录片／Top 250／最近更新”。点击「全部分类」可进入电影、电视剧、综艺、动漫和纪录片筛选页，按地区、年份、题材或综艺形态组合筛选，并支持分页加载与本地缓存。豆瓣提供片名、海报、评分、更新集数与 Top 250 名次，点击海报即在用户导入的片库中搜索；榜单和分类页都不提供播放地址。各榜单分别缓存在本机，6 小时内复用，支持下滑触底自动加载下一页与手动刷新；更新失败时保留上次的列表。海报请求会携带豆瓣所需的 Referer 和 User-Agent。
- 打开链接：侧边栏底部“打开链接”可粘贴视频直链或夸克 / UC / 阿里云盘 / 百度网盘分享链接，支持可选 Referer 和 User-Agent。HTTP(S) 媒体请求头经本机 `127.0.0.1` 代理注入并由 `mygo-player`（`libmpv`）播放（无 `libmpv` 环境回退 MyGo `ui.Video`）。
- 网页取流：识别 CMS 分享页、HTML5 播放器、MacCMS 播放配置与 iframe，支持配置中的 type 0 网页解析和 type 1 JSON 解析。动态网页使用临时 WKWebView 会话，采集媒体请求和所需 UA / Referer / Cookie，不向页面开放 Go 方法。
- 独立播放页：原生视频画面、Glass 控件、进度、播放速度、音量与静音、全屏、音轨与内外挂字幕切换、线路与选集，以及可关闭的播完自动下一集。进度条右侧显示当前解码画面的实际分辨率，全屏时随播放控件隐藏和恢复。
  打开“换源与选集”可查看当前来源、线路和分集。有多个已知来源时，点来源名称即可切换。新来源有同一集时会接着原进度播放，找不到对应集时可以手动选择。
  播放快捷键：空格暂停／继续，左右方向键快退／快进 10 秒（长按右方向键 2× 临时倍速），上下方向键调音量，`M` 键静音，`F` 键全屏，`P` 键置顶，`T` 键迷你小窗，`D` 键开关弹幕，`[` / `]` 调整字幕偏移，`R` 键旋转，`L` 键单集循环，`S` 键截图，`I` 键播放信息，Esc 退出全屏。全屏控件隐藏时同样有效；输入框、弹窗及正在用键盘操作的控件优先处理按键，实时直播和时长未知的视频不快进。
  鼠标操作：单击视频画面暂停／继续，双击进入／退出全屏，双击不会改变播放状态；窗口模式下可从播放页空白处、视频黑边、顶部片名栏或迷你小窗顶部拖动条拖动窗口。
- 本地视频闭环：支持通过文件关联双击、拖拽或 `⌘O` / `Ctrl+O` 直接打开常见视频容器（`mp4`、`mkv`、`mov`、`m4v`、`m3u8`、`webm`、`flv`、`ts`、`m2ts`、`avi`、`wmv`、`mpg`、`mpeg`、`rmvb`、`3gp`、`ogv`），自动发现同名字幕、匹配弹幕、记录本机播放历史与首页“继续观看”续播进度，并自动按自然序号扫描同目录视频实现“目录列表”选集与播完自动连播。
- 系统集成：双击本地全格式视频文件用小幕打开播放；`xiaomu://play?url=...` 打开播放地址，`xiaomu://search?wd=...` 打开应用并搜索片名；追剧发现新集时发系统通知，点击打开该剧详情；播放时系统“正在播放”显示片名和分集，媒体键可播放／暂停、切上一集／下一集（本地多集或直播切频道）。
- IPTV 直播：M3U/M3U8 频道列表、TXT 分组列表、TVBox `lives` 内嵌频道或外部列表；支持台标渲染、频道收藏置顶、上次观看快捷恢复、XMLTV / DIYP 节目单展示与 `append`/`shift`/`flussonic` 回看播放，支持频道搜索、分组、上一/下一频道和备用线路自动切换。HTTP/HTTPS（含 HLS 与 HTTP-FLV）请求头经本地代理传递，`libmpv` 后端下亦直接支持 `rtsp://` 与 `rtmp://` 并原生传递请求头；HLS 分片不会被当成频道。

上游 drpy2 引擎在运行时从你的配置地址加载。`assets://js/lib/` 依赖优先读取 `-assets` 指定的本地文件，否则从所选引擎所在目录加载同名依赖；加载失败会明确报错。仓库里的小型占位模块仅由离线测试显式使用，不再嵌入应用或作为运行时后备。上游库（drpy2 为 LGPL-3.0，cheerio、crypto-js、jsencrypt 等另有各自许可证）不随本仓库分发。

FongMi class 目前覆盖基础文本/JSON 请求与常见分类、详情、播放方法。依赖 Android 宿主、二进制响应或额外加密函数的脚本会显示缺失能力；这些站点仍需单独适配。

</details>

## 许可证

Copyright (c) 2026 arixbit。除另有声明的第三方材料外，小幕采用 [MIT 许可证](LICENSE)。

第三方依赖与单独标明许可证的材料继续遵循各自许可证。本次变更不撤销此前已按 CC BY-NC-SA 4.0（及更早的 MIT）许可证授予的权利。

## 免责声明

小幕只是播放器。它不提供、不收录、不分发任何影视内容。配置和规则由使用者自己提供，使用后果也由使用者自己承担。

## Star History

<a href="https://star-history.com/#arixbit/xiaomu-desktop&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arixbit/xiaomu-desktop&amp;type=Date&amp;theme=dark">
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=arixbit/xiaomu-desktop&amp;type=Date">
    <img alt="小幕 GitHub Star 增长历史" src="https://api.star-history.com/svg?repos=arixbit/xiaomu-desktop&amp;type=Date">
  </picture>
</a>
