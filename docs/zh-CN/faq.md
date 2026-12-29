# 常见问题与故障排查

常见问题的简短回答；每节链接到包含完整细节的操作手册或参考文档。

## 快速开始

### LiveForge 使用哪些端口？

| 监听器 | 默认值 | 配置项 |
| --- | --- | --- |
| RTMP | `:1935` | `rtmp.listen` |
| RTSP | `:8554` | `rtsp.listen` |
| HTTP 流（HLS、LL-HLS、DASH、HTTP-FLV、HTTP-TS、FMP4、WebSocket） | `:8080` | `http_stream.listen` |
| WebRTC WHIP/WHEP 信令 | `:8443` | `webrtc.listen` |
| WebRTC 媒体 | UDP `20000-30000` | `webrtc.udp_port_range` |
| SRT | `:6000` | `srt.listen` |
| SIP / GB28181 信令 | `:5060` | `sip.listen` |
| DVR 回放 | `:8070` | `dvr.listen` |
| 管理 API 与控制台 | `:8090` | `api.listen` |
| Prometheus 指标 | `:9090` | `metrics.listen` |

端口都可配置；只有 `enabled` 为 true 的模块才会监听。

### 示例配置和 `liveforge init` 有什么区别？

`configs/liveforge.yaml` 是本地开发示例：关闭鉴权和 TLS，控制台账号密码为 `admin/admin`。`liveforge init --profile <预设> -o liveforge.yaml` 写入的是另一种安全姿态：token 模式推流/播放鉴权、随机控制台密码、API Bearer Token、全新的 HS256 密钥，并且只启用该预设需要的模块。除本机试用外，请用 `init` 或 [`deploy/`](../../deploy) 下的部署资产。详见[命令行工具](../recipes/cli-setup.md)。

### `init` 的预设分别包含什么？

| 预设 | 额外启用 |
| --- | --- |
| `minimal` | RTMP、HTTP 流（LL-HLS）、WebSocket、API/控制台、指标、token 鉴权 |
| `ai` | WebRTC、字幕与元数据桥接、analyze、moderation、transcript、capture、观众聊天、AIGC 标识 |
| `live-commerce` | `ai` 模块加 SRT、HLS 配音、录像、DVR |
| `surveillance` | SIP + GB28181、capture、alarm_enrich、analyze、moderation、录像、AIGC 标识 |

### 启动前怎么检查配置？

```bash
liveforge doctor -c liveforge.yaml
```

`doctor` 检查配置、鉴权与 TLS 姿态、监听端口、FFmpeg、S3 配置和输出目录。警告不影响退出码；任何失败项退出码为 `1`。同一主机上已有服务在运行时加 `--skip-ports`。详见[命令行工具](../recipes/cli-setup.md)。

### 开启 token 鉴权后怎么推流或播放？

签发绑定流键的 Token，并把它作为 `?token=` 拼到协议地址后：

```bash
TOKEN=$(liveforge token -c liveforge.yaml --action publish --stream live/demo --ttl 1h)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

观众侧使用观看页、分享对话框或 `POST /api/v1/watch/tokens` 签发观众 Token；官方播放器会自动把它加到 WHEP、HLS 和 FLV 请求上。详见[鉴权与 TLS](../recipes/auth-and-tls.md)和[观看页、嵌入页、播放器与 SDK](../recipes/watch-embed-player.md)。

## 推流与播放

### 需要安装 FFmpeg 吗？

服务本身不需要：默认构建没有 FFmpeg 依赖。外部 `ffmpeg` 可执行文件（`PATH` 中的或 `ffmpeg_path` 指定的）用于截图、JPEG 分析帧和烧录字幕。音频转码（AAC ↔ Opus ↔ G.711 ↔ MP3）还需要 `CGO_ENABLED=1 -tags audiocodec` 构建和 FFmpeg/libav 开发库。发布二进制不带 `audiocodec`；Docker 镜像包含相关库并启用了带标签的构建。详见[源码构建](../recipes/source-build.md)和 [RTMP 播放排查](../recipes/rtmp-to-hls.md)。

### 为什么 WebRTC 播放没有声音？

来自 RTMP 或 HLS 的 AAC/MP3 音频需要 AAC→Opus 转码，只有服务端报告音频转码可用（`audiocodec` 构建且 `audio_codec.enabled`）时才支持。不可用时，控制台的 WebRTC 请求只带视频并显示持续提示；要求不支持音频的外部 WHEP 客户端会收到 HTTP 415。便携构建上 AAC 源请用 HLS/DASH/FLV 播放，或启用带标签的构建。详见 [RTMP 播放排查](../recipes/rtmp-to-hls.md)。

### RTMP 正常，但控制台预览 404 或一直黑屏？

可能是其他进程（如 nginx 或本地辅助程序）占用了 `127.0.0.1:8080`。预览地址使用实际绑定的 HTTP 监听器；如果该端口属于别的进程，HTTP-FLV/HLS/DASH/FMP4 预览请求会到达那个进程。释放端口，或把 `http_stream.listen` 改成未使用的地址。详见 [RTMP 播放排查](../recipes/rtmp-to-hls.md)。

### WebRTC 在 Docker、NAT 或反向代理后面连不上

WebRTC 媒体使用 `webrtc.udp_port_range`（默认 `20000-30000`）的 UDP 端口，与信令端口分开。请发布这些 UDP 端口，把 `webrtc.candidates` 设为客户端可达的地址，或使用 host 网络。Kubernetes Service 不转发这个端口范围；见 [`deploy/`](../../deploy) 下的 Helm、Kubernetes 和 systemd 说明。

### 观看页和嵌入页在哪里？

在管理监听器上：`http://localhost:8090/watch/{stream_key}` 和 `http://localhost:8090/embed/{stream_key}`。两者都从 `/sdk/` 加载官方播放器，不需要控制台会话。详见[观看页、嵌入页、播放器与 SDK](../recipes/watch-embed-player.md)。

