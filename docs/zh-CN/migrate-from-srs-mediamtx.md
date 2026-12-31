# 从 SRS / MediaMTX 迁移

LiveForge 覆盖 SRS 和 MediaMTX 的常用推拉流协议，但配置方式不同：使用一份 YAML 配置、以 `app/key` 形式的流键寻址、用自带的 token 或 HTTP 回调鉴权代替按 vhost 的 hook 或按 path 的用户。本指南给出常见配置和 URL 的对应关系，尽量不改动客户端软件即可完成迁移。

SRS 和 MediaMTX 的配置格式会随版本变化，下表按常见默认值整理。切换完成并验证前，请保留原服务运行。

## 1. 梳理客户端在用哪些地址

迁移前先列出：

- 所有推流和播放地址（主机、端口、路径结构）；
- 鉴权方式（MediaMTX 的 `authInternalUsers` 或外部鉴权，SRS 的 `http_hooks`）；
- 录像、DVR、转发目标；
- 其他系统消费的 webhook 或回调。

LiveForge 的地址保持 `app/key` 结构（如 `live/demo`），所以原来就推 `app/key` 路径的客户端只需要改主机和端口。MediaMTX 只有单个 path 段（`mystream`）；可以把这些客户端改到 `live/mystream`，也可以直接保留原路径作为流键（任何合法键都可以，比如 `mystream`）。

## 2. 选择端口

LiveForge 的默认端口与 MediaMTX、SRS 不同。可以把客户端地址改成 LiveForge 默认端口，也可以把 LiveForge 的监听地址设成客户端已在用的端口。

| 用途 | LiveForge 默认 | MediaMTX 默认 | SRS 默认 | LiveForge 配置项 |
| --- | --- | --- | --- | --- |
| RTMP | `:1935` | `:1935` | `:1935` | `rtmp.listen` |
| RTSP | `:8554` | `:8554` | — | `rtsp.listen` |
| HTTP 流（HLS/LL-HLS/DASH/HTTP-FLV/HTTP-TS/FMP4） | `:8080` | `:8888`（HLS） | `:8080` | `http_stream.listen` |
| WebRTC 信令（WHIP/WHEP） | `:8443` | `:8889` | `:1985`（API）/ `:8000/udp`（媒体） | `webrtc.listen` |
| WebRTC 媒体 UDP | `20000-30000` | `:8189` | `:8000/udp` | `webrtc.udp_port_range` |
| SRT | `:6000` | `:8890` | `:10080` | `srt.listen` |
| 管理 API / 控制台 | `:8090` | `:9997` | `:1985` | `api.listen` |
| Prometheus 指标 | `:9090` | `:9998` | — | `metrics.listen` |

例如，为了让 MediaMTX 的 HLS 地址保持不变，可以设置 `http_stream.listen: ":8888"`，HLS 地址为 `/{app}/{key}.m3u8`。注意 LiveForge 的一个 `http_stream` 监听器同时提供 HLS、LL-HLS、DASH、HTTP-FLV、HTTP-TS、FMP4 和 WebSocket，SRS 原来的 `http_server` 和 `http_remux` 端口会合并为 `http_stream.listen`。

