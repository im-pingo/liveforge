# 5 分クイックスタート

目標：LiveForge サーバーを起動し、ストリームを 1 本配信し、ブラウザーで視聴してコンソールを開きます。すべての手順はローカルのループバックアドレスのみを使います。公衆ネットワークに直接公開しないでください。

## 1. サーバーを起動する

**方法 A：リリースイメージ**（使用前にイメージタグが存在することを確認し、`latest` よりバージョン付きのリリースを選んでください）：

```bash
docker run -d --name liveforge \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

イメージはデフォルトでリポジトリのサンプル設定を使います。認証と TLS が無効で、コンソールのユーザー名とパスワードは `admin/admin` です。**公衆ネットワークに公開しないでください**。ローカルでの試用以外では方法 C か [`deploy/`](../../deploy) 配下のデプロイ資産を使ってください。

**方法 B：ソースからビルド**：

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

**方法 C：安全な初期設定**（推奨）：

```bash
./liveforge init --profile minimal -o liveforge.yaml
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
```

`init` は token モードの配信/再生認証を有効にし、コンソールパスワード、API Bearer Token、署名キーをランダム生成します（ファイル権限 `0600`）。資格情報は一度だけ表示されます。プリセットは `minimal`、`ai`、`live-commerce`、`surveillance` で、詳細は[コマンドラインツール](../recipes/cli-setup.md)を参照してください。

## 2. テストストリームを配信する

サンプル設定を使う場合（方法 A または B）：

```bash
ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
  -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
  -c:a aac -f flv rtmp://localhost:1935/live/demo
```

token 認証を有効にした場合（方法 C）は、配信トークンを RTMP URL に付けます：

```bash
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

ほかの配信プロトコルも同じストリームキーを使います：RTSP `rtsp://localhost:8554/live/demo`、SRT `srt://localhost:6000?streamid=publish:/live/demo`、WebRTC `POST http://localhost:8443/webrtc/whip/live/demo`、または `/console/publish` のブラウザー配信ワークスペース。

## 3. このストリームを視聴する

| 入口 | アドレス |
| --- | --- |
| 視聴ページ | `http://localhost:8090/watch/live/demo` |
| 埋め込みページ | `http://localhost:8090/embed/live/demo` |
| HLS | `http://localhost:8080/live/demo.m3u8` |
| HTTP-FLV | `http://localhost:8080/live/demo.flv` |
| DASH | `http://localhost:8080/live/demo.mpd` |

視聴ページと埋め込みページは公式プレイヤーを読み込み、最初に WebRTC（WHEP）を試し、失敗した場合は HLS、次に HTTP-FLV へフォールバックします。再生認証を有効にした後は、`POST /api/v1/watch/tokens` またはコンソールの「共有」ダイアログから視聴者トークンを発行し、URL に `?token=` を付けます。詳細は[視聴ページ、埋め込みページ、プレイヤー、SDK](../recipes/watch-embed-player.md)を参照してください。

## 4. コンソールを開く

`http://localhost:8090/console` を開きます（サンプル設定のユーザー名とパスワードは `admin` / `admin`。`init` は生成したパスワードを表示します）。タブは Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage、Security の順です。Recent Audit は Security 内の画面で、独立したタブではありません。URL に `?lang=zh-CN` を付けるか、ヘッダーの言語セレクターで简体中文に切り替えられ、ヘッダーのテーマボタンでダーク/ライトテーマを切り替えられます。

- **Streams** でストリームを選択すると、プレビュー、コーデック情報、トレンドグラフ、イベントタイムラインを確認できます。
- ストリームの **共有** ボタンから視聴/埋め込み URL と視聴者トークンを取得できます。
- `/console/publish` ではブラウザーのカメラとマイクを使って WHIP、SIP、GB28181 で配信できます。
- 設定ソースが書き込み可能な場合、**Config** でランタイム設定の変更を検証して適用できます。

## 5. AI パイプラインを試す（オプション）

`examples/ai-backends/` にはリファレンススタックがあります。LiveForge が外部分析バックエンドと双方向音声バックエンドに接続し、合成ストリームを `live/demo` へループ配信するサンプルパブリッシャーも付属します：

```bash
cd examples/ai-backends
cp .env.example .env
docker compose up -d --build
```

`http://localhost:8090/console/ai` を開くと、モデレーションキュー、文字起こし、分析セッション、音声通話、クォータ、プライバシー同意を確認できます。このスタックはローカル開発専用です。詳細は[参考 AI バックエンド例](../recipes/ai-backend-examples.md)と[コンソール AI ワークスペース](../recipes/console-ai-operations.md)を参照してください。

## 次のステップ

- **デプロイ**：[Helm Chart](../../deploy/helm/liveforge/README.md)、[Kubernetes マニフェスト](../../deploy/k8s/README.md)、[systemd](../../deploy/systemd/README.md)、[本番 Compose](../../deploy/compose/README.md)、および[デプロイガイド](../zh-CN/deployment.md)（简体中文）
- **セキュリティ強化**：[認証と TLS](../recipes/auth-and-tls.md)、[RBAC と監査](../recipes/rbac-audit.md)、[セキュリティポリシー](../../SECURITY.md)
- **設定**：[ランタイム設定ソース](../recipes/runtime-config-sources.md)、[設定ガイド](../zh-CN/configuration.md)（简体中文）
- **通知**：[Webhook 通知](../recipes/notifications.md)（Slack、Feishu、DingTalk、WeCom、汎用 JSON）
- **移行**：[SRS/MediaMTX からの移行](../migrate-from-srs-mediamtx.md)
- **トラブルシューティング**：[FAQ](../faq.md)
