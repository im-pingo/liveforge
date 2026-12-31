<div align="center">

# LiveForge

**用 Go 编写的高性能多协议直播流媒体服务器**

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![CI](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml/badge.svg)](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml)

[README.md](README.md)（English） · [日本語](README.ja.md) · [完整中文文档](docs/zh-CN/README.md)

</div>

---

![LiveForge 控制台：Streams 实时流列表与 60 秒趋势详情](docs/images/console-streams-zh-CN.png)

LiveForge 是一个模块化的直播流媒体服务器，实时接入、转封装并分发音视频。一个服务端二进制支持 RTMP、RTSP、SRT、WebRTC（WHIP/WHEP）、HLS、LL-HLS、DASH、HTTP-FLV、FMP4、GB28181 与 WebSocket 流。默认构建不依赖原生 FFmpeg；可选的音频转码需要 `audiocodec` 构建标签、CGO 以及 FFmpeg/libav 库。

## 五分钟上手

1. **启动服务**。使用已发布的镜像（先确认标签存在；优先选择带版本号的发布，而不是 `latest`）：

   ```bash
   docker run -d --name liveforge \
     -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
     -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
     ghcr.io/im-pingo/liveforge:vX.Y.Z
   ```

   或者从源码构建后使用示例配置：

   ```bash
   git clone https://github.com/im-pingo/liveforge.git
   cd liveforge
   go build -o liveforge ./cmd/liveforge
   ./liveforge -c configs/liveforge.yaml
   ```

2. **推送一条测试流**：

   ```bash
   ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
     -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
     -c:a aac -f flv rtmp://localhost:1935/live/demo
   ```

3. **观看**。打开观看页 `http://localhost:8090/watch/live/demo`，或直接使用协议地址：HLS `http://localhost:8080/live/demo.m3u8`、HTTP-FLV `http://localhost:8080/live/demo.flv`、DASH `http://localhost:8080/live/demo.mpd`。

4. **打开控制台**。访问 `http://localhost:8090/console`（示例配置的账号密码为 `admin` / `admin`）。在地址后加 `?lang=zh-CN` 或使用顶栏语言选择器即可切换为简体中文。

> 示例配置 `configs/liveforge.yaml` 只用于本地开发：它关闭了鉴权与 TLS，并使用开发控制台凭据 `admin/admin`，不要用于公网暴露。除本机试用外，请用 `liveforge init` 生成带令牌鉴权的配置（见下文），或使用 [`deploy/`](deploy) 下的部署资产。

完整步骤见[五分钟快速上手](docs/zh-CN/quickstart.md)，常见问题与排障见[常见问题与故障排查](docs/zh-CN/faq.md)。

## 亮点

| | 特性 | 说明 |
|-|---------|-------------|
| 🔀 | **任意协议互转** | RTMP 推入、WebRTC 拉取；WebRTC 推入、HLS 拉取——任意组合都可用 |
| 🎵 | **按需音频转码** | 跨协议自动桥接编解码（AAC ↔ Opus ↔ G.711 ↔ MP3），由 FFmpeg/libav 提供 |
| 🧠 | **外置 AI 平面** | 可选的分析、审核、转写、截图、自动高光、告警增强、SIP 语音 AI，以及带外置审核与聊天机器人的观众聊天——全部在进程外运行、有界、由 MCP 管理，并受隐私授权约束 |
| 📡 | **GB28181 视频监控** | 完整的 SIP 信令栈、设备注册、实时点播、回放、PTZ 控制、告警处理，以及内置设备模拟器 |
| 🌐 | **多协议集群** | 通过 RTMP / SRT / RTSP / RTP / GB28181 进行源站-边缘级联，支持 HTTP 调度回调动态拓扑 |
| ⚡ | **LL-HLS** | 低延迟 HLS：fMP4 部分分片、阻塞式播放列表刷新（`_HLS_msn`/`_HLS_part`）与增量播放列表更新 |
| 🖥️ | **Web 控制台** | 按权限显示的标签页：Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage 和 Security；Recent Audit 位于 Security 内，不是单独的标签页；按 Workspace、AI、Operations、System 分组；英文与简体中文界面、深色/浅色主题；Streams 提供稳定的行与四项指标的内联趋势；`/console/publish` 是 WHIP/SIP/GB28181 推流工作区；AI Operations 标签页覆盖审核队列（含截图/切片证据）、自动高光、转写实时视图与跨流搜索、观众聊天房间、分析会话、语音通话、配额与隐私授权；Security 管理自助 API 密钥与 MFA 注册 |
| 🎬 | **观看与嵌入页** | 可分享的 `/watch/{stream}` 与 `/embed/{stream}` 页面，内置官方 `liveforge-player.js`（WebRTC → HLS → FLV 回退、simulcast 层选择、AIGC 标识、QoE 上报）、观众 Token，以及 Go、Python、JavaScript SDK |
| 🛡️ | **生产可用** | 慢消费者保护（EWMA 丢帧）、GCC 拥塞控制、按 IP 限流、Prometheus 指标、Grafana 面板与告警、OTel 追踪、JSON 结构化日志 |

