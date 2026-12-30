# 架构概览

本文是 LiveForge 服务架构的中文概览，完整的英文分析见 [architecture.md](architecture.md)（模块边界、数据流、GOP 缓存、RingBuffer、转发、转码与生命周期）。本文按当前源码整理，不是新的接口规范。

## 一句话概括

LiveForge 是单进程、模块化的 Go 直播流服务器。不同协议的输入先统一解码为 `AVFrame` 并写入同一个 `Stream`；各输出协议从该流读取、封装或按需转码。协议互通依赖于所有模块共享 `core.StreamHub` 和 `core.Stream`，而不是为每对协议写适配器。

```mermaid
flowchart LR
    P[RTMP / RTSP / SRT / WHIP / GB28181] --> I[协议接入模块]
    I --> F[统一 AVFrame]
    F --> H[StreamHub]
    H --> S[Stream<br/>发布者 + RingBuffer + GOP]
    S --> R[协议订阅者<br/>RTMP/RTSP/SRT/WHEP]
    S --> M[MuxerManager<br/>FLV/TS/fMP4]
    M --> HTTP[HTTP-FLV / TS / FMP4<br/>HLS / LL-HLS / DASH / WS]
    S --> T[TranscodeManager<br/>按目标音频编码共享]
    T --> R
    S --> C[集群转发 / 回源拉流]
    S --> REC[录像 / DVR]
```

## 设计原则

- **统一时钟与帧模型**：`DTS`/`PTS` 使用毫秒；载荷保留原始编码数据，不带容器头。
- **单发布者、多读者**：每个流键同时只接受一个发布者；每个消费者有自己的游标，互不消耗数据。
- **缓存与直播连续**：新订阅者先从当前发布者代的 GOP 关键帧开始回放历史，再从同一快照的游标接入直播。发布者替换会终止旧代，旧 RingBuffer 不会接到新发布者上。
- **协议状态隔离**：帧或已封装的字节可以共享；SSRC、RTP 序号、RTMP chunk 状态等连接状态仍属于各连接。
- **按需分配资源**：复用器、音频转码轨、回源拉流和转发目标在实际需要时创建，无消费者或关闭时回收。

## 模块分层

| 层 | 主要目录 | 职责 |
| --- | --- | --- |
| 进程编排 | `cmd/liveforge`、`core/server.go` | 启动、关闭、配置应用、模块顺序 |
| 核心流枢纽 | `core/stream_hub.go`、`core/stream.go` | 流的查找/创建、发布者、订阅者、缓存与统计 |
| 媒体基础 | `pkg/avframe`、`pkg/rtp`、`pkg/muxer`、`pkg/util` | 帧、RTP、FLV/TS/fMP4、RingBuffer |
| 推拉流协议 | `module/rtmp`、`rtsp`、`srt`、`webrtc`、`gb28181` | 握手、协议解析、帧封装与解封装 |
| HTTP 分发 | `module/httpstream` | 共享复用器、HLS/LL-HLS/DASH、HTTP-FLV/TS/FMP4/WS |
| 跨节点 | `module/cluster` | 转发、回源、传输注册、调度与健康检查 |
| 媒体处理 | `core/transcode_manager.go` | 按目标音频编码共享转码轨 |
| 持久化 | `module/record`、`module/dvr` | 文件录像、关键帧分段、时移索引 |
| 控制面 | `module/api`、`auth`、`notify`、`metrics` | REST/控制台、鉴权、通知、Prometheus |
| GB28181/SIP | `module/sip`、`module/gb28181`、`module/sipgateway` | SIP 信令、设备生命周期、RTP/PS 媒体 |
| AI 能力（外置） | `module/analyze`、`capture`、`moderation`、`transcript`、`voiceai`、`chat`、`quota`、`privacy`、`aigc`、`alarm_enrich` | 外置模型/后端、策略点与控制面，不阻塞媒体路径 |

协议模块之间不直接调用，而是通过 `core` 接口和 `EventBus` 通信，避免 RTMP→WebRTC、RTSP→HLS 这样的两两依赖。

## 启动与生命周期

