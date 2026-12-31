# AI 运维指南

LiveForge 把 AI 当作**外置能力平面**：服务器是媒体总线、策略点和控制面；模型、ASR、视觉、LLM 和 TTS 都在进程之外运行。所有 AI 模块默认关闭、容量有界，并且不会阻塞媒体路径。服务器只处理编码后的帧，不内置模型运行时。

## 模块总览

| 模块 | 作用 | 外部依赖 | 主要配置 | 英文操作手册 |
| --- | --- | --- | --- | --- |
| `analyze` | 把 GOP 对齐的分析窗口以 HTTP 任务或 WebSocket 流发给外部后端，收回有界事件 | HTTP/WebSocket 分析后端 | `analyze.*`、`analyze.mode` | [analysis](../recipes/analysis-backend.md)、[streaming](../recipes/analyze-streaming.md)、[sampling](../recipes/analyze-sampling.md) |
| `capture` | 从直播流截 JPEG 快照、切 fMP4 片段、回看片段 | 快照需要 `ffmpeg` | `capture.*`、`capture.storage` | [capture](../recipes/media-capture.md)、[storage](../recipes/artifact-storage.md) |
| `moderation` | 基于分析事件的有序规则、审核队列、推流方踢出、观众侧静音/截断/垫片 | `analyze` | `moderation.*`、`stream.delay_ms` | [moderation](../recipes/moderation.md)、[pre-air](../recipes/pre-air-moderation.md) |
| `transcript` | 每路流的滚动转写、时间/文本过滤、WebVTT/SRT 输出、AI 摘要与章节、可选持久化 | 无 | `transcript.*` | [transcript](../recipes/transcript.md) |
| `voiceai` | SIP 通话与外部双工语音后端之间的语音桥接 | SIP 网关、WebSocket 后端；G.722/Opus 需要 `audiocodec` | `voiceai.*` | [voice AI](../recipes/voice-ai-bridge.md) |
| `chat` | 每路流的观众聊天 WebSocket（点赞、机器人/系统消息、置顶商品卡片）、聊天 token、外置审核与 `on_chat_message` 事件 | 可选的 HTTP 审核/机器人后端 | `chat.*` | [viewer chat](../recipes/viewer-chat.md) |
| `quota` | 有序租户限额与滚动成本指标 | 无 | `quota.*` | [tenant quotas](../recipes/tenant-quotas.md) |
| `privacy` | PII 脱敏、每路流的 AI 同意记录与持久化 | 无 | `privacy.*` | [privacy](../recipes/privacy-controls.md) |
| `aigc` | 流级 AIGC 标识：声明、EU AI Act 第 50 条披露模板、GB 45438 附录 E 元数据导出、关键帧 SEI 注入、入站 SEI 与 C2PA 检测、清单元数据 | 无 | `aigc.*` | [AIGC labeling](../recipes/aigc-labeling.md) |
| `alarm_enrich` | GB28181 告警 → 直播通道 → 快照/片段 → 增强事件 | `gb28181`、`capture` | `alarm_enrich.*` | [alarm enrichment](../recipes/alarm-enrichment.md) |

## 分析（analyze）

- **任务模式**（`analyze.mode: jobs`）：把有界 JSON 任务 POST 给 HTTP 后端；视频窗口从关键帧开始，到 `interval` 后的下一个关键帧结束，携带编码帧和序列头。
- **流模式**（`analyze.mode: stream`）：每个会话保持一条 WebSocket，发送 `start` 和 `type: "window"` 消息，接收 `type: "events"`；断线按 1s→30s 退避重连，发送队列有界，过载时丢弃最新窗口。
- **会话**：可在推流时自动启动、由告警/审核事件触发（`analyze.triggers`），或通过 `POST /api/v1/analyze/sessions`（`analyze:write`）及 MCP 工具手动启动；`analyze.max_sessions_per_stream` 默认 4，超限返回 409。
- **采样与格式**：`sampling: keyframes` 或 `fps:N`；`format: jpeg` 通过外部 `ffmpeg` 把采样帧转成 JPEG；`audio_format: pcm16k` 转 16 kHz 单声道 PCM；`vad: true` 丢弃静音音频窗口。
- **集群去重**（`analyze.cluster_dedup`，默认开）：RTMP/SRT 中继携带 HMAC 流键标记，RTP/GB28181 由鉴权信令标记，接收节点识别后跳过分析，避免源站和边缘重复分析。RTSP 中继不标记。
- 状态：`GET /api/v1/analyze/status`（`server:read`）报告队列深度、丢弃窗口、重连、配额/同意跳过数。