## 控制台

| Streams 实时流与 60 秒趋势 | AI Operations 工作区 |
| --- | --- |
| ![Streams](docs/images/console-streams.png) | ![AI Operations](docs/images/console-ai-operations.png) |

| 浏览器推流工作区（`/console/publish`） | 运行时配置（Config） |
| --- | --- |
| ![Publish studio](docs/images/console-publish.png) | ![Config](docs/images/console-config.png) |

打开 `http://localhost:8090/console` 即可使用实时管理控制台。标签页依次为 Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage 和 Security；Recent Audit 是 Security 内的界面，不是单独的标签页。顶栏语言选择器可切换简体中文（`?lang=zh-CN` 效果相同），主题按钮可切换深色/浅色主题。

- **Streams**：流状态、编解码、码率、FPS 与按需音频转码任务；选中一行可查看该流最近 60 秒的趋势图（码率、视频/音频 FPS、GOP 时长、观众数、观众延迟、AI 事件）和事件时间线；分享对话框提供观看/嵌入地址与观众 Token。
- **发布工作区（`/console/publish`）**：用浏览器摄像头和麦克风通过 WHIP、SIP 或 GB28181 推流，带本地预览和发送统计。
- **AI Operations（`/console/ai`）**：只读运营概览（直播中的流、实时/独立观众、QoE、最近一小时 AI 事件、配额拒绝、按租户的 AI 计费用量与前 10 路流 QoE）、审核队列（确认/解决/重新打开、截图与切片证据、擦除）、最近截图、自动高光（状态计数、按流/状态筛选、触发信息与切片链接）、转写实时视图与跨流搜索、观众聊天（状态计数、加载房间、发送机器/系统消息、置顶或取消商品卡片、删除消息）、分析会话的启动与停止、语音 AI 外呼与挂断、租户配额用量与拒绝统计、隐私授权加载/保存/撤回/擦除。
- **Config**：查看脱敏后的配置与 Schema，校验并应用运行时配置（带版本检查，过期返回 409），支持 file、HTTP/HTTPS、Consul、Redis 配置源。
- **Security**：安全态势、带命名角色的 API Token 与审计事件；自助 API 密钥（仅存哈希、可限定角色/权限范围/租户/有效期，创建时一次性显示 Token）、TOTP MFA（注册、验证码激活、恢复码、停用）、OIDC 授权码 + PKCE 控制台单点登录（`/console/oidc/login`，按声明映射角色，保留密码应急登录）以及租户主体；**Storage**：录像与 DVR 的在线预览、下载和删除，以及已完成录像的回放分享链接（选择有效期、复制链接、撤销）。

完整说明见[控制台指南](docs/zh-CN/console.md)。

## AI 架构与能力

LiveForge 把 AI 当作外置能力平面：服务器是媒体总线、策略点和控制面；模型、ASR、视觉、LLM 与 TTS 都在进程外运行。每项 AI 功能都是可选的、有界的，默认关闭。因此一个 Go 二进制就能完成媒体分析、内容审核、语音转写、证据截图、告警增强和语音代理桥接，而不把模型运行时放进进程或媒体路径。

