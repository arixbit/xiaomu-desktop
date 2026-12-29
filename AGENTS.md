# 给编码助手

小幕（Xiaomu）是原生桌面、TVBox 风格的多源影视播放器外壳（macOS 13+ 与 Windows 10/11 x64/ARM64）。它只提供工具：绝不内置影视片源、默认影视配置或任何真实影视片源地址。用户的配置 URL 绝不能提交进仓库，包括测试、fixture 和文档。示例只用 `example.com` 这类保留域名或本地夹具。

弹幕服务例外（用户于 2026-11-23 明确授权）：允许内置有公开开源项目、可匿名访问的通用弹幕服务地址。来源和地址记录在 `docs/danmaku.md`；不使用其他应用的私有凭证。弹幕离线测试仍使用保留域名或本地夹具，真实联网验证必须显式启用，不提交用户的片名、配置或观看数据。

在线字幕例外（用户于 2026-11-24 明确授权）：允许内置公开免登录的射手（Shooter）文件哈希字幕匹配接口（`https://www.shooter.cn/api/subapi.php`），其他需鉴权的字幕源（如 ASSRT）仅支持用户自填 Token。来源和隐私边界记录在 `docs/subtitle.md`，常规测试严格离线。

## 技术栈（已定，不要换）

- **Go 1.27.3+**，零 cgo。
- **MyGo 原生桌面框架**（钉扎版本见 `go.mod`）：只用 `ui` 包与 Glass 插件，无 Web 前端、无 Bun。
- **播放引擎**：优先使用 `github.com/arixbit/mygo-player`（`libmpv` LGPL-2.1+，零 cgo；macOS 走 VideoToolbox + Metal 零拷贝，Windows x64/ARM64 走 D3D11VA + `ui.Bitmap`），支持全格式容器、多音轨、内外挂字幕及原生请求头；其他平台与无头单测平滑回退 MyGo 内置 `ui.VideoPlayer`。HTTP/HLS/HTTP-FLV 播放经 `127.0.0.1` 本地代理注入 Referer / UA / Cookie、改写 m3u8 并统计下载速度；`libmpv` 后端下直播亦支持直连 `rtsp://` / `rtmp://`。
- **脚本引擎**：`modernc.org/quickjs`（纯 Go，无 cgo），用于运行 drpy2 与 FongMi class 脚本；另原生解释 `csp_XBPQ` 规则与 type 0/1 CMS。
- **隔离 WebView**：仅用于动态网页嗅探（`cmd/xiaomu/sniff.go`）和网盘官方网页登录（`cmd/xiaomu/pan_auth.go`），不向页面暴露 Go 方法。
- **目标平台**：macOS 13+（`darwin/arm64` 与 `darwin/amd64` 分架构打包，App 声明与 Go 1.27.3 最低要求一致）与 Windows 10/11（`windows/amd64` 与 `windows/arm64`）。

## 目录

- `cmd/xiaomu`：原生桌面应用（首页/豆瓣热播/继续观看、跨站搜索、详情与选集、播放页与弹幕/音轨/字幕/跳过片头片尾、本地视频续播与同目录连播、IPTV 直播、播放历史、追剧、网盘与 AList 登录、片源测速与失效站点过滤、系统集成与应用内签名更新）。
- `cmd/xiaomu-probe`：命令行探针，调用 `internal/probe` 验证站点链路。
- `internal/config`：拉取并解析单份配置或多仓 `urls`；支持 JSON 注释、尾逗号、图片隐写 `前缀**base64`、HTTP 失败回退 HTTPS 及相对路径解析。jar 只解析，不下载、不执行。
- `internal/source` / `internal/library` / `internal/catalog`：站点识别、并发扫描与聚合索引；支持 type 0/1 CMS、drpy2、基础 FongMi class、`csp_XBPQ`、AList 与网盘站。`csp_` Android Dex 爬虫自动跳过。
- `internal/drpy` / `internal/fongmi` / `internal/pdfh` / `internal/xbpq`：脚本宿主与规则解析。
- `internal/pan` / `internal/alist`：原生夸克 / UC / 阿里云盘 / 百度网盘分享解析、原画直链与 AList 客户端。
- `internal/mediaserver`：用户自己的 Emby / Jellyfin 登录、媒体库浏览与原文件直链。
- `internal/resolve`：网页取流、分享页/iframe 解析、type 0/1 解析器与隔离 WebView 嗅探桥接。
- `internal/iptv`：M3U/M3U8、TXT 与 TVBox `lives` 频道表解析及请求头合并。
- `internal/danmaku`：弹弹play 兼容接口、国内直连公共弹幕源、过滤屏蔽与高能密度曲线。
- `internal/douban`：豆瓣热播电影/剧集榜单客户端与本机缓存。
- `internal/proxy`：回环 HTTP 代理，注入请求头、改写 m3u8、支持网盘分片预取与流式刷新。
- `internal/probe` / `internal/urljoin` / `internal/fileurl`：站点探针与 URL 工具。