1. 读取启动配置，创建 `core.Server`、运行时配置管理器、`StreamHub` 和 `EventBus`。
2. 按依赖顺序注册模块：`auth`、`rtmp`、`rtsp`、`httpstream`、`srt`、`webrtc`、`sip`、`gb28181`、`sipgateway`、`notify`、`cluster`、`api`、`record`、`dvr`、`metrics` 以及可选的 AI 模块。
3. `Server.Init()` 按注册顺序初始化并收集监听器和事件钩子；初始化失败时只关闭已尝试的模块并保留原始错误。
4. 正常关闭时逆序调用 `Close()`，唤醒 RingBuffer 并等待读者退出。

鉴权模块必须最先注册，因为它为后续协议的推流/播放事件安装同步钩子。

## 关键对象

- **StreamHub**：按流键管理 `Stream` 的创建、查找、销毁与空闲回收。
- **Stream**：持有当前发布者代（generation）、GOP 缓存、RingBuffer、订阅者和统计信息。
- **AVFrame**：统一的音视频帧，包含 `DTS`/`PTS`、关键帧标记、编解码参数和原始载荷。
- **GOP 缓存**：从关键帧开始的有界 GOP，供新订阅者、转发、录像、DVR、截图等快速启动。
- **RingBuffer**：无锁 SPMC 环形缓冲，每个读者独立游标；被覆盖时读者会看到 overwrite 并需要按协议语义恢复。
- **MuxerManager / SharedBuffer**：为 HTTP 输出（FLV/TS/fMP4/HLS/LL-HLS/DASH）共享封装结果，避免每个观众重复封装。
- **TranscodeManager**：按目标音频编码共享转码轨（`audiocodec` 构建），源与目标编码一致时零开销直通。

## 数据流要点

- **接入**：各协议模块解析网络数据并转换为 `AVFrame`，写入当前发布者代的 `Stream`。
- **序列头与缓存**：写入路径维护序列头和 GOP 缓存；新订阅者从当前代的启动快照（序列头 + GOP 回放 + 直播游标）开始，避免等待下一个关键帧。
- **输出**：RTMP/RTSP/SRT/WHEP 等协议订阅者直接读取 RingBuffer；HTTP 输出通过 MuxerManager 共享复用结果；HLS/LL-HLS/DASH 在序列头就绪后开始分段。
- **覆盖恢复**：环形缓冲被覆盖时，各输出按协议语义丢弃不连续数据并恢复到直播点；HLS/LL-HLS/DASH 产生一次 discontinuity，视频等待关键帧，纯音频立即恢复。
- **集群**：转发和回源拉流都绑定到发布者代，使用原子启动快照，不会把新发布者的第一帧泄漏给旧中继。
- **录像/DVR**：独立的读者，从当前代快照开始写入；DVR 同时维护时移索引。

## 性能与容量关注点

- 内存主要由 GOP 缓存（帧数、时长、字节数上限）、RingBuffer 大小和每流复用器/转码轨决定。
- 慢消费者通过 EWMA 延迟检测和渐进丢帧保护；WebRTC 使用 GCC 拥塞控制。
- 关键指标：订阅者数、码率/帧率、GOP 时长、丢帧、覆盖次数、转码任务、AI 队列深度与丢弃窗口。
- 仓库中的基准测试是回归证据，不是部署容量承诺。

## 当前实现边界

- 进程内不运行模型、解码器或推理运行时；AI 通过外置后端。
- `blur` 审核动作需要解码，进程内不实现；支持 `mute`、`cut`、`slate` 与 `stream.delay_ms` 播前延迟。
- 转写与同意记录默认在内存中、按进程保存（可选用 file/S3 持久化）。
- WHIP 遵循 RFC 9725，WHEP 遵循 draft-ietf-wish-whep-05；ICE restart、`Link rel="ice-server"` 和 answer 之后的服务端 trickle 未实现。
- Media over QUIC 和 C2PA 直播视频签名仅在观察列表中；`aigc` 模块只检测入站关键帧 SEI 中是否存在 C2PA 清单，不签名也不校验。

## 代码导航

完整章节（核心对象模型、发布数据流、GOP 缓存、RingBuffer、MuxerManager、各输出路径、集群转发与回源、音频转码、慢消费者、事件与鉴权、录像/DVR/通知/监控、配置边界、验证命令）见英文 [architecture.md](architecture.md)。

## 相关文档

- [集群部署概览](cluster-guide.md)
- [配置指南](zh-CN/configuration.md)
- [AI 运维指南](zh-CN/ai-operations.md)
- [技术风险](../docs/TECHNICAL-RISKS.md)
