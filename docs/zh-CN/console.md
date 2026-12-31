# 控制台指南

控制台由管理监听器（`api.listen`，默认 `:8090`）提供，地址为 `http://<host>:8090/console`。英文是源语言，简体中文可通过顶栏语言选择器或 `?lang=zh-CN` 切换；顶栏主题按钮在深色和浅色之间切换。语言偏好是唯一写入浏览器存储的设置，草稿和凭据不会保存在浏览器存储中。

首次登录时控制台会显示入门引导：提示修改默认密码、检查鉴权与 TLS、推第一条流、生成观众 Token 等，完成后可收起。

## 标签页与分组

标签页依次为 **Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage、Security**。Recent Audit 位于 Security 内，不是单独的标签页。界面按 Workspace（Streams、GB28181、SIP Calls、Storage）、AI（AI Operations）、Operations（Cluster）、System（Config、Security）分组。

控制台所有操作都按当前登录角色（viewer / operator / admin）控制可用性；只读角色看不到写操作，或按钮处于禁用状态。

## Streams（流）

- 实时流列表：状态、编解码、码率、帧率、观众数，以及按需音频转码任务（`源 → 目标`、状态、订阅数、错误信息）。
- 展开选中行后显示预览播放器、GOP 缓存信息和 60 秒趋势图（码率、视频帧率、音频帧率、GOP 时长、订阅数、观众延迟、AI 事件），以及该流的统一事件时间线（最近事件和脱敏后的载荷摘要）。
- 预览播放器支持 HTTP-FLV、WS-FLV、HTTP-TS、FMP4、HLS、DASH、WebRTC realtime、WebRTC Live；HLS 有字幕轨时提供字幕选择（默认关闭）。
- 行内操作包括预览、分享、踢掉推流方、删除流（需要相应权限）。**分享**对话框提供观看地址、嵌入 iframe 代码和一小时有效的观众 Token。
- 在 Streams 的搜索/过滤框中可以按流键筛选。

## 发布工作区（`/console/publish`）

浏览器摄像头/麦克风发布工作区，支持三种方式：

- **WHIP / WebRTC**：标准 WHIP 推流。
- **SIP**：需要 H.264 加上所选的 PCMA/PCMU；经由临时 WHIP 源转发到本地 SIP 接收端。
- **GB28181**：需要 H.264 加 PCMA；同样经由临时 WHIP 源进入真实 GB28181 接收路径。

三种方式共用本地预览和出站统计，停止发布时同时释放采集和会话。浏览器需要支持对应编解码器，并且摄像头权限要求 HTTPS 或 localhost。SIP/GB28181 方式要求 WebRTC 模块和对应协议模块均已启用。详见[浏览器摄像头推流](../recipes/browser-camera-publishing.md)。

## AI Operations（`/console/ai`）

独立的 AI 运维工作区，从顶栏 AI Operations 进入，包含：

- **运营概览**：只读展示直播中的流、实时/独立观众数、首帧率、平均启动、卡顿比、播放错误与卡顿、最近一小时 AI 事件与事件构成、配额拒绝统计，以及按租户的 AI 计费用量（分析字节、语音秒数、截图像素）；并列出最近 15 分钟按实时观众排序的前 10 路流 QoE。所有角色（含 viewer）都可只读查看。
- **审核队列**：open / acknowledged / resolved 状态流转，支持确认、解决、重新打开、清除，以及快照/切片证据预览。
- **最近截图**：带鉴权的内容链接。
- **转写实时视图**：可选的自动跟随。
- **观众聊天**：房间与消息计数、按流键加载房间并查看历史消息、发送机器人/系统消息、置顶或取消商品卡片、删除消息（需要相应权限，删除会记入审计）。
- **分析会话**：启动与停止会话。
- **语音 AI 通话**：拨号与挂断。
- **租户配额**：用量与拒绝统计。
- **隐私授权**：加载、保存、撤回、清除每路流的 AI 同意记录。

隐藏或会话过期时轮询会自动停止。详见[控制台 AI 工作区](../recipes/console-ai-operations.md)。

## Config（配置）

- 显示完整的脱敏生效配置/期望配置文档、版本化 JSON Schema 和可编辑的 YAML 编辑器（保留注释）。
- **校验**：只做只读校验，不展开服务端环境变量，拒绝未知字段。
- **应用并刷新**：源可写时通过文件、HTTP/HTTPS、Consul 或 Redis 写入；使用 `If-Match` 检测并发修改，冲突时返回 409。只读源返回 409。
- **历史与回滚**：当前进程内最多保留 32 份文档/16 MiB，重启后清空。
- **通知**：Notifications 区域维护 `notify.http.endpoints` 列表（地址、格式、事件、密钥、重试、超时），支持逐条测试和表单测试，并给出告警规则示例。详见 [Webhook 通知](../recipes/notifications.md)。

## GB28181、SIP Calls、Storage、Security

- **GB28181**：设备、通道、会话管理，实时点播/回放/PTZ/告警，语音广播与级联状态，以及本地协议测试台（模拟设备环回）。
- **SIP Calls**：SIP 网关通话列表、拨号、详情、挂断，以及 SIP 协议测试台。
- **Storage**：录像元数据、下载、在线播放、删除；DVR 会话与存储状态、在线 HLS 预览。
- **Security**：安全态势（鉴权、TLS、Token、API 密钥、MFA 与 OIDC 状态）、RBAC 与审计；自助创建/撤销 API 密钥（创建时一次性显示 Token），注册并激活 TOTP MFA、显示恢复码、停用 MFA；Recent Audit 支持过滤和 NDJSON 导出。

## 键盘与无障碍

- 所有交互控件都有可见的键盘焦点样式；标签页、对话框和表单使用语义化标签。
- 表格、图表和状态徽标带有文本替代信息；主题切换与语言切换在登录页同样可用。
- 窄屏下布局会折叠为单列导航和可滚动表格。

## 相关文档

- [AI 运维指南](ai-operations.md)
- [配置指南](configuration.md)
- [RBAC 与审计](../recipes/rbac-audit.md)
- [控制台 AI 工作区](../recipes/console-ai-operations.md)
- [观看页、嵌入页、播放器与 SDK](../recipes/watch-embed-player.md)
- [可观测性：QoE、指标、Grafana、追踪与日志](../recipes/observability.md)
