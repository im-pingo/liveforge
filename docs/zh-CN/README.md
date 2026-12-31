# LiveForge 中文文档

本目录是 LiveForge 的主要中文指南，按 **快速上手（Quickstart）/ 指南（Guides）/ 操作手册（Recipes）/ 参考（Reference）/ 概念（Concepts）** 五段组织。操作手册（`docs/recipes/`）目前以英文维护，中文指南在需要细节时直接链接过去。项目总览见中文 [README.zh-CN.md](../../README.zh-CN.md)，英文原版见 [README.md](../../README.md)，完整英文文档索引见 [docs/README.md](../README.md)，日文文档见 [docs/ja/README.md](../ja/README.md)。

## 快速上手（Quickstart）

| 文档 | 内容 |
| --- | --- |
| [五分钟快速上手](quickstart.md) | Docker 或源码启动、推流、观看页、控制台 |
| [日本語クイックスタート](../ja/quickstart.md) | 五分钟上手的日文版 |
| [命令行工具](../recipes/cli-setup.md) | `liveforge init` 预设、`doctor` 预检、`token` 签发（英文） |
| [本地 Docker Compose](../recipes/docker-local.md) | 从源码构建或使用发布镜像（英文） |
| [RTMP 播放排查](../recipes/rtmp-to-hls.md) | 首条流、预览端口、浏览器播放问题（英文） |

## 指南（Guides）

| 文档 | 内容 |
| --- | --- |
| [部署指南](deployment.md) | Helm、Kubernetes 清单、systemd、生产 Compose、生产检查清单 |
| [控制台指南](console.md) | 八个标签页、AI 工作区、发布工作区、中文界面、主题、权限 |
| [配置指南](configuration.md) | 启动配置、运行时配置源、校验与应用、环境变量展开、常用配置段 |
| [AI 运维指南](ai-operations.md) | 外置分析、截图/切片、审核、转写、语音 AI、配额、隐私、AIGC 标识、MCP、通知 |
| [从 SRS/MediaMTX 迁移](migrate-from-srs-mediamtx.md) | 端口、URL、配置、鉴权映射与迁移步骤 |

## 操作手册（Recipes）

英文原文位于 [`docs/recipes/`](../recipes/)，按领域分组：