## 怎么跑与验证

```sh
go test ./...
go test -race ./...
go vet ./...
go tool mygo dev
go run ./cmd/xiaomu-probe -config '<配置URL>' -line '<线路名>' -n 3 -assets <dir>
```

- 在 macOS 上管理、安装测试包或归档时，遵循 `docs/local-build.md`，外置存储按需配置。正式构建和发布遵循 `docs/releasing.md`。
- macOS 真机可显式启用选择性原生播放测试（需安装 `ffmpeg`）：
  - `XIAOMU_NATIVE_MPV_TEST=1 go test ./cmd/xiaomu -run '^TestNativeMPV' -v -count=1 -timeout=60s`（验证本地多音轨/字幕 MKV、代理 HEVC MKV、chunked HTTP-FLV 直播）。
  - `XIAOMU_NATIVE_MEDIA_DIR=/tmp/xiaomu-local-hls go test ./cmd/xiaomu -run '^TestNative' -v -count=1 -timeout=45s`（验证本地 HLS 直播、末尾自动切集与防睡眠断言）。
- 第三方脚本依赖（如 `cheerio.min.js`、`crypto-js.js`、`jsencrypt.js`、`gbk.js`）保留在仓库外，由 `-assets` 或「脚本目录」按需读取，绝不提交。

## 发布与 CNB 镜像同步

发布操作先阅读 `docs/releasing.md`。GitHub 是权威发布源，CNB 只保存经过验证的公开下载副本。

CNB 仓库地址是 `https://cnb.cool/arixbit/xiaomu-releases`。桌面端 Release 使用 `desktop-vX.Y.Z` 标签。移动端副本使用 `mobile-vX.Y.Z` 标签。

每次正式发布必须完成以下检查：

- 在干净的发布提交上完成测试和构建
- 核对所有桌面端产物、更新清单、更新包和 `SHA256SUMS`
- 将已验证文件的同字节副本上传到 CNB，不重新打包、不重新生成
- 同步上传更新清单及其引用的更新包
- 按 `xiaomu-website/README.md` 逐一验证全部 25 份 CNB 附件。匿名完整 GET 返回 200，大小、SHA-256 与 GitHub 草稿一致，`Range: bytes=0-0` 返回 206，核对 Content-Range 和首字节
- 在 GitHub 仍为草稿时用 `-stage` 预置 16 条版本化包路由，保留全部历史路径、旧清单和当前 stable。两个域名共用同一份 `downloads/` 和 `_redirects`。在 `https://dl.arixbit.me` 和 `https://xiaomu.arixbit.me` 分别部署预置快照，各自逐条匿名验证全部 16 条 302、大小、哈希与 Range 206，任一失败则停止
- 验证成功后才公开 GitHub latest，复核旧客户端升级，再用实际已部署的预置目录执行 `-promote`，验证两域清单字节一致及回退后同步切换 stable。保留 Universal 规则和各阶段快照。联网、部署和发布需另行授权
- 发布后记录每个 CNB 附件的 `download_count`
- 保留 GitHub 历史 Release、安装包、更新包和 `v0.9.8` 桥接资源
- 不把 CNB 访问令牌写入仓库、日志或文档

桌面端从 v0.11.6 起计划优先读取 `https://dl.arixbit.me/desktop/stable/update-<target>.json`，失败时先查 `https://xiaomu.arixbit.me` 同路径，再回退 GitHub 同架构清单。新清单的包地址固定写 dl，校验后按选中域使用同路径包，GitHub 同版本同名包最终兜底。v0.11.5 仍从 GitHub latest 查清单，但首次升级就按新清单中的 dl 地址下载。六份分架构清单在构建时定稿，之后生成最终 `SHA256SUMS`，发布和镜像同步都不得改写清单或签名。Universal 桥保持原样。移动端更新源独立迁移。

## 工作规矩

改动小而简单，先删后加，不加没要的功能。不往 `main` 推，走 PR。交付前跑 `go test ./...` 和 `go vet ./...`（以及相关回归测试），并给出证据。没验证就写明没验证。
