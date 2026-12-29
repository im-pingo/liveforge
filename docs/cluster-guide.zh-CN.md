# 集群部署概览

本文是 LiveForge 集群部署的中文概览，完整示例配置与逐项说明见英文 [cluster-guide.md](cluster-guide.md)，运维操作见[集群中继运维](recipes/cluster-relay-operations.md)。

## 两种中继模式

- **转发（Forward / push）**：源站有推流时，主动把流推到一个或多个下游节点。`cluster.forward.targets` 列出目标地址（`rtmp://`、`srt://`、`rtsp://`、`rtp://`），也可以用 `schedule_url` 通过 HTTP 调度器动态解析目标。
- **回源拉流（Origin pull）**：边缘节点在本地没有某条流、但有订阅者请求时，按需从上游源站拉流，并支持空闲超时回收。配置在 `cluster.origin.servers`。

两种模式都支持 RTMP、SRT、RTSP、RTP（以及 GB28181）传输，协议由 URL scheme 决定。每次中继都绑定到一个发布者代：抓取一次原子启动快照，按需发送序列头和 GOP 缓存一次，然后从直播游标继续；发布者替换或停止时旧中继结束，不会把新发布者的帧泄漏给旧中继。

## 协议选择

| 协议 | 适用场景 | 延迟 | 说明 |
| --- | --- | --- | --- |
| SRT | 低延迟中继 | ~120ms | FEC + ARQ 纠错、AES 加密，适合不稳定网络 |
| RTMP | 通用中继 | ~1–3s | 兼容性广，适合 CDN 级联 |
| RTSP | 摄像头接入 | ~1–2s | TCP 或 UDP 传输，适合监控场景 |
| RTP | 直接 RTP 中继 | ~100ms | SDP-over-HTTP 信令，开销最低 |

## 典型拓扑

- **SRT 低延迟三节点**：源站 A 收到推流后通过 SRT 转发到中继 B；边缘 C 在观众请求时从 B 回源拉流。适合跨地域、网络质量一般的场景。
- **RTMP 两节点**：源站 A 通过 RTMP 转发到边缘 B，A/B 都可以直接播放。适合兼容现有 CDN 级联。
- **RTMP 回源（Edge → Origin）**：边缘节点不预先拉流，只在有订阅者时回源，空闲后自动释放。

完整的三节点/两节点配置示例、测试命令和配置参考见 [cluster-guide.md](cluster-guide.md)。

## 配置参考

```yaml
cluster:
  forward:
    enabled: true
    targets:
      - "rtmp://host:1935/live"       # RTMP 中继
      - "srt://host:6000/live"        # SRT 中继（低延迟）
      - "rtsp://host:554/live"        # RTSP 中继
      - "rtp://host:8090/live"        # RTP 直接中继
    schedule_url: ""                   # HTTP 调度器，动态解析目标
    schedule_priority: schedule_first  # schedule_first | config_first
    schedule_timeout: 3s
    retry_max: 5
    retry_interval: 3s
```

- 目标 URL 中的流名会追加源推流的流键；多个目标同时接收。
- 转发/回源失败按 `retry_max`、`retry_interval` 重试；发布者停止或替换会结束当前中继，后续重试重新抓取新快照。
- `cluster.relay_token` 用于节点间中继的 HMAC 流键标记，配合 `analyze.cluster_dedup` 让接收节点跳过重复分析；该 Token 不会出现在 URL、日志或状态输出中，可热更新。
- 可选的 `cluster.peers` 让节点间交换租户配额用量和最近的 AI 事件；`quota.scope: cluster` 时按同步周期合并各节点用量。
- 每个节点各自有管理 API/控制台端口，例如 A 用 `:8090`、B 用 `:8091`、C 用 `:8092`（同机测试时需错开全部媒体端口）。

## WebRTC 与网络

- 集群中继不承载 WebRTC 媒体；WebRTC 观众直接连接节点，需要开放各节点的 UDP `webrtc.udp_port_range` 或配置 `webrtc.candidates`。
- 转发和回源的 RTP/GB28181 由鉴权信令标记；RTSP 中继不带分析去重标记。
- 节点间需要放通对应协议端口（SRT 默认 `:6000`、RTMP `:1935`、RTSP `:8554` 等）。

## 最佳实践

- 低延迟优先选 SRT，兼容性优先选 RTMP，摄像头接入选 RTSP/GB28181。
- 源站到中继、中继到边缘的每一跳都按发布者代隔离，避免发布者切换时的跨代数据。
- 用 `GET /api/v1/cluster/status` 和 `GET /api/v1/cluster/ai-events` 观察中继与节点状态。
- 同一流键在多个节点同时推流会形成各自独立的流；不要在源站和边缘同时推送同一条流（除非有意为之）。
- 流状态在内存中，节点重启后流需要重新推流；需要时用转发规则自动恢复。

## 相关文档

- [完整集群部署指南（英文）](cluster-guide.md)
- [集群中继运维](recipes/cluster-relay-operations.md)
- [架构概览](architecture.zh-CN.md)
- [部署指南](zh-CN/deployment.md)