## 截图与证据（capture / alarm_enrich）

- **快照**：用 GOP 缓存里最新的关键帧（或下一个关键帧），经外部 `ffmpeg` 解码成一张 JPEG（H.264/H.265）。
- **片段**：进程内把编码帧重封装为 fMP4，带 GOP 预卷，从关键帧开始，在请求时长后的下一个 GOP 边界结束；AAC/MP3/Opus 音频直接拷贝，其他音频省略并标记。
- **回看片段**：接受 `from`/`to`（RFC 3339 墙钟时间或媒体 DTS），重封装重叠的 DVR 分片。
- 产物按数量、大小、年龄和单次超时限制，通过 `GET /api/v1/captures/{capture_id}/content`（`streams:read`）读取；`capture.storage: s3` 上传到 S3 兼容桶。
- **告警增强**：GB28181 告警与上报设备的直播通道关联，抓取快照（可选片段），附上最近分析事件，发出 `on_alarm_enriched`。

## 审核（moderation）

- 有序规则按事件类型、标签集合和最小置信度评估；`moderation.policies` 可以按房间覆盖顶层规则，第一个匹配的模式生效。
- 命中项默认 `open`，经 `acknowledged`、`resolved` 流转；审核人是已认证的主体。`POST /api/v1/moderation/reviews/{hit_id}`（`moderation:review`，审计）支持确认、解决、重新打开、清除（`DELETE`，`?confirm=erase_all` 清除全部）。
- 动作：`kick` 只断开产生被分析窗口的推流方；`mute` 用预编码静音帧替换观众侧音频；`cut` 从窗口起点丢弃到窗口结束后的第一个关键帧；`slate` 断开推流方并播放 `moderation.slate_stream`；`blur` 需要解码，进程内不实现。
- `stream.delay_ms`（0–60000，默认 0）让观众输出落后直播边缘，给分析和审核留出反应时间；分析、审核、录像、DVR 仍然直播。
- 命中文本在保存前经过隐私脱敏。

## 转写与观众侧文本（transcript / 字幕 / 元数据）

- **滚动转写**：`POST /api/v1/transcripts/{stream_key}`（`transcripts:write`）或分析事件里的 `transcript` 结果按流保存；`GET` 支持 `since_ms`、`until_ms`、`q`、`limit` 或 `format=vtt`；`DELETE` 清空单路流。
- **AI 摘要与章节**：`PUT /api/v1/transcripts/insights/{stream_key}`（`transcripts:write`）保存外部生成的摘要与章节大纲（摘要 ≤16 KiB，最多 200 个按时间有序、不重叠的章节，单项 ≤24 小时）；`GET`（`streams:read`，不存在返回 404）读取，`DELETE` 只删除摘要。内容经隐私脱敏、转写同意被拒返回 403，按 `retention` 从更新时间起过期，出现在 JSON 转写查询的 `insight` 与导出中，随 `transcript.persist` 持久化。`examples/ai-backends/summarize` CLI 读取转写、调用 OpenAI 兼容模型并写回。
- **HLS 字幕轨**：`POST /api/v1/subtitles/{stream_key}`（`subtitles:write`）提交带可选 BCP-47 `language` 的字幕条目，在 `http_stream.subtitles.enabled` 时以每语言 WebVTT 轨道出现在 `master.m3u8`；`http_stream.subtitles.bridge.enabled` 会把转写结果自动写入字幕轨。
- **配音音轨**：`http_stream.dubs.enabled` 时，`<key>@dub-<language>` 伴随流作为 `EXT-X-MEDIA TYPE=AUDIO` 音轨提供。
- **烧录字幕**：`http_stream.subtitles.burn_in` 用外部 `ffmpeg`（libass + libx264）按需渲染第二个 HLS 变体。
- **定时元数据**：`POST /api/v1/metadata/{stream_key}`（`metadata:write`）写入 fMP4 `emsg`，并通过 WebRTC DataChannel `liveforge.metadata` 发送；`http_stream.metadata.bridge.enabled` 可把分析事件自动转换为元数据。

