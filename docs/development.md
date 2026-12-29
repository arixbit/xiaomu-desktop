# 开发文档

## 环境

- Go 1.27.4 或更新。`go.mod` 的 `go 1.27.4` 即工具链要求；Go 1.27 的 `go mod tidy` 会去掉与这一行相同的 `toolchain` 指令。
- 播放窗口：macOS 13 及以上（Apple Silicon / Intel）与 Windows 10/11（x64 / ARM64）。MyGo 固定在 `v0.11.1`，`mygo-player` 固定在 `v0.6.2`。界面只用包 `ui`，没有网页前端。
- 探针在 Linux、macOS 和 Windows 上都能编译运行。

## 探针

```sh
go run ./cmd/xiaomu-probe -config '你的配置地址' -line '线路名' -n 3
```

`-line` 可省略，省略时用仓库的第一条。引擎目录缺少依赖或无法访问时，可用 `-assets` 指向 cheerio 等真实库的本地目录（路径形如 `js/lib/cheerio.min.js`，也支持直接放在该目录下）。不要把配置地址写进仓库。引擎自己的 `console.log` 会打在表格前面。

搜索型站点可加 `-query '片名'`，探针会测试搜索列表，不再用首个分类判断。探针只验证站点能否解析出 HTTP 播放地址；是否真能播出，还要在窗口里由 MyGo 播放器确认。

远程 `import` 被拦截或失效时，可以在 `-assets` 目录下放 `modules.json`，把完整模块 URL 映射到该目录内的本地 JS 文件。例如：

```json
{
  "https://example.com/lib/helper.js": "js/lib/helper.js"
}
```

映射只匹配完整 URL，优先读取本地文件；未映射的模块照常联网。文件内的相对导入仍按原始 URL 解析。映射文件和第三方脚本保留在仓库外，不随项目提交。HTTP 失败或返回 HTML 等非脚本内容时，报错会包含失败模块的 URL、状态码和 Content-Type。配置、脚本、海报和播放代理使用 MyGo 的 `netproxy.Transport()`：有代理环境变量时优先使用环境变量，否则读取系统代理设置（macOS 上包括 PAC）。

## 播放窗口

在 macOS 上：

```sh
go tool mygo dev
```

打包：

```sh
go tool mygo build -platform darwin/arm64,darwin/amd64
```

在 macOS 上，如需为每次测试打包生成独立目录并管理历史版本，可用 `sh scripts/build-test.sh darwin-arm64`。其他目标、安装和可选的外置存储见[本地构建说明](local-build.md)。

对外发布使用 `sh scripts/build-release.sh`，它要求签名密钥并生成在线更新所需文件。密钥保管、发布步骤和更新附件见 [发布维护说明](releasing.md)。开发模式不会自动检查更新。

正式版默认在后台检查更新。发现新版后，侧边栏左下角会显示“有新版本”和提示圆点，悬停可查看版本号，点击进入更新窗口。选择“稍后提醒”后提示保留，选择“跳过此版本”后隐藏该版本的提示。

App 图标素材在 `xiaomu-icon/`。macOS 正式包使用其中的 `macos/AppIcon.icns`；开发运行使用 `resources/icon.png`，与图标集中已留边的 1024px 默认浅色版保持一致。深色及 Icon Composer 素材仅作设计源文件保留，当前不会随系统外观自动切换图标。

窗口默认打开首页。左侧可切换「首页」「直播」「历史」「追剧」，片源配置在底部的「片源管理」。首次启动时，「开始播放」提供「打开本地视频」「导入片源」「连接 Emby / Jellyfin」和「打开视频链接」四个入口。打开或拖入本地视频、连接自己的媒体服务器、播放视频直链或网盘分享链接均无需导入片源。

1. 在首页点「导入片源」，在「配置地址」粘贴自己的配置 URL，再点击「导入」。以后可在「片源管理」里更换配置。首页默认显示豆瓣「实时热门」，可切换热门电影、热门剧集、热门综艺、热门动漫、热门短剧、热门纪录片与 Top 250。「最近更新」会汇集各条线路的推荐，没有推荐的站点会尝试读取分类的最近更新。
2. 如果脚本需要本地依赖，在导入或更换片源的弹窗中展开「高级选项」，在「脚本依赖目录（可选）」中填写与探针 `-assets` 相同的目录。该目录的 `modules.json` 也会生效。地址与目录只保存在本机用户数据目录。
3. 点击豆瓣影片海报即可全库搜索，也可在顶部搜索框输入片名后按回车，无需先选线路、站点或分类。同名影片合并显示，点击进入详情页，选择来源和分集播放。播放页会提取媒体地址，动态网页交由隔离的 WKWebView 嗅探；取流失败时在播放页显示原因，可换下一条线路、换来源或重试。
4. 看过的点播与本地视频都会记在“播放历史”和首页“继续观看”，点一下从上次的分集与进度接着看。点播历史只记站点、分集和进度，不保存过期媒体地址；本地视频记录本机路径与进度，存在本机用户数据目录；对应片源或文件移除后，该条会明确标示状态。

加载成功后，下次打开会恢复已导入的配置。失效站点不会阻塞其他结果并自动过滤（30 分钟冷却期后允许重新探测，再次失效会刷新冷却时间）；不兼容或声明不参与搜索的站点会跳过。搜索可停止并保留已返回结果，也可重新加载。「片源管理」可刷新或移除配置，展开线路可单站分类浏览。想测试视频直链或网盘分享，点侧边栏底部“打开链接”，填写地址和可选的 Referer、User-Agent，再点“播放”。

