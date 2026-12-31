# 五分钟快速上手

目标：启动一个 LiveForge 服务，推一条流，在浏览器里观看，并打开控制台。所有步骤都只使用本机回环地址，不要直接暴露到公网。

## 1. 启动服务

**方式 A：发布镜像**（使用前确认镜像标签存在；优先选择带版本号的发布，而不是 `latest`）：

```bash
docker run -d --name liveforge \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

镜像默认使用仓库里的示例配置：关闭鉴权和 TLS，控制台账号密码为 `admin/admin`。**不要把它暴露到公网**；除本机试用外请使用方式 C 或 [`deploy/`](../../deploy) 下的部署资产。

**方式 B：源码构建**：

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

**方式 C：安全起步配置**（推荐）：

```bash
./liveforge init --profile minimal -o liveforge.yaml
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
```

`init` 会启用 token 模式的推流/播放鉴权，随机生成控制台密码、API Bearer Token 和签名密钥（文件权限 `0600`），并只打印一次凭据。预设包括 `minimal`、`ai`、`live-commerce`、`surveillance`，详见[命令行工具](../recipes/cli-setup.md)。

## 2. 推送一条测试流

使用示例配置（方式 A 或 B）：

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
  -c:a aac -f flv rtmp://localhost:1935/live/demo
```

启用 token 鉴权（方式 C）时，把推流 Token 拼到 RTMP 地址后：

```bash
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

其他推流协议使用同一个流键：RTSP `rtsp://localhost:8554/live/demo`，SRT `srt://localhost:6000?streamid=publish:/live/demo`，WebRTC `POST http://localhost:8443/webrtc/whip/live/demo`，或者使用 `/console/publish` 的浏览器发布工作区。

## 3. 观看这条流

| 入口 | 地址 |
| --- | --- |
| 观看页 | `http://localhost:8090/watch/live/demo` |
| 嵌入页 | `http://localhost:8090/embed/live/demo` |
| HLS | `http://localhost:8080/live/demo.m3u8` |
| HTTP-FLV | `http://localhost:8080/live/demo.flv` |
| DASH | `http://localhost:8080/live/demo.mpd` |

观看页和嵌入页加载官方播放器，优先尝试 WebRTC（WHEP），失败时依次回退到 HLS 和 HTTP-FLV。开启播放鉴权后，可以通过 `POST /api/v1/watch/tokens` 或控制台的“分享”对话框签发观众 Token，并在地址后加 `?token=`；详见[观看页、嵌入页、播放器与 SDK](../recipes/watch-embed-player.md)。

## 4. 打开控制台

打开 `http://localhost:8090/console`（示例配置账号密码为 `admin` / `admin`；`init` 会打印生成的密码）。标签页依次是 Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage 和 Security；Recent Audit 位于 Security 内，不是单独的标签页。在地址后加 `?lang=zh-CN` 或使用顶栏语言选择器可切换到简体中文，顶栏的主题按钮可切换深色/浅色主题。

- 在 **Streams** 中选择一条流，可以查看预览、编解码信息、趋势图和事件时间线。
- 流上的 **分享** 按钮提供观看/嵌入地址和观众 Token。
- `/console/publish` 可以用浏览器摄像头和麦克风通过 WHIP、SIP 或 GB28181 推流。
- 当配置源可写时，在 **Config** 中可以校验并应用运行时配置修改。

## 5. 体验 AI 流水线（可选）

`examples/ai-backends/` 提供了参考栈：LiveForge 连接外置分析后端、双工语音后端，并附带一个循环推送合成流到 `live/demo` 的示例推流器：

```bash
cd examples/ai-backends
cp .env.example .env
docker compose up -d --build
```

打开 `http://localhost:8090/console/ai` 可以查看审核队列、转写、分析会话、语音通话、配额和隐私授权。该栈仅供本地开发；详见[参考 AI 后端示例](../recipes/ai-backend-examples.md)和[控制台 AI 工作区](../recipes/console-ai-operations.md)。

## 下一步

- **部署**：[Helm Chart](../../deploy/helm/liveforge/README.md)、[Kubernetes 清单](../../deploy/k8s/README.md)、[systemd](../../deploy/systemd/README.md)、[生产 Compose](../../deploy/compose/README.md)，以及[部署指南](deployment.md)
- **加固**：[鉴权与 TLS](../recipes/auth-and-tls.md)、[RBAC 与审计](../recipes/rbac-audit.md)、[安全策略](../../SECURITY.md)
- **配置**：[运行时配置源](../recipes/runtime-config-sources.md)、[配置指南](configuration.md)
- **通知**：[Webhook 通知](../recipes/notifications.md)（Slack、飞书、钉钉、企业微信、通用 JSON）
- **迁移**：[从 SRS/MediaMTX 迁移](migrate-from-srs-mediamtx.md)
- **排查**：[常见问题与故障排查](faq.md)