### 怎么让 GB28181 的流显示出来？

把摄像头或 NVR 配成向 SIP 监听器（`:5060`）注册，或运行内置模拟器（`go run ./tools/gb28181-sim -server 127.0.0.1:5060`）。入站 GB28181 流通常使用流键 `{gb28181.stream_prefix}/{channel_id}`（默认前缀 `gb28181`），所以 `record.stream_pattern` 等模式里要写 `gb28181/*`。详见 [GB28181 告警](../recipes/gb28181-alarms.md)。

## 控制台与配置

### 为什么控制台 Apply 返回 409？

运行时配置源是只读的。文件源只有在服务进程能写该文件时才可写；HTTP、Consul、Redis 源取决于只读配置；Helm ConfigMap、Kubernetes ConfigMap、systemd 的 `/etc/liveforge/liveforge.yaml`（root 所有）和生产 Compose 的只读挂载在设计上都是只读的。请修改文件或 ConfigMap 后重载（例如 `systemctl reload liveforge` 或 `docker kill -s HUP liveforge`），或把 `runtime.file.path` 指向服务可写的文件。详见[运行时配置源](../recipes/runtime-config-sources.md)。

### 怎么把控制台切换成中文或浅色主题？

使用顶栏语言选择器，或打开 `/console?lang=zh-CN`。顶栏主题按钮在深色和浅色之间切换。语言偏好是唯一写入浏览器存储的设置。

### 在哪里查看审计事件？

控制台 Security → Recent Audit。Recent Audit 位于 Security 内，不是单独的标签页。同样的数据也可以通过 security/audit API 获取，并可选写入有界的 NDJSON 文件（`api.audit.path`）。详见 [RBAC 与审计](../recipes/rbac-audit.md)。

### 怎么安全地保存密钥？

在配置中使用 `${VAR}` 占位符，通过环境变量提供值（systemd `EnvironmentFile`、Compose `.env`、Kubernetes Secret、Helm `secrets.*`）。不要提交真实凭据、Token、录像或本地配置。详见[安全策略](../../SECURITY.md)和[鉴权与 TLS](../recipes/auth-and-tls.md)。

## AI 功能

### LiveForge 会在进程内运行 AI 模型吗？

不会。推理是外置的：`analyze` 把有界的编码帧任务或 WebSocket 窗口发给 HTTP/WebSocket 后端，`voiceai` 与双工 WebSocket 后端交换 PCM16。所有 AI 模块默认关闭且有界。详见[分析后端](../recipes/analysis-backend.md)和[语音 AI 桥接](../recipes/voice-ai-bridge.md)。

### 怎么快速体验 AI 流水线？

运行 `examples/ai-backends/` 里的参考栈（`docker compose up -d --build`），然后打开 `/console/ai`。该栈仅供本地开发。详见[参考 AI 后端示例](../recipes/ai-backend-examples.md)和[控制台 AI 工作区](../recipes/console-ai-operations.md)。

### 怎么把通知发到 Slack、飞书、钉钉或企业微信？

在 `notify.http.endpoints` 中配置对应 `format`（`slack`、`feishu`、`dingtalk`、`wecom` 或 `json`），或在控制台 Config → Notifications 中编辑并测试。`POST /api/v1/notify/test` 发送一次性测试事件。详见 [Webhook 通知](../recipes/notifications.md)。

### 可以让 AI Agent 通过 MCP 接入吗？

可以。管理监听器在 `POST /mcp` 提供 MCP，复用相同的 Bearer Token 和控制台会话，按角色裁剪工具，变更操作写审计，破坏性操作需要 input-required 确认。详见 [MCP 控制面](../recipes/mcp-control-plane.md)。

## 发布与部署

### 一次发布包含什么？

`v*` 标签的 Release 工作流完成后，GitHub Release 包含 `linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64` 二进制及 `SHA256SUMS`、每个二进制和 `SHA256SUMS` 的 cosign 签名 bundle、容器镜像和源码树的 SPDX JSON SBOM，以及 `liveforge` 和示例后端/示例推流器的 GHCR 镜像。便携发布二进制不包含音频转码。

用 keyless cosign 校验镜像和二进制：

```bash
cosign verify ghcr.io/im-pingo/liveforge:vX.Y.Z \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify-blob dist/liveforge-linux-amd64 \
  --bundle dist/liveforge-linux-amd64.bundle \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

### 应该选哪种部署方式？

| 环境 | 建议 |
| --- | --- |
| Kubernetes | [Helm Chart](../../deploy/helm/liveforge/README.md)，或不用 Helm 的[纯清单](../../deploy/k8s/README.md) |
| Linux 主机 | [systemd 单元](../../deploy/systemd/README.md) |
| Docker 主机 | [生产 Compose profile](../../deploy/compose/README.md) |
| 本地评估 | [五分钟快速上手](quickstart.md) 或[本地 Docker Compose](../recipes/docker-local.md) |

流状态保存在内存中、数据卷不共享，所以除非配置集群中继，每个数据卷只运行一个副本。

### 怎么从 SRS 或 MediaMTX 迁移？

见[从 SRS/MediaMTX 迁移](migrate-from-srs-mediamtx.md)的端口、URL、鉴权和配置映射。

### 在哪里报告安全问题？

请按[安全策略](../../SECURITY.md)通过 GitHub 私有漏洞报告提交，不要为漏洞开公开 issue。