## 语音 AI（voiceai）

- 入站通话匹配 `voiceai.stream_pattern` 时发布为流并建立桥接；出站通过 `POST /api/v1/voiceai/calls`（`voiceai:call`，审计）拨号，目标需匹配 `voiceai.outbound.allowlist` 并受限流。
- 协议：默认 `liveforge` 协议交换二进制 PCM16（8/16/24 kHz）；`voiceai.protocol: twilio` 使用 Twilio Media Streams JSON（8 kHz μ-law），并提供自鉴权的 Twilio 兼容挂断端点。
- 编解码：G.711 纯 Go；G.722 和 Opus 在 `audiocodec` 构建中经 FFmpeg 编解码并重采样。
- 控制：能量 VAD、打断清除播放、SIP INFO DTMF、播放回执（`mark`）、REFER 转接、后端断线重连（`"resume": true`）。
- 录音：桥接速率的 16-bit PCM WAV，可本地或 S3 归档，再提交给 HTTP ASR；`recording.duplex: true` 录双声道；转写结果写入 transcript 模块。
- AI 告知：`voiceai.aigc_notice` 在后端 `start` 消息中转发提示文本，并可选播放预录的 8/16/24 kHz 单声道 WAV。

## 配额、隐私与 AIGC 标识

- **配额**（`quota`）：按流键 glob 有序匹配租户，第一个匹配生效。并发推流/订阅在协议层拒绝；手动分析会话和出站语音呼叫返回 429；自动会话跳过并计数；截图产物按滚动窗口字节数限制。`GET /api/v1/quota/status` 报告用量。`quota.scope: cluster` 时节点间通过 `cluster.peers` 交换用量。
- **隐私**（`privacy`）：自定义 RE2 规则加内置 `email`、`credit_card`、`ipv4`、`phone`，命中替换为 `[redacted:name]`，应用于转写文本和审核命中文本。每路流可为 `analyze`、`transcript`、`recording` 记录同意/拒绝；未记录时遵循 `privacy.consent.default`。脱敏是基于规则的最佳努力，不是命名实体识别。
- **AIGC 标识**（`aigc`）：推流参数（`aigc=1` 及可选的 `aigc_label`、`aigc_generator`、`aigc_provider`、`aigc_content_id`、`aigc_template`、`aigc_disclosure` 和 GB 45438 字段覆盖）或 `PUT /api/v1/aigc/streams/{stream_key}`（`aigc:write`，审计）声明；`GET /api/v1/aigc/templates` 列出 `eu-ai-act-art50` 等模板（作为起点，不构成合规保证）；`aigc.format` 选择原生 `liveforge` 信封或按 GB 45438-2025 附录 E 形状的 `AIGC` 七字段对象（`gb45438`，写入 SEI、fMP4 `urn:liveforge:aigc:gb45438:2025` `emsg`、HLS 属性、录像 sidecar 与截图产物，标准原文未核实，不构成合规认证）；关键帧注入 H.264/H.265 SEI；入站 SEI（LiveForge 信封或任意 UUID 下的 GB 45438 文档）与 C2PA 清单存在性（`inbound_c2pa`，不解析不校验）暴露到流状态与 `on_aigc` 事件；HLS 清单带 `CLASS="com.liveforge.aigc"` 的 `EXT-X-DATERANGE` 和 `EXT-X-SESSION-DATA`；fMP4 带 `urn:liveforge:aigc:2026` 或 `urn:liveforge:aigc:gb45438:2025` `emsg`；烧录字幕的 AIGC cue 附带披露文本。