| 领域 | 操作手册 |
| --- | --- |
| 部署与配置 | [运行时配置源](../recipes/runtime-config-sources.md)、[鉴权与 TLS](../recipes/auth-and-tls.md)、[RBAC 与审计](../recipes/rbac-audit.md)、[审计导出到 SIEM](../recipes/audit-siem.md)、[Kubernetes Operator](../recipes/kubernetes-operator.md)、[源码构建](../recipes/source-build.md)、[模块开发](../recipes/module-development.md) |
| 播放与嵌入 | [观看页/嵌入页/播放器/SDK](../recipes/watch-embed-player.md)、[移动端 SDK 与原生客户端](../recipes/mobile-sdk.md)、[内容保护](../recipes/content-protection.md)、[多画面布局合成](../recipes/multicamera-layout.md)、[浏览器摄像头推流](../recipes/browser-camera-publishing.md)、[HLS 字幕](../recipes/hls-subtitles.md)、[翻译字幕](../recipes/translated-subtitles.md)、[配音音轨](../recipes/dub-audio-renditions.md)、[烧录字幕](../recipes/burned-subtitles.md)、[fMP4 定时元数据](../recipes/timed-metadata.md)、[WebRTC DataChannel 元数据](../recipes/webrtc-datachannel-metadata.md) |
| 录像与运维 | [录像与 DVR 管理](../recipes/recording-dvr-management.md)、[回放库与分享链接](../recipes/replay-library.md)、[SIP 网关](../recipes/sipgateway-management.md)、[SIP/GB28181 协议测试台](../recipes/protocol-test-lab.md)、[集群中继运维](../recipes/cluster-relay-operations.md)、[多目的地转推](../recipes/restream.md)、[排播与 EPG](../recipes/playout.md)、[多租户计费](../recipes/billing.md)、[Webhook 通知](../recipes/notifications.md)、[可观测性](../recipes/observability.md) |
| AI 能力 | [外置分析后端](../recipes/analysis-backend.md)、[流式分析会话](../recipes/analyze-streaming.md)、[分析采样](../recipes/analyze-sampling.md)、[截图与切片](../recipes/media-capture.md)、[产物存储](../recipes/artifact-storage.md)、[滚动转写](../recipes/transcript.md)、[审核](../recipes/moderation.md)、[播前延迟审核](../recipes/pre-air-moderation.md)、[观众聊天](../recipes/viewer-chat.md)、[弹幕桥接](../recipes/danmaku-bridge.md)、[语音 AI 桥接](../recipes/voice-ai-bridge.md)、[AI 参与者](../recipes/ai-participant.md)、[租户配额](../recipes/tenant-quotas.md)、[多租户计费](../recipes/billing.md)、[隐私控制](../recipes/privacy-controls.md)、[AIGC 标识](../recipes/aigc-labeling.md)、[AI 数据持久化](../recipes/ai-data-persistence.md)、[AI 指标](../recipes/ai-metrics.md)、[控制台 AI 工作区](../recipes/console-ai-operations.md)、[可观测性](../recipes/observability.md)、[MCP 控制面](../recipes/mcp-control-plane.md)、[MCP 网关与多 Agent 协作](../recipes/mcp-gateway.md)、[参考 AI 后端示例](../recipes/ai-backend-examples.md)、[语音 Agent 五分钟上手](../recipes/voice-agent-quickstart.md) |
| GB28181 | [GB28181 告警](../recipes/gb28181-alarms.md)、[告警增强](../recipes/alarm-enrichment.md)、[语音广播与级联](../recipes/gb28181-voice-broadcast-cascade.md) |
| 验证 | [协议输入防护](../recipes/protocol-input-safety.md)、[Loop 执行器](../recipes/loop-executor.md)、[项目验证](../recipes/project-verification.md)、[发布验证](../recipes/release-verification.md)、[评审回归门禁](../recipes/review-regression-gate.md) |

## 参考（Reference）

| 文档 | 内容 |
| --- | --- |
| [常见问题与故障排查](faq.md) | 端口、FFmpeg、WebRTC、Apply 409、发布校验 |
| [中文 README](../../README.zh-CN.md) | 项目总览、亮点、快速开始 |
| [REST API（OpenAPI 3.1）](../api/openapi.yaml) | 管理 API 契约 |
| [配置 Schema](../config/config.schema.json) | Config 校验使用的类型化 Schema |
| [示例配置](../../configs/liveforge.yaml) | 本地开发参考（不要公网暴露） |
| [更新日志](../../CHANGELOG.md)、[贡献指南](../../CONTRIBUTING.md)、[安全策略](../../SECURITY.md) | 版本历史、参与方式、漏洞披露 |
| [开源与企业版边界](../editions.md)、[路线图](../../ROADMAP.md)、[版本发布说明](../releases.md) | 核心与商业能力的边界、已交付与计划中的能力、版本号与弃用策略 |
| [参考模式](../showcase.md)、[模块开发指南](../recipes/module-development.md) | 用现有功能构建的参考模式与模块开发（英文） |
| [Agent 清单](../../agent-manifest.json)、[llms.txt](../../llms.txt)、[llms-full.txt](../../llms-full.txt)、[AGENTS.md](../../AGENTS.md) | 面向编码 Agent 的机器可读事实 |
| [项目进度](../PROGRESS.md)、[技术风险](../TECHNICAL-RISKS.md) | 能力状态与风险记录 |

## 概念（Concepts）

| 文档 | 内容 |
| --- | --- |
| [架构概览](../architecture.zh-CN.md) | 模块边界、媒体流、启动快照、缓冲、集群中继、音频转码 |
| [集群部署概览](../cluster-guide.zh-CN.md) | 拓扑、协议选择、配置与验证 |
| [完整架构分析（英文）](../architecture.md) | 英文原文 |
| [完整集群指南（英文）](../cluster-guide.md) | 英文原文 |
| [中文 README：AI 架构与能力](../../README.zh-CN.md#ai-架构与能力) | 外置 AI 平面、模块地图、控制面 |