- **分析（analyze）**：把编码帧按窗口以 HTTP 任务或 WebSocket 会话发送给外置后端；支持采样、按流会话、集群去重与事件触发的会话。
- **截图与证据（capture）**：按需截图（外部 ffmpeg 解一帧关键帧）和短切片（进程内封装为 fMP4）；带 `from`/`to` 的切片从保留的 DVR 片段回剪；产物可存本地或 S3。
- **自动高光（highlight）**：监听分析、审核与告警事件，按配置的窗口向 capture 回剪服务请求 DVR 回剪切片（不可用时回退为直播切片），结果通过 `GET /api/v1/highlights` 与 `on_highlight` Webhook 暴露。详见 [AI 高光](docs/recipes/ai-highlights.md)（英文）。
- **回放库与分享链接（record）**：录像和 DVR 可通过 `record.storage`/`dvr.storage` 使用共享的 `storage.s3` 存储；`GET /api/v1/replays` 列出已完成录像及活跃分享数，`POST /api/v1/replays/shares` 在启用 `record.share` 时生成带 HMAC 签名、限时的分享链接，`DELETE /api/v1/replays/shares/{id}` 撤销；公开的 `GET /replay/{token}` 与 `GET /replay/{token}/media` 无需管理凭据即可播放，未知令牌返回 404，过期或已撤销返回 410。详见[回放库与分享链接](docs/recipes/replay-library.md)（英文）。
- **审核（moderation）**：根据分析后端返回的事件执行规则动作——`event`、`kick`、`mute`、`cut`、`slate`；支持持久化审核命中与播前延迟审核。
- **转写与观众侧文本（transcript）**：滚动转写（支持 WebVTT 与 SRT 导出、跨流全文搜索 `GET /api/v1/transcripts/search`、AI 摘要与章节 `PUT/GET/DELETE /api/v1/transcripts/insights/{stream_key}`、保留期与 S3 归档）、HLS WebVTT 字幕、配音音轨、烧录字幕、fMP4 定时元数据与 WebRTC DataChannel 元数据。
- **语音 AI（voiceai）**：SIP 通话与双向语音后端的桥接，支持打断、转写与 AIGC 语音提示。
- **观众聊天（chat）**：每条流的 WebSocket 聊天室（`GET /chat/{stream_key}`，自鉴权），支持消息、点赞、机器人与系统消息、置顶商品卡片、open/signed 访问与聊天令牌（`POST /api/v1/chat/tokens`）、外置审核分类器（`chat.moderation.endpoint`）与隐私脱敏，并通过 `on_chat_message`（需显式订阅）Webhook 触发外置聊天机器人；观看页在有聊天时显示聊天面板。详见 [观众聊天](docs/recipes/viewer-chat.md)（英文）。
- **配额、隐私与 AIGC 标识**：租户配额与成本指标（`quota.persist` 可把计数器与滚动窗口持久化为 `0600` JSON 文件并在重启后恢复；`GET /api/v1/tenants` 汇总各租户的限额、用量、计数器、绑定 Token 与 API 密钥）、隐私脱敏与同意记录、AIGC 标识（SEI 与推流参数、EU AI Act 第 50 条披露模板、按 GB 45438-2025 附录 E 形状的 `AIGC` 七字段元数据导出、入站 SEI 与 C2PA 清单存在性检测）。
- **多目的地转推（restream）**：把推流原样转发到外部 RTMP、RTMPS、SRT 目的地，支持平台预设（YouTube、Twitch、Facebook）、URL 模板、备用地址故障切换和配音流定向；租户 `max_restream_destinations` 限制每条流的目的地数量。详见 [restream](docs/recipes/restream.md)。
- **排播与 EPG（playout）**：把文件、已完成录像和 DVR 片段编排为 24/7 线性频道（VOD-as-live），由外置 ffmpeg 推回本地 RTMP 入口，DVR、录像、转推与 AI 管线按普通直播流处理；提供 JSON/XMLTV EPG 以及 start/stop/switch 控制接口。详见 [playout](docs/recipes/playout.md)。
- **多租户计费（billing）**：按 `billing.timezone` 的日历月为租户计量用量（推流/拉流在线时长、语音 AI 通话秒数、分析字节、截图切片产物字节；集群中继流量不计费），并按租户绑定的套餐或 `default_plan` 以整数微元（micros）计价；套餐、默认套餐与租户绑定热重载，`enabled`、`currency`、`timezone`、`persist` 需重启；`GET /api/v1/billing/status`、`GET /api/v1/billing/usage`（`period=YYYY-MM`、可选 `tenant`）与 `GET /api/v1/billing/usage.csv` 返回账单与合计，保留最近 12 个已关闭月度周期，`billing.persist` 可持久化当前周期用量与历史。详见 [billing](docs/recipes/billing.md)（英文）。
- **控制面**：REST API、MCP 控制面（Agent 可检查流并受审计地控制推流）以及 Webhook 通知（通用 JSON、Slack、飞书、钉钉、企业微信模板）。