## 观众聊天（chat）

- 观众通过 `GET /chat/{stream_key}` 加入房间；`chat.access: open` 直接加入，`signed` 需要 `POST /api/v1/chat/tokens`（`streams:read`）签发的 `chat` token（`?token=`）。帧类型：客户端 `message` 与 `like`，服务器 `welcome`、`message`、`delete`、`product`、`likes`、`error`。
- 消息依次经过令牌桶限流、UTF-8/长度校验、`blocked_words`、外置审核端点（失败按 `moderation.fail_open` 处理）和 `privacy` 脱敏后广播。接受的观众消息发出 `on_chat_message` 事件（opt-in：`events` 为空的上报端点不会收到）。
- 管理接口：`GET /api/v1/chat/status`、`GET /api/v1/chat/streams/{stream_key}`、`POST /api/v1/chat/streams/{stream_key}`（`chat:write`，机器人/系统消息）、`DELETE /api/v1/chat/messages/{message_id}`（`chat:moderate`，审计）、`PUT`/`DELETE /api/v1/chat/products/{stream_key}`（`chat:write`）。详见 [观众聊天](../recipes/viewer-chat.md)。

## 控制面：REST、MCP 与通知

- 每个 AI 能力都有 REST 管理端点，权限见[README 的 AI 架构与能力](../../README.zh-CN.md#ai-架构与能力)和 [OpenAPI](../api/openapi.yaml)。
- MCP 控制面在管理监听器的 `POST /mcp`（协议 2026-07-28，无状态 Streamable HTTP），复用管理 Bearer Token 和控制台会话；工具集按认证主体裁剪，破坏性操作需要 input-required 确认并写入审计。详见 [MCP 控制面](../recipes/mcp-control-plane.md)。
- 通知：`notify.http.endpoints` 支持 `json`、`slack`、`feishu`、`dingtalk`、`wecom` 模板及平台签名；`POST /api/v1/notify/test` 发送一次性测试事件；控制台 Config → Notifications 可编辑和测试。支持事件：`on_publish`、`on_publish_stop`、`on_subscribe`、`on_subscribe_stop`、`on_stream_create`、`on_stream_destroy`、`on_publish_alive`、`on_subscribe_alive`、`on_stream_alive`、`on_analysis`、`on_alarm`、`on_alarm_enriched`、`on_dtmf`、`on_moderation`、`on_aigc`、`on_highlight`、`on_chat_message`（opt-in，需显式订阅）。详见 [Webhook 通知](../recipes/notifications.md)。

## 已知边界

- 按设计不内置模型、解码器或推理运行时。
- 脱敏基于正则；图像和音频不做脱敏。
- 转写和同意记录在内存中、按进程保存（可选用 file/S3 持久化）。
- 集群分析去重已实现；跨节点事件聚合通过 `GET /api/v1/cluster/ai-events` 合并最近事件。
- 输出侧审核实现 `mute`、`cut`、`slate`（配合 `stream.delay_ms`），不实现需要解码的 `blur`。

## 相关文档

- [控制台指南](console.md)
- [配置指南](configuration.md)
- [AI 架构与能力（README）](../../README.zh-CN.md#ai-架构与能力)
- [参考 AI 后端示例](../recipes/ai-backend-examples.md)
- [AI 指标](../recipes/ai-metrics.md)
- [可观测性：QoE、指标、Grafana、追踪与日志](../recipes/observability.md)
- [AI 数据持久化](../recipes/ai-data-persistence.md)