默认端口见[常见问题](faq.md#liveforge-使用哪些端口)，完整配置参考 [`configs/liveforge.yaml`](../../configs/liveforge.yaml)。

## 3. URL 映射

| 媒体 | MediaMTX | SRS | LiveForge |
| --- | --- | --- | --- |
| RTMP 推/拉 | `rtmp://host:1935/mystream` | `rtmp://host:1935/live/stream` | `rtmp://host:1935/live/stream` |
| RTSP | `rtsp://host:8554/mystream` | — | `rtsp://host:8554/live/stream` |
| SRT | `srt://host:8890?streamid=publish:mystream` | `srt://host:10080?streamid=#!::r=live/stream,m=publish` | `srt://host:6000?streamid=publish:/live/stream` |
| WHIP 推流 | `POST http://host:8889/mystream/whip` | — | `POST http://host:8443/webrtc/whip/live/stream` |
| WHEP 播放 | `POST http://host:8889/mystream/whep` | — | `POST http://host:8443/webrtc/whep/live/stream` |
| HLS | `http://host:8888/mystream/index.m3u8` | `http://host:8080/live/stream.m3u8` | `http://host:8080/live/stream.m3u8` |
| LL-HLS | — | `http://host:8080/live/stream.m3u8`（开启 LL-HLS） | `http://host:8080/live/stream.m3u8`（`http_stream.llhls.enabled` 时自动） |
| HTTP-FLV | — | `http://host:8080/live/stream.flv` | `http://host:8080/live/stream.flv` |
| HTTP-TS | — | — | `http://host:8080/live/stream.ts` |
| DASH | — | — | `http://host:8080/live/stream.mpd` |
| FMP4 | — | — | `http://host:8080/live/stream.mp4` |
| WebSocket FLV/TS | — | — | `ws://host:8080/live/stream.flv` / `.ts` |
| 观看页 / 嵌入页 | — | — | `http://host:8090/watch/live/stream`、`/embed/live/stream` |

说明：

- LiveForge 的 HLS 播放列表在 `/{app}/{key}.m3u8`（没有 `index.m3u8`），分片在 `/{app}/{key}/` 下。
- MediaMTX 没有 app 前缀，整个路径就是流键。`live/cam1` 这样的流键在 LiveForge 中合法，裸 `mystream` 也可以；不过 `analyze.stream_pattern`、`record.stream_pattern` 和 `quota` 规则里的 `live/*` 形式在客户端使用 `app/key` 时更好管理。
- WebRTC 媒体需要开放 UDP `webrtc.udp_port_range`，见[常见问题](faq.md#webrtc-在-docker-nat-或反向代理后面连不上)。
- 开启 token 模式播放鉴权后，每个播放地址都要带 `?token=`；观看页/嵌入页会自动加上。详见[观看页、嵌入页、播放器与 SDK](../recipes/watch-embed-player.md)。

## 4. 配置映射

### MediaMTX（`mediamtx.yml`）

| MediaMTX | LiveForge |
| --- | --- |
| `rtmp: yes`、`rtmpAddress` | `rtmp.enabled: true`、`rtmp.listen` |
| `rtsp: yes`、`rtspAddress`、`rtspTransports` | `rtsp.enabled: true`、`rtsp.listen`（同时支持 TCP 和 UDP） |
| `hls: yes`、`hlsAddress`、`hlsVariant` | `http_stream.enabled: true`、`http_stream.listen`、`http_stream.llhls.enabled` |
| `webrtc: yes`、`webrtcAddress`、`webrtcLocalUDPAddress` | `webrtc.enabled: true`、`webrtc.listen`、`webrtc.udp_port_range`、`webrtc.candidates` |
| `srt: yes`、`srtAddress` | `srt.enabled: true`、`srt.listen` |
| `api: yes`、`apiAddress` | `api.enabled: true`、`api.listen` |
| `metrics: yes`、`metricsAddress` | `metrics.enabled: true`、`metrics.listen` |
| `playback: yes`、`playbackAddress` | `dvr.enabled: true`、`dvr.listen`、`dvr.path` |
| `record: yes`、`recordPath`、`recordFormat` | `record.enabled: true`、`record.path`、`record.format`、`record.stream_pattern` |
| `paths:`（按路径配置） | 没有按路径的配置块：推流即创建流，通过 `record.stream_pattern`、`analyze.stream_pattern`、`quota.rules`、`http_stream` 相关特性中的流键 glob 匹配 |
| `authInternalUsers` / 外部鉴权 | `auth.publish`、`auth.subscribe` 的 `mode: token`、`callback` 或 `token+callback`；管理 API 和控制台用 `api.auth.tokens` |
| `runOnPublish` 等 hook | `notify.http.endpoints`（事件如 `on_publish`、`on_publish_stop`、`on_subscribe`、`on_subscribe_stop`）和 `auth.*.callback` |

LiveForge 没有 MediaMTX 那样按 path 配置“已就绪/未就绪”的源列表：任何推流都会创建流，控制台 Streams 页面会列出它。

### SRS（`srs.conf`）

| SRS | LiveForge |
| --- | --- |
| `listen 1935;` | `rtmp.enabled: true`、`rtmp.listen: ":1935"` |
| `http_api { listen 1985; }` | `api.enabled: true`、`api.listen: ":8090"`（或 `:1985`） |
| `http_server { listen 8080; }` | `http_stream.enabled: true`、`http_stream.listen: ":8080"` |
| `vhost { hls { enabled on; } }` | `http_stream.llhls.enabled: true`（`http_stream` 启用后即提供 HLS） |
| `http_remux { enabled on; }` | `http_stream.enabled: true`（内置 HTTP-FLV、HTTP-TS 和 WebSocket 输出） |
| `http_hooks { on_publish ...; on_unpublish ...; }` | `auth.publish.mode: callback`（HTTP 200 允许，其他拒绝）加 `notify.http.endpoints` 做事件后通知 |
| `dvr { enabled on; dvr_path ...; }` | `record.enabled: true`（格式 `flv`、`fmp4`、`mp4`、`ts`、`hls`）和 `dvr.enabled: true`（时移回放） |
| `forward { destination ...; }` | `cluster` 转发规则（RTMP、SRT、RTSP、RTP、GB28181），支持静态目标或 HTTP 调度器 |
| `srt_server { listen 10080; }` | `srt.enabled: true`、`srt.listen` |
| `rtc_server { listen 8000; }` | `webrtc.enabled: true`、`webrtc.listen`（信令）和 `webrtc.udp_port_range`（媒体） |
| `srs_log_tank`、日志级别 | `server.log_level` |

SRS 的 `http_hooks` 回调收到的是表单格式的 SRS 字段；LiveForge 的回调鉴权改为向 `auth.publish.callback.url` POST JSON，且只有 HTTP 200 才允许：

```json
{"stream_key":"live/demo","protocol":"rtmp","remote_addr":"203.0.113.10:50000","token":"","action":"publish"}
```

如果必须保留现有的 SRS hook 服务，可以在前面加一个小适配器：接收上面的 JSON，再按原逻辑返回 200 或 403。

LiveForge 的 webhook 事件使用不同的 JSON 信封（`{"event":"on_publish","stream_key":"live/demo","protocol":"rtmp","remote_addr":"...","timestamp":1700000000}`），并支持 HMAC-SHA256 签名。详见 [Webhook 通知](../recipes/notifications.md)。

## 5. 鉴权映射

- **MediaMTX `authInternalUsers`**：为管理 API 和控制台创建命名 `api.auth.tokens`；流访问用 `auth.publish` / `auth.subscribe` 的 `mode: token`。用 `liveforge token -c liveforge.yaml --action publish --stream live/demo` 签发按流 Token，或用同一 HS256 密钥由自己的 JWT 签发方签发。
- **MediaMTX 外部鉴权或 SRS `http_hooks`**：设置 `auth.publish.mode: callback` 和/或 `auth.subscribe.mode: callback` 及 `callback.url`；`token+callback` 会先接受合法 Token，失败再调用回调。
- **SRS API**：LiveForge 有自己的 `/api/v1/` REST API 和 `POST /mcp` MCP 端点；见 [OpenAPI](../api/openapi.yaml) 和 [MCP 控制面](../recipes/mcp-control-plane.md)。

## 6. 分步迁移

1. 在原服务旁边（不同端口或新主机）安装 LiveForge，用 `liveforge init --profile ... -o liveforge.yaml` 生成配置并运行 `liveforge doctor -c liveforge.yaml`。
2. 用与生产相同的编码器设置向新服务推一条测试流。
3. 在控制台（`/console`）、观看页（`/watch/{stream_key}`）以及客户端使用的每种协议上检查播放。
4. 启用录像、DVR、通知和转发，并确认 `liveforge doctor` 通过。
5. 先迁移一小批客户端（例如一个编码器和一组播放端）到新地址，再切换其余客户端。
6. 在 LiveForge 上验证录像和 webhook 后，再停止旧服务。

如果在同一台主机上同时运行两个服务，请修改其中一方的监听端口避免冲突；示例配置和 `deploy/` 资产中列出了全部监听器。

## 相关文档

- [五分钟快速上手](quickstart.md)
- [部署指南](deployment.md)
- [配置指南](configuration.md)
- [常见问题与故障排查](faq.md)
- [English version](../migrate-from-srs-mediamtx.md)
