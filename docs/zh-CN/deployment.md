# 部署指南

LiveForge 是一个单二进制服务，所有模块都在同一个进程内。生产部署的核心是：使用安全起步配置（token 鉴权、随机凭据、按需启用模块）、把凭据放在环境变量或 Secret 中、在入口终止 TLS、为 WebRTC 开放 UDP 媒体端口、为 `/data` 或等价目录提供持久化存储。

> 仓库自带的 `configs/liveforge.yaml` 是本地开发示例：关闭鉴权和 TLS，控制台账号密码为 `admin/admin`。**不要原样用于公网**。生产环境请用 `liveforge init` 生成起步配置，或使用 `deploy/` 下的部署资产。

## 部署方式选择

| 环境 | 推荐方式 | 目录 |
| --- | --- | --- |
| Kubernetes | Helm Chart（推荐）或纯清单 | [`deploy/helm/liveforge/`](../../deploy/helm/liveforge/README.md)、[`deploy/k8s/`](../../deploy/k8s/README.md) |
| Linux 主机 | systemd 单元 | [`deploy/systemd/`](../../deploy/systemd/README.md) |
| Docker 主机 | 生产 Compose profile | [`deploy/compose/`](../../deploy/compose/README.md) |
| 本地评估 | 五分钟快速上手 / 本地 Compose | [quickstart.md](quickstart.md)、[`docs/recipes/docker-local.md`](../recipes/docker-local.md) |

流状态保存在内存中，数据卷不共享，所以每个数据卷只运行一个副本；需要多节点时配置集群中继（见[集群部署概览](../cluster-guide.zh-CN.md)和[集群中继运维](../recipes/cluster-relay-operations.md)）。

## 镜像与制品

- 镜像：`ghcr.io/im-pingo/liveforge:<version>`（`v*` 标签的 Release 工作流发布，包含 `linux/amd64`、`linux/arm64` 多架构）。使用前确认标签存在，优先带版本号的标签而不是 `latest`。GHCR 包需要设为 Public 才能匿名拉取，否则先 `docker login ghcr.io`。
- 示例镜像：`ghcr.io/im-pingo/liveforge-analyze-backend`、`ghcr.io/im-pingo/liveforge-asr-backend`、`ghcr.io/im-pingo/liveforge-voice-backend`、`ghcr.io/im-pingo/liveforge-dub-backend`、`ghcr.io/im-pingo/liveforge-dub-publisher`、`ghcr.io/im-pingo/liveforge-demo-publisher`、`ghcr.io/im-pingo/liveforge-chat-bot`（同一工作流发布，仅用于本地演示栈）。
- 二进制：`liveforge-linux-amd64`、`liveforge-linux-arm64`、`liveforge-darwin-amd64`、`liveforge-darwin-arm64`，附 `SHA256SUMS`、每个二进制和 `SHA256SUMS` 的 cosign 签名 bundle，以及容器镜像和源码树的 SPDX JSON SBOM。便携二进制不包含音频转码（`audiocodec`），需要音频转码时使用带标签的源码构建或 Docker 镜像。
- 镜像内以非 root 用户 UID 10001 运行，`/data` 是数据卷（录像、截图、DVR、审计日志），`/etc/liveforge/liveforge.yaml` 默认只读挂载示例配置。

校验签名（keyless cosign）：

```bash
cosign verify ghcr.io/im-pingo/liveforge:vX.Y.Z \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify-blob dist/liveforge-linux-amd64 \
  --bundle dist/liveforge-linux-amd64.bundle \
  --certificate-identity-regexp '^https://github.com/im-pingo/liveforge/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Helm（Kubernetes，推荐）

Chart 位于 `deploy/helm/liveforge/`，默认值是一份加固的起步配置：token 模式推流/播放鉴权、控制台登录和 API Bearer Token 来自 Secret、启用 RTMP/RTSP/HTTP-FLV/HLS/LL-HLS/WebRTC/SRT 监听、Prometheus 指标，以及挂载到 `/data` 的数据卷。

```bash
helm install liveforge deploy/helm/liveforge \
  --namespace liveforge --create-namespace \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=liveforge.example.com