CMS 全库搜索和影片详情直接请求对应接口，不依赖分类接口是否可用。搜索结果按来源、关键词和页码在内存中缓存 10 分钟；请求失败的站点冷却 30 秒，之后再次搜索会重试，已有的有效缓存仍可展示。缓存有容量上限，不写入磁盘；更换片库或点击“重新加载”会清除搜索缓存和冷却状态，立即重新请求。主动停止搜索不会将站点标记为失效。

看 IPTV 时，点击左侧“直播”→“添加直播源”，导入自己的 M3U、TXT 或含 `lives` 的 TVBox 配置地址。选择来源、分组和频道即可播放；播放页可切频道及备用线路。单独导入的直播地址会保存，不替换已导入的点播配置。“添加片源”也能直接识别直播列表；TVBox 配置自带的直播在“直播”页选择。

当前直播在 `mygo-player`（`libmpv`）后端下原生支持 HTTP/HTTPS（含 HLS 与 HTTP-FLV）、`rtsp://` 与 `rtmp://` 视频流，并保留频道请求头；无 `libmpv` 环境回退系统播放器并仅限 HTTP/HTTPS。频道表里的 `webview://`、`video://` 以及普通网页播放页会先走网页取流，动态页再交给隔离 WebView 在后台嗅探，不会把网页嵌进播放区。HLS/FLV 等直链仍直接播放。UDP/RTP 组播需由用户的 udpxy 等服务转换为 HTTP。支持 XMLTV（含 `.xml.gz`）与 TVBox/DIYP 节目单以及 `append` / `shift` / `flussonic` 回看模板。实时直播失败或 15 秒未启动的频道会自动尝试备用线路，每条只试一次。

## 测试

```sh
go test ./...
go test -race ./...
go vet ./...
```

测试只用本地夹具，不访问网络，也不包含真实片源地址。

macOS 上可选用 `sh scripts/check-local.sh` 一并运行[打包离线回归](local-build.md)和上述 Go 检查。

macOS 上可额外验证真实 `mygo-player`（`libmpv`）与系统播放解码。用已安装的 FFmpeg 可运行选择性真机测试（会启动 macOS 事件循环，静音播放）：

```sh
XIAOMU_NATIVE_MPV_TEST=1 go test ./cmd/xiaomu -run '^TestNativeMPV' -v -count=1 -timeout=60s

mkdir -p /tmp/xiaomu-local-hls
ffmpeg -f lavfi -i testsrc2=size=160x90:rate=10 -f lavfi -i sine=frequency=440:sample_rate=48000 -t 6 -c:v libx264 -pix_fmt yuv420p -g 10 -c:a aac -hls_time 1 -hls_list_size 0 -hls_flags independent_segments -hls_segment_filename /tmp/xiaomu-local-hls/segment-%03d.ts /tmp/xiaomu-local-hls/stream.m3u8
XIAOMU_NATIVE_MEDIA_DIR=/tmp/xiaomu-local-hls go test ./cmd/xiaomu -run '^TestNativeIPTVHLS$' -v -count=1 -timeout=45s
XIAOMU_NATIVE_MEDIA_DIR=/tmp/xiaomu-local-hls go test ./cmd/xiaomu -run '^TestNativeAutoNextAtHLSEnd$' -v -count=1 -timeout=30s
XIAOMU_NATIVE_MEDIA_DIR=/tmp/xiaomu-local-hls go test ./cmd/xiaomu -run '^TestNativePlaybackPowerAssertions$' -v -count=1 -timeout=30s
```

`TestNativeMPV*` 自动生成本地多音轨/字幕 MKV、代理 HEVC MKV 与 chunked HTTP-FLV 直播夹具，验证真实 `libmpv` 解码、音轨/字幕切换与请求头转发；`TestNativeIPTVHLS` 等测试验证 HLS 分片代理、自动切集与系统防睡眠断言。普通 `go test ./...` 会跳过这些需要本机媒体环境的检查。外部直播地址的可达性、音频实际听感和其他编码仍需单独验证。

自动切集测试使用同一份本地 HLS 夹具，将末段声明时长增加 0.1 秒，复现视频停止但未报告结束的情况，并验证下一集实际开始播放。

防睡眠测试通过 `pmset -g assertions` 核对本进程在播放期间持有显示器和系统闲置睡眠断言，暂停、结束和关闭后释放；不修改系统睡眠计时，也不执行真实睡眠。

## 在桌面端确认播放

Linux 上可以编译与运行无头测试，实际播放请在 macOS 或 Windows（x64 / ARM64）上确认：

1. 安装 Go 1.27.4+，克隆本分支。
2. `go test ./...`，确认探针和界面测试通过。
3. `go tool mygo dev` 打开窗口。
4. 点侧边栏底部“打开链接”，粘贴一条你自己的 mp4 直链（可先不填请求头），点播放，确认有画面和声音。
5. 再试一条需要 Referer 或 User-Agent 的 m3u8，填上后播放。代理会改写播放列表，分片也走同一组请求头。
6. 若有 HEVC 片源，用同样步骤看系统是否能解。
7. `go run ./cmd/xiaomu-probe -config '你的配置地址' -n 1`，看 drpy2 站点是否出现 PASS。
8. 回到“首页”，用同一份配置验证自动推荐、全库搜索、详情页来源、分集及播放；在“片源”页展开线路验证单站分类浏览。