详见 [AI 运维指南](docs/zh-CN/ai-operations.md) 与英文 [README.md 的 AI 架构章节](README.md#ai-architecture-and-capabilities)。

## 更多启动方式

### 发布镜像（Docker）

发布工作流在 `v*` 标签完成后把带版本号的镜像推送到 `ghcr.io/im-pingo/liveforge`（以及可选的 analyze/asr/voice/realtime-bot/dub/dub-publisher/demo-publisher/chat-bot 示例镜像）。把 GHCR 包设为 Public 后可匿名拉取，或先执行 `docker login ghcr.io`。使用具体版本而不是 `latest`。首次发布前可使用 [`docs/recipes/docker-local.md`](docs/recipes/docker-local.md) 在本地 Compose 构建。

使用自定义配置：

```bash
docker run -d --name liveforge \
  -v /path/to/liveforge.yaml:/etc/liveforge/liveforge.yaml:ro \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

镜像以非 root 用户（UID 10001）运行，数据目录为 `/data`。

### 源码构建

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

> 需要音频转码时，使用 CGO 与 FFmpeg/libav 构建：
> ```bash
> CGO_ENABLED=1 go build -tags audiocodec -o liveforge ./cmd/liveforge
> ```

### 生成安全起步配置

`liveforge init` 生成的配置启用 token 模式的推流/播放鉴权，随机生成控制台密码、API Bearer Token 和独立的 HS256 密钥（文件权限 `0600`），并且只开启所选预设需要的模块。`liveforge doctor` 在启动前预检配置、安全态势、监听端口、FFmpeg、S3 与输出目录；`liveforge token` 为指定流键签发推流或播放 JWT。

```bash
./liveforge init --profile minimal -o liveforge.yaml
# 预设：minimal、ai、live-commerce、surveillance
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

`ai` 预设增加 WebRTC、字幕/元数据桥接、分析、审核、转写、截图与 AIGC 标识；`live-commerce` 增加 SRT、配音、录像与 DVR；`surveillance` 启用 SIP + GB28181 以及截图和告警增强。详见[命令行工具](docs/recipes/cli-setup.md)。

### 推送与播放

| 协议 | 推送地址 | 播放地址 |
| --- | --- | --- |
| RTMP | `rtmp://localhost:1935/live/stream1` | `rtmp://localhost:1935/live/stream1` |
| RTSP | `rtsp://localhost:8554/live/stream1` | `rtsp://localhost:8554/live/stream1` |
| SRT | `srt://localhost:6000?streamid=publish:/live/stream1` | `srt://localhost:6000?streamid=subscribe:/live/stream1` |
| HLS | — | `http://localhost:8080/live/stream1.m3u8` |
| LL-HLS | — | `http://localhost:8080/live/stream1.m3u8`（启用后自动生效） |
| DASH | — | `http://localhost:8080/live/stream1.mpd` |
| HTTP-FLV | — | `http://localhost:8080/live/stream1.flv` |
| HTTP-TS | — | `http://localhost:8080/live/stream1.ts` |
| FMP4 | — | `http://localhost:8080/live/stream1.mp4` |
| WebRTC | `POST http://localhost:8443/webrtc/whip/live/stream1` | 控制台预览的 WebRTC 标签页 |
| 观看页 / 嵌入页 | — | `http://localhost:8090/watch/live/stream1` 或 `http://localhost:8090/embed/live/stream1` |

开启播放鉴权后，可通过 `POST /api/v1/watch/tokens` 或控制台的分享对话框签发短期观众 Token，并在地址后加 `?token=`。详见[观看页、嵌入页、播放器与 SDK](docs/recipes/watch-embed-player.md)。

## 部署

| 方式 | 说明 |
| --- | --- |
| [Helm Chart](deploy/helm/liveforge/README.md) | Kubernetes 推荐方式：Deployment、Service、Ingress、PVC、ServiceMonitor、values 覆盖配置与密钥 |
| [Kubernetes 清单](deploy/k8s/README.md) | 不用 Helm 的单文件 Deployment |
| [systemd](deploy/systemd/README.md) | Linux 主机安装：加固的 unit 与环境文件 |
| [生产 Docker Compose](deploy/compose/README.md) | 只读根文件系统、非 root UID、健康检查 |

一次 GitHub 发布包含：Linux（amd64/arm64）与 macOS（amd64/arm64）二进制、`SHA256SUMS`、每个二进制与校验和的 cosign 签名包（`.bundle`），以及容器镜像与源码的 SPDX SBOM（`*.spdx.json`）。容器镜像按摘要进行 cosign 无密钥签名。校验命令见 [FAQ 的“一次发布包含什么”](docs/zh-CN/faq.md#一次发布包含什么)。完整部署步骤、生产检查清单与迁移指南见[部署指南](docs/zh-CN/deployment.md)和[从 SRS/MediaMTX 迁移](docs/zh-CN/migrate-from-srs-mediamtx.md)。

## 文档

- [完整中文文档](docs/zh-CN/README.md)（快速上手 / 指南 / 操作手册 / 参考 / 概念）
- [英文文档索引](docs/README.md)
- [日文文档](docs/ja/README.md)（[README.ja.md](README.ja.md)）
- 指南：[部署](docs/zh-CN/deployment.md)、[控制台](docs/zh-CN/console.md)、[配置](docs/zh-CN/configuration.md)、[AI 运维](docs/zh-CN/ai-operations.md)、[从 SRS/MediaMTX 迁移](docs/zh-CN/migrate-from-srs-mediamtx.md)、[常见问题与故障排查](docs/zh-CN/faq.md)
- 操作手册（英文，`docs/recipes/`）：[运行时配置源](docs/recipes/runtime-config-sources.md)、[鉴权与 TLS](docs/recipes/auth-and-tls.md)、[录像与 DVR](docs/recipes/recording-dvr-management.md)、[回放库与分享链接](docs/recipes/replay-library.md)、[SIP 网关](docs/recipes/sipgateway-management.md)、[协议测试台](docs/recipes/protocol-test-lab.md)、[集群中继](docs/recipes/cluster-relay-operations.md)、[多目的地转推](docs/recipes/restream.md)、[排播与 EPG](docs/recipes/playout.md)、[多租户计费](docs/recipes/billing.md)、[RBAC 与审计](docs/recipes/rbac-audit.md)、[审计导出到 SIEM](docs/recipes/audit-siem.md)、[MCP 控制面](docs/recipes/mcp-control-plane.md)、[MCP 网关与多 Agent 协作](docs/recipes/mcp-gateway.md)、[媒体分析](docs/recipes/analysis-backend.md)、[控制台 AI 工作区](docs/recipes/console-ai-operations.md)、[可观测性](docs/recipes/observability.md)、[观看页/播放器/SDK](docs/recipes/watch-embed-player.md)、[移动端 SDK 与原生客户端](docs/recipes/mobile-sdk.md)、[内容保护](docs/recipes/content-protection.md)、[Kubernetes Operator](docs/recipes/kubernetes-operator.md)、[参考 AI 后端](docs/recipes/ai-backend-examples.md)、[语音 Agent 五分钟上手](docs/recipes/voice-agent-quickstart.md)、[Webhook 通知](docs/recipes/notifications.md)、[发布验证](docs/recipes/release-verification.md) 等
- 参考：[REST API（OpenAPI 3.1）](docs/api/openapi.yaml)、[配置 Schema](docs/config/config.schema.json)、[示例配置](configs/liveforge.yaml)
- 面向编码 Agent：[AGENTS.md](AGENTS.md)、[agent-manifest.json](agent-manifest.json)、[llms.txt](llms.txt)、[llms-full.txt](llms-full.txt)、[LiveForge Agent Skill](skills/liveforge/SKILL.md)
- 版本与路线：[开源与企业版边界](docs/editions.md)、[路线图](ROADMAP.md)、[版本发布说明](docs/releases.md)
- 展示与模块：[参考模式](docs/showcase.md)、[模块开发指南](docs/recipes/module-development.md)、[本地演示站点](examples/demo-site/README.md)、[移动端 SDK 与原生客户端](docs/recipes/mobile-sdk.md)

## 社区

- 参与贡献：[CONTRIBUTING.md](CONTRIBUTING.md)
- 安全漏洞报告：[SECURITY.md](SECURITY.md)
- 行为准则：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)
- 版本历史：[CHANGELOG.md](CHANGELOG.md)、[版本发布说明](docs/releases.md)
- 路线图：[ROADMAP.md](ROADMAP.md)（含评估中与不计划的内容）；开源与企业版边界：[docs/editions.md](docs/editions.md)
- 问题与建议：使用仓库的 [Issue 模板](.github/ISSUE_TEMPLATE) 提交 Bug 报告或功能请求
- 日文文档：[README.ja.md](README.ja.md)、[docs/ja/README.md](docs/ja/README.md)

## 许可证

[MIT](LICENSE) — Copyright (c) 2026 Pingos