```

读取生成的凭据：

```bash
kubectl -n liveforge get secret liveforge-credentials \
  -o go-template='console password: {{ index .data "console-password" | base64decode }}{{ "\n" }}api token: {{ index .data "api-token" | base64decode }}{{ "\n" }}'
```

本地访问管理监听器：

```bash
kubectl -n liveforge port-forward svc/liveforge 8090:8090
# 控制台：http://127.0.0.1:8090/console
```

要点：

- `defaultConfig` 与 `config` 使用 Helm `mergeOverwrite` 合并（嵌套 map 合并、列表替换），渲染为 `<release>-config` ConfigMap，并以只读方式挂载到 `/etc/liveforge/liveforge.yaml`；配置变化会触发 Pod 滚动。
- 凭据通过 `${LIVEFORGE_API_TOKEN}` 等占位符引用环境变量，变量来自 `<release>-credentials` Secret 或 `secrets.existingSecret`（键为 `api-token`、`console-password`、`publish-secret`、`subscribe-secret`）。不要把密钥写进 `config:`，用 `${VAR}` 加 `extraEnv`/`extraEnvFrom`。
- `metrics.serviceMonitor.enabled=true` 渲染 Prometheus Operator 的 ServiceMonitor（抓取 `metrics` 端口的 `/metrics`）。
- `persistence.enabled=true`（默认）挂载 PVC 到 `/data`；`ingress` 只覆盖管理 API/控制台，HTTP-FLV/HLS 流量需要单独暴露 `http-stream` 端口。
- WebRTC 媒体使用 UDP `20000-30000`（`webrtc.udp_port_range`），不在 Service 端口里；需要 hostNetwork、保留 Pod IP 的 LoadBalancer，或设置 `webrtc.candidates`。
- 默认监听是明文 HTTP，在 Ingress 终止 TLS，或在 `config` 中设置 `tls.cert_file`/`tls.key_file`。
- ConfigMap 是只读的，控制台 Apply 会返回 409；需要从控制台改配置时，用可写卷覆盖 `/etc/liveforge` 并把 `runtime.file.path` 指向它。

完整 values 表见 [Helm Chart README](../../deploy/helm/liveforge/README.md)。

## Kubernetes 纯清单（不用 Helm）

[`deploy/k8s/liveforge.yaml`](../../deploy/k8s/liveforge.yaml) 包含 Namespace、Secret、ConfigMap、PVC、Deployment、ServiceAccount 和 Service，使用与 Helm 相同的加固配置。应用前把所有 `REPLACE_WITH_*` 占位符替换为随机密钥，并确认镜像标签存在：

```bash
kubectl apply -f deploy/k8s/liveforge.yaml
kubectl -n liveforge rollout status deployment/liveforge
kubectl -n liveforge port-forward svc/liveforge 8090:8090
```

ConfigMap 只读，修改后需要滚动 Deployment。详见 [`deploy/k8s/README.md`](../../deploy/k8s/README.md)。

## systemd（Linux 主机）

[`deploy/systemd/`](../../deploy/systemd/liveforge.service) 提供加固的 `liveforge.service`、环境变量示例和配置示例：

1. 安装二进制到 `/usr/local/bin/liveforge`（`liveforge version` 验证）。
2. 创建 `liveforge` 系统用户和 `/etc/liveforge`、`/var/lib/liveforge` 目录。
3. 把 `liveforge.env.example` 安装为 `/etc/liveforge/liveforge.env`（`0600`），把 `liveforge.yaml.example` 安装为 `/etc/liveforge/liveforge.yaml`（`0640`，root:liveforge），替换所有 `REPLACE_WITH_*` 值。
4. 用 `liveforge doctor -c /etc/liveforge/liveforge.yaml --skip-ports` 预检后安装并启动单元：

```bash
sudo install -m 0644 deploy/systemd/liveforge.service /etc/systemd/system/liveforge.service
sudo systemctl daemon-reload
sudo systemctl enable --now liveforge
systemctl status liveforge
journalctl -u liveforge -f
```

单元以非特权用户运行、空能力集、`ProtectSystem=strict`（只有 `/var/lib/liveforge` 和 `/var/log/liveforge` 可写）、`StateDirectory=liveforge` 自动创建数据目录。`systemctl reload liveforge` 发送 SIGHUP 触发配置刷新。示例配置默认不启用 TLS，便于放在反向代理后面；需要直接提供 TLS 时设置 `tls.cert_file`/`tls.key_file` 或 `tls.auto: true`。配置文件归 root 所有，控制台 Apply 会返回 409，修改文件后执行 `systemctl reload liveforge`。详见 [`deploy/systemd/README.md`](../../deploy/systemd/README.md)。

## 生产 Docker Compose

[`deploy/compose/`](../../deploy/compose/docker-compose.yaml) 是单节点加固 profile：使用发布镜像、非 root UID 10001、只读根文件系统、丢弃全部 capabilities、`no-new-privileges`，只有 `/tmp` 和 `/data` 可写，并用 `liveforge doctor --skip-ports` 作为健康检查。

```bash
cd deploy/compose
cp .env.example .env
chmod 600 .env
# 替换 .env 中所有 REPLACE_WITH_* 值（例如 openssl rand -hex 24）
docker compose pull
docker compose up -d
curl http://127.0.0.1:8090/api/v1/server/health
```

`liveforge.yaml` 只读挂载，控制台 Apply 返回 409；修改后 `docker compose restart liveforge`，或 `docker kill -s HUP liveforge` 只刷新配置。录像、截图、DVR、审计日志写入 `/data`（命名卷 `liveforge-data`）。TLS 在 8090 前的反向代理终止，或在配置中设置证书并挂载进容器。WebRTC 的 UDP `20000-30000` 默认未发布，需要时在 compose 文件中取消注释。详见 [`deploy/compose/README.md`](../../deploy/compose/README.md)。

## 生产检查清单

- [ ] 用 `liveforge init` 或 `deploy/` 资产生成配置，不使用 `configs/liveforge.yaml` 示例配置。
- [ ] `liveforge doctor -c liveforge.yaml` 通过（端口检查在服务运行时用 `--skip-ports`）。
- [ ] 控制台密码不是 `admin`，API 配置了命名 `api.auth.tokens` 或 `api.auth.bearer_token`。
- [ ] 推流/播放鉴权开启（`auth.enabled: true`，`token` 或 `callback` 模式）。
- [ ] 在入口终止 TLS（Ingress/反向代理）或配置 `tls.cert_file`/`tls.key_file`；控制台使用 HTTPS。
- [ ] 凭据放在环境变量/Secret/`.env`（权限 0600），不提交到版本库。
- [ ] 防火墙只开放需要的端口，WebRTC 的 UDP `20000-30000` 按需开放或配置 `webrtc.candidates`。
- [ ] 数据目录（录像、截图、DVR、审计日志）在持久卷上并有备份策略。
- [ ] 指标（`:9090/metrics`）只对可信网络开放，并接入 Prometheus/Grafana。
- [ ] 按需配置通知（Slack/飞书/钉钉/企业微信/JSON）和告警规则。
- [ ] 依赖检查：`govulncheck ./...`。

## 相关文档

- [配置指南](configuration.md)
- [AI 运维指南](ai-operations.md)
- [鉴权与 TLS](../recipes/auth-and-tls.md)
- [RBAC 与审计](../recipes/rbac-audit.md)
- [运行时配置源](../recipes/runtime-config-sources.md)
- [常见问题与故障排查](faq.md)
