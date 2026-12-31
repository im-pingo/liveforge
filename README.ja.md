<div align="center">

# LiveForge

**Go で書かれた高性能・マルチプロトコル対応のライブストリーミングサーバー**

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![CI](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml/badge.svg)](https://github.com/im-pingo/liveforge/actions/workflows/ci.yml)

[README.md](README.md)（English） · [README.zh-CN.md](README.zh-CN.md)（简体中文） · [日本語ドキュメント](docs/ja/README.md) · [中文ドキュメント](docs/zh-CN/README.md)

</div>

---

![LiveForge コンソール：Streams のリアルタイム一覧と 60 秒トレンド詳細](docs/images/console-streams.png)

LiveForge はモジュール化されたライブストリーミングサーバーで、音声・映像をリアルタイムに取り込み、リマックスして配信します。1 つのサーバーバイナリで RTMP、RTSP、SRT、WebRTC（WHIP/WHEP）、HLS、LL-HLS、DASH、HTTP-FLV、FMP4、GB28181、WebSocket ストリームをサポートします。デフォルトのビルドはネイティブ FFmpeg に依存しません。オプションの音声トランスコードには `audiocodec` ビルドタグ、CGO、FFmpeg/libav ライブラリが必要です。

## 5 分で始める

1. **サーバーを起動する**。公開イメージを使う場合（タグが存在することを確認し、`latest` よりバージョン付きのリリースを選んでください）：

   ```bash
   docker run -d --name liveforge \
     -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
     -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
     ghcr.io/im-pingo/liveforge:vX.Y.Z
   ```

   またはソースからビルドしてサンプル設定で起動します：

   ```bash
   git clone https://github.com/im-pingo/liveforge.git
   cd liveforge
   go build -o liveforge ./cmd/liveforge
   ./liveforge -c configs/liveforge.yaml
   ```

2. **テストストリームを配信する**：

   ```bash
   ffmpeg -re -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440 \
     -c:v libx264 -preset veryfast -tune zerolatency -g 50 -pix_fmt yuv420p \
     -c:a aac -f flv rtmp://localhost:1935/live/demo
   ```

3. **視聴する**。視聴ページ `http://localhost:8090/watch/live/demo` を開くか、プロトコル URL を直接使います：HLS `http://localhost:8080/live/demo.m3u8`、HTTP-FLV `http://localhost:8080/live/demo.flv`、DASH `http://localhost:8080/live/demo.mpd`。

4. **コンソールを開く**。`http://localhost:8090/console` にアクセスします（サンプル設定のユーザー名とパスワードは `admin` / `admin`）。URL に `?lang=zh-CN` を付けるか、ヘッダーの言語セレクターで简体中文に切り替えられます。

> サンプル設定 `configs/liveforge.yaml` はローカル開発専用です。認証と TLS を無効にし、開発用コンソール資格情報 `admin/admin` を使うため、公衆ネットワークに公開しないでください。ローカルでの試用以外では、`liveforge init` でトークン認証付きの設定を生成するか（下記参照）、[`deploy/`](deploy) 配下のデプロイ資産を使ってください。

手順の詳細は [5 分クイックスタート](docs/ja/quickstart.md)、よくある質問とトラブルシューティングは [FAQ](docs/faq.md) を参照してください。

## ハイライト

| | 機能 | 説明 |
|-|---------|-------------|
| 🔀 | **任意のプロトコル相互変換** | RTMP で配信して WebRTC で視聴、WebRTC で配信して HLS で視聴——どの組み合わせでも動作 |
| 🎵 | **オンデマンド音声トランスコード** | FFmpeg/libav によるプロトコル間のコーデック自動ブリッジ（AAC ↔ Opus ↔ G.711 ↔ MP3） |
| 🧠 | **外部 AI プレーン** | オプションの分析、モデレーション、文字起こし、キャプチャ、自動ハイライト、アラームエンリッチメント、SIP 音声 AI、外部モデレーションとチャットボットを備えた視聴者チャット——すべてプロセス外で動作し、上限付きで、MCP で管理され、プライバシー同意に従います |
| 📡 | **GB28181 ビデオ監視** | 完全な SIP シグナリングスタック、デバイス登録、ライブ再生、録画再生、PTZ 制御、アラーム処理、内蔵デバイスシミュレーター |
| 🌐 | **マルチプロトコルクラスター** | RTMP / SRT / RTSP / RTP / GB28181 によるオリジン-エッジ連携、HTTP スケジューラーコールバックによる動的トポロジー |
| ⚡ | **LL-HLS** | 低遅延 HLS：fMP4 パーシャルセグメント、ブロッキングプレイリストリロード（`_HLS_msn`/`_HLS_part`）、インクリメンタルプレイリスト更新 |
| 🖥️ | **Web コンソール** | 権限に応じて表示されるタブ：Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage、Security。Recent Audit は Security 内の画面で、独立したタブではありません。Workspace、AI、Operations、System でグループ化。英語と简体中文の UI、ダーク/ライトテーマ。Streams は安定した行と 4 指標のインラインスパークラインを提供。`/console/publish` は WHIP/SIP/GB28181 の配信ワークスペース。AI Operations タブはモデレーションキュー（キャプチャ/クリップの証拠付き）、自動ハイライト、文字起こしのライブビューとクロスストリーム検索、視聴者チャットルーム、分析セッション、音声通話、クォータ、プライバシー同意をカバー。Security はセルフサービスの API キーと MFA 登録を管理 |
| 🎬 | **視聴・埋め込みページ** | 共有可能な `/watch/{stream}` と `/embed/{stream}` ページ。公式 `liveforge-player.js`（WebRTC → HLS → FLV フォールバック、simulcast レイヤー選択、AIGC ラベル、QoE レポート）、視聴者トークン、Go/Python/JavaScript SDK を内蔵 |
| 🛡️ | **本番運用対応** | スロウコンシューマー保護（EWMA フレームドロップ）、GCC 輻輳制御、IP 単位レート制限、Prometheus メトリクス、Grafana ダッシュボードとアラート、OTel トレーシング、JSON 構造化ログ |

## コンソール

| Streams リアルタイム一覧と 60 秒トレンド | AI Operations ワークスペース |
| --- | --- |
| ![Streams](docs/images/console-streams.png) | ![AI Operations](docs/images/console-ai-operations.png) |

| ブラウザー配信ワークスペース（`/console/publish`） | ランタイム設定（Config） |
| --- | --- |
| ![Publish studio](docs/images/console-publish.png) | ![Config](docs/images/console-config.png) |

`http://localhost:8090/console` を開くとライブ管理コンソールを利用できます。タブは Streams、GB28181、AI Operations、Config、Cluster、SIP Calls、Storage、Security の順です。Recent Audit は Security 内の画面で、独立したタブではありません。ヘッダーの言語セレクターで简体中文に切り替えられ（`?lang=zh-CN` と同じ）、テーマボタンでダーク/ライトテーマを切り替えられます。

- **Streams**：ストリームの状態、コーデック、ビットレート、FPS、オンデマンド音声トランスコードジョブ。行を選択すると、そのストリームの直近 60 秒のトレンドグラフ（ビットレート、映像/音声 FPS、GOP 長、視聴者数、視聴者遅延、AI イベント）とイベントタイムラインが表示されます。共有ダイアログから視聴/埋め込み URL と視聴者トークンを取得できます。
- **配信ワークスペース（`/console/publish`）**：ブラウザーのカメラとマイクを使って WHIP、SIP、GB28181 で配信。ローカルプレビューと送信統計付き。
- **AI Operations（`/console/ai`）**：読み取り専用の運用概要（ライブ中のストリーム、リアルタイム/ユニーク視聴者、QoE、直近 1 時間の AI イベント、クォータ拒否、テナント別 AI 課金使用量、QoE 上位 10 ストリーム）、モデレーションキュー（確認/解決/再オープン、キャプチャとクリップの証拠、消去）、最近のキャプチャ、自動ハイライト（状態カウント、ストリーム/状態フィルター、トリガー情報とクリップリンク）、文字起こしのライブビューとクロスストリーム検索、視聴者チャット（状態カウント、ルームの読み込み、ボット/システムメッセージの送信、商品カードのピン留め/解除、メッセージ削除）、分析セッションの開始と停止、音声 AI のアウトバウンドコールとハングアップ、テナントのクォータ使用量と拒否統計、プライバシー同意の読み込み/保存/取り消し/消去。
- **Config**：マスク済みの設定とスキーマを表示し、ランタイム設定を検証して適用（バージョンチェック付き、古い場合は 409）、file、HTTP/HTTPS、Consul、Redis の設定ソースに対応。
- **Security**：セキュリティ態勢、名前付きロール付き API Token と監査イベント。セルフサービス API キー（ハッシュのみ保存、ロール/権限スコープ/テナント/有効期限を限定可能、作成時に Token を一度だけ表示）、TOTP MFA（登録、検証コードによる有効化、リカバリーコード、無効化）、OIDC 認可コード + PKCE によるコンソールシングルサインオン（`/console/oidc/login`、クレームによるロールマッピング、パスワードによる緊急ログインを維持）、テナントプリンシパル。**Storage**：録画と DVR のオンラインプレビュー、ダウンロード、削除、および完了した録画の再生共有リンク（有効期限の選択、リンクのコピー、取り消し）。

詳細は[コンソールガイド](docs/zh-CN/console.md)（简体中文）を参照してください。

## AI アーキテクチャと機能

LiveForge は AI を外部機能プレーンとして扱います。サーバーはメディアバス、ポリシーポイント、コントロールプレーンであり、モデル、ASR、ビジョン、LLM、TTS はすべてプロセス外で動作します。AI 機能はそれぞれオプションで、上限付きで、デフォルトで無効です。そのため 1 つの Go バイナリでメディア分析、コンテンツモデレーション、音声文字起こし、証拠キャプチャ、アラームエンリッチメント、音声エージェントブリッジを実現でき、モデルランタイムをプロセスやメディアパスに置きません。

- **分析（analyze）**：エンコード済みフレームをウィンドウ単位で HTTP タスクまたは WebSocket セッションとして外部バックエンドへ送信。サンプリング、ストリーム単位のセッション、クラスター重複排除、イベントトリガーセッションに対応。
- **キャプチャと証拠（capture）**：オンデマンドのキャプチャ（外部 ffmpeg で 1 キーフレームをデコード）と短いクリップ（プロセス内で fMP4 にカプセル化）。`from`/`to` 付きのクリップは保持中の DVR セグメントから切り戻し。成果物はローカルまたは S3 に保存可能。
- **自動ハイライト（highlight）**：分析、モデレーション、アラームイベントを監視し、設定されたウィンドウに従って capture の切り戻しサービスへ DVR 切り戻しクリップを要求（利用不可時はライブクリップにフォールバック）。結果は `GET /api/v1/highlights` と `on_highlight` Webhook で公開。詳細は [AI ハイライト](docs/recipes/ai-highlights.md)（英語）。
- **リプレイライブラリと共有リンク（record）**：録画と DVR は `record.storage`/`dvr.storage` で共有の `storage.s3` ストレージを利用可能。`GET /api/v1/replays` は完了した録画とアクティブな共有数を一覧表示し、`POST /api/v1/replays/shares` は `record.share` 有効時に HMAC 署名付き・期限付きの共有リンクを生成し、`DELETE /api/v1/replays/shares/{id}` で取り消します。公開 `GET /replay/{token}` と `GET /replay/{token}/media` は管理資格情報なしで再生でき、不明なトークンは 404、期限切れまたは取り消し済みは 410 を返します。詳細は[リプレイライブラリと共有リンク](docs/recipes/replay-library.md)（英語）。
- **モデレーション（moderation）**：分析バックエンドが返すイベントに基づいてルールアクションを実行——`event`、`kick`、`mute`、`cut`、`slate`。永続化されたモデレーションヒットと配信前遅延モデレーションに対応。
- **文字起こしと視聴者向けテキスト（transcript）**：ローリング文字起こし（WebVTT と SRT エクスポート、クロスストリーム全文検索 `GET /api/v1/transcripts/search`、AI 要約とチャプター `PUT/GET/DELETE /api/v1/transcripts/insights/{stream_key}`、保持期間と S3 アーカイブ）、HLS WebVTT 字幕、ダビング音声トラック、焼き込み字幕、fMP4 タイムドメタデータ、WebRTC DataChannel メタデータ。
- **音声 AI（voiceai）**：SIP 通話と双方向音声バックエンドのブリッジ。割り込み、文字起こし、AIGC 音声告知に対応。
- **視聴者チャット（chat）**：ストリームごとの WebSocket チャットルーム（`GET /chat/{stream_key}`、自己認証）。メッセージ、いいね、ボットとシステムメッセージ、ピン留め商品カード、open/signed アクセスとチャットトークン（`POST /api/v1/chat/tokens`）、外部モデレーション分類器（`chat.moderation.endpoint`）、プライバシー匿名化に対応し、`on_chat_message`（明示的な購読が必要）Webhook で外部チャットボットを起動。視聴ページはチャットがある場合にチャットパネルを表示。詳細は[視聴者チャット](docs/recipes/viewer-chat.md)（英語）。
- **クォータ、プライバシー、AIGC ラベル**：テナントクォータとコスト指標（`quota.persist` はカウンターとローリングウィンドウを `0600` JSON ファイルに永続化し再起動後に復元、`GET /api/v1/tenants` は各テナントの上限、使用量、カウンター、紐付け Token、API キーを集約）、プライバシー匿名化と同意記録、AIGC ラベル（SEI と配信パラメーター、EU AI Act 第 50 条の開示テンプレート、GB 45438-2025 附属書 E 形式の `AIGC` 7 フィールドメタデータエクスポート、インバウンド SEI と C2PA マニフェストの存在検出）。
- **マルチ宛先リストリーム（restream）**：配信を外部の RTMP、RTMPS、SRT 宛先へそのまま転送。プラットフォームプリセット（YouTube、Twitch、Facebook）、URL テンプレート、バックアップ宛先のフェイルオーバー、ダビングストリームのターゲティングに対応。テナントの `max_restream_destinations` がストリームごとの宛先数を制限。詳細は [restream](docs/recipes/restream.md)。
- **スケジュール再生と EPG（playout）**：ファイル、完了した録画、DVR セグメントを 24/7 リニアチャンネル（VOD-as-live）として編成し、外部 ffmpeg がローカル RTMP イングレスへ配信。DVR、録画、リストリーム、AI パイプラインは通常のライブストリームとして処理。JSON/XMLTV EPG と start/stop/switch 制御 API を提供。詳細は [playout](docs/recipes/playout.md)。
- **マルチテナント課金（billing）**：`billing.timezone` のカレンダー月ごとにテナント使用量を計量（配信/視聴のオンライン時間、音声 AI 通話秒数、分析バイト、キャプチャ/クリップ成果物バイト。クラスター中継トラフィックは課金対象外）し、テナントに紐付いたプランまたは `default_plan` で整数マイクロ単位（micros）で課金。プラン、デフォルトプラン、テナント紐付けはホットリロード、`enabled`、`currency`、`timezone`、`persist` は再起動が必要。`GET /api/v1/billing/status`、`GET /api/v1/billing/usage`（`period=YYYY-MM`、任意で `tenant`）、`GET /api/v1/billing/usage.csv` が請求と合計を返し、直近 12 個の締め済み月次期間を保持。`billing.persist` は現在期間の使用量と履歴を永続化。詳細は [billing](docs/recipes/billing.md)（英語）。
- **コントロールプレーン**：REST API、MCP コントロールプレーン（エージェントがストリームを検査し、監査付きで配信を制御可能）、Webhook 通知（汎用 JSON、Slack、Feishu、DingTalk、WeCom テンプレート）。

詳細は [AI 運用ガイド](docs/zh-CN/ai-operations.md)（简体中文）と [README.md の AI アーキテクチャの章](README.md#ai-architecture-and-capabilities) を参照してください。

## その他の起動方法

### リリースイメージ（Docker）

リリースワークフローは `v*` タグの完了後に、バージョン付きイメージを `ghcr.io/im-pingo/liveforge` にプッシュします（ほかにオプションの analyze/asr/voice/realtime-bot/dub/dub-publisher/demo-publisher/chat-bot サンプルイメージ）。GHCR パッケージを Public に設定すると匿名でプルできます。または先に `docker login ghcr.io` を実行してください。`latest` ではなく具体的なバージョンを使ってください。初回リリース前は [`docs/recipes/docker-local.md`](docs/recipes/docker-local.md) でローカルの Compose ビルドを利用できます。

カスタム設定を使う場合：

```bash
docker run -d --name liveforge \
  -v /path/to/liveforge.yaml:/etc/liveforge/liveforge.yaml:ro \
  -p 1935:1935 -p 8554:8554 -p 8080:8080 -p 8443:8443 \
  -p 6000:6000 -p 5060:5060/udp -p 8090:8090 \
  ghcr.io/im-pingo/liveforge:vX.Y.Z
```

イメージは非 root ユーザー（UID 10001）で実行され、データディレクトリは `/data` です。

### ソースからビルド

```bash
git clone https://github.com/im-pingo/liveforge.git
cd liveforge
go build -o liveforge ./cmd/liveforge
./liveforge -c configs/liveforge.yaml
```

> 音声トランスコードが必要な場合は、CGO と FFmpeg/libav でビルドします：
> ```bash
> CGO_ENABLED=1 go build -tags audiocodec -o liveforge ./cmd/liveforge
> ```

### 安全な初期設定を生成する

`liveforge init` が生成する設定は token モードの配信/再生認証を有効にし、コンソールパスワード、API Bearer Token、独立した HS256 キーをランダム生成します（ファイル権限 `0600`）。また選択したプリセットに必要なモジュールだけを有効にします。`liveforge doctor` は起動前に設定、セキュリティ態勢、リッスンポート、FFmpeg、S3、出力ディレクトリを事前チェックし、`liveforge token` は指定したストリームキーの配信または再生 JWT を発行します。

```bash
./liveforge init --profile minimal -o liveforge.yaml
# プリセット：minimal、ai、live-commerce、surveillance
./liveforge doctor -c liveforge.yaml
./liveforge -c liveforge.yaml
TOKEN=$(./liveforge token -c liveforge.yaml --action publish --stream live/demo)
ffmpeg -re -i input.mp4 -c copy -f flv "rtmp://localhost:1935/live/demo?token=$TOKEN"
```

`ai` プリセットは WebRTC、字幕/メタデータブリッジ、分析、モデレーション、文字起こし、キャプチャ、AIGC ラベルを追加します。`live-commerce` は SRT、ダビング、録画、DVR を追加します。`surveillance` は SIP + GB28181 に加えてキャプチャとアラームエンリッチメントを有効にします。詳細は[コマンドラインツール](docs/recipes/cli-setup.md)を参照してください。

### 配信と再生

| プロトコル | 配信 URL | 再生 URL |
| --- | --- | --- |
| RTMP | `rtmp://localhost:1935/live/stream1` | `rtmp://localhost:1935/live/stream1` |
| RTSP | `rtsp://localhost:8554/live/stream1` | `rtsp://localhost:8554/live/stream1` |
| SRT | `srt://localhost:6000?streamid=publish:/live/stream1` | `srt://localhost:6000?streamid=subscribe:/live/stream1` |
| HLS | — | `http://localhost:8080/live/stream1.m3u8` |
| LL-HLS | — | `http://localhost:8080/live/stream1.m3u8`（有効にすると自動で適用） |
| DASH | — | `http://localhost:8080/live/stream1.mpd` |
| HTTP-FLV | — | `http://localhost:8080/live/stream1.flv` |
| HTTP-TS | — | `http://localhost:8080/live/stream1.ts` |
| FMP4 | — | `http://localhost:8080/live/stream1.mp4` |
| WebRTC | `POST http://localhost:8443/webrtc/whip/live/stream1` | コンソールプレビューの WebRTC タブ |
| 視聴ページ / 埋め込みページ | — | `http://localhost:8090/watch/live/stream1` または `http://localhost:8090/embed/live/stream1` |

再生認証を有効にした後は、`POST /api/v1/watch/tokens` またはコンソールの共有ダイアログから短期間の視聴者トークンを発行し、URL に `?token=` を付けます。詳細は[視聴ページ、埋め込みページ、プレイヤー、SDK](docs/recipes/watch-embed-player.md)を参照してください。

## デプロイ

| 方法 | 説明 |
| --- | --- |
| [Helm Chart](deploy/helm/liveforge/README.md) | Kubernetes の推奨方法：Deployment、Service、Ingress、PVC、ServiceMonitor、values による設定とシークレットの上書き |
| [Kubernetes マニフェスト](deploy/k8s/README.md) | Helm を使わない単一ファイルの Deployment |
| [systemd](deploy/systemd/README.md) | Linux ホストへのインストール：強化された unit と環境ファイル |
| [本番用 Docker Compose](deploy/compose/README.md) | 読み取り専用ルートファイルシステム、非 root UID、ヘルスチェック |

1 回の GitHub リリースには、Linux（amd64/arm64）と macOS（amd64/arm64）のバイナリ、`SHA256SUMS`、各バイナリとチェックサムの cosign 署名バンドル（`.bundle`）、コンテナイメージとソースの SPDX SBOM（`*.spdx.json`）が含まれます。コンテナイメージはダイジェストに対して cosign のキーレス署名が行われます。検証コマンドは [FAQ の「リリースに含まれるもの」](docs/faq.md#what-does-a-release-contain)を参照してください。完全なデプロイ手順、本番チェックリスト、移行ガイドは[デプロイガイド](docs/zh-CN/deployment.md)（简体中文）と [SRS/MediaMTX からの移行](docs/migrate-from-srs-mediamtx.md)（英語）を参照してください。

## ドキュメント

- [日本語ドキュメント](docs/ja/README.md)（クイックスタート / ガイド / レシピ / リファレンス / コンセプト）
- [英語ドキュメント索引](docs/README.md)
- [簡体字中国語ドキュメント](docs/zh-CN/README.md)
- ガイド（简体中文）：[デプロイ](docs/zh-CN/deployment.md)、[コンソール](docs/zh-CN/console.md)、[設定](docs/zh-CN/configuration.md)、[AI 運用](docs/zh-CN/ai-operations.md)、[SRS/MediaMTX からの移行](docs/zh-CN/migrate-from-srs-mediamtx.md)、[FAQ](docs/zh-CN/faq.md)
- ガイド（英語）：[クイックスタート](docs/quickstart.md)、[FAQ](docs/faq.md)、[SRS/MediaMTX からの移行](docs/migrate-from-srs-mediamtx.md)
- レシピ（英語、`docs/recipes/`）：[ランタイム設定ソース](docs/recipes/runtime-config-sources.md)、[認証と TLS](docs/recipes/auth-and-tls.md)、[録画と DVR](docs/recipes/recording-dvr-management.md)、[リプレイライブラリと共有リンク](docs/recipes/replay-library.md)、[SIP ゲートウェイ](docs/recipes/sipgateway-management.md)、[プロトコルテストラボ](docs/recipes/protocol-test-lab.md)、[クラスターリレー](docs/recipes/cluster-relay-operations.md)、[マルチ宛先リストリーム](docs/recipes/restream.md)、[スケジュール再生と EPG](docs/recipes/playout.md)、[マルチテナント課金](docs/recipes/billing.md)、[RBAC と監査](docs/recipes/rbac-audit.md)、[SIEM への監査エクスポート](docs/recipes/audit-siem.md)、[MCP コントロールプレーン](docs/recipes/mcp-control-plane.md)、[MCP ゲートウェイとマルチエージェント連携](docs/recipes/mcp-gateway.md)、[メディア分析](docs/recipes/analysis-backend.md)、[コンソール AI ワークスペース](docs/recipes/console-ai-operations.md)、[オブザーバビリティ](docs/recipes/observability.md)、[視聴ページ/プレイヤー/SDK](docs/recipes/watch-embed-player.md)、[モバイル SDK とネイティブクライアント](docs/recipes/mobile-sdk.md)、[コンテンツ保護](docs/recipes/content-protection.md)、[Kubernetes Operator](docs/recipes/kubernetes-operator.md)、[参考 AI バックエンド](docs/recipes/ai-backend-examples.md)、[音声エージェント 5 分クイックスタート](docs/recipes/voice-agent-quickstart.md)、[Webhook 通知](docs/recipes/notifications.md)、[リリース検証](docs/recipes/release-verification.md)、[モジュール開発](docs/recipes/module-development.md) など
- リファレンス：[REST API（OpenAPI 3.1）](docs/api/openapi.yaml)、[設定スキーマ](docs/config/config.schema.json)、[サンプル設定](configs/liveforge.yaml)
- コーディングエージェント向け：[AGENTS.md](AGENTS.md)、[agent-manifest.json](agent-manifest.json)、[llms.txt](llms.txt)、[llms-full.txt](llms-full.txt)、[LiveForge Agent Skill](skills/liveforge/SKILL.md)
- ショーケースとデモ：[リファレンスパターン](docs/showcase.md)、[ローカルデモサイト](examples/demo-site/README.md)、[モジュール開発ガイド](docs/recipes/module-development.md)、[モバイル SDK とネイティブクライアント](docs/recipes/mobile-sdk.md)
- エディションとロードマップ：[オープンソースとエンタープライズの境界](docs/editions.md)、[ロードマップ](ROADMAP.md)、[リリースノート](docs/releases.md)

## コミュニティ

- コントリビューション：[CONTRIBUTING.md](CONTRIBUTING.md)
- セキュリティ脆弱性の報告：[SECURITY.md](SECURITY.md)
- 行動規範：[CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)
- バージョン履歴：[CHANGELOG.md](CHANGELOG.md)、[リリースノート](docs/releases.md)
- ロードマップ：[ROADMAP.md](ROADMAP.md)（評価中と非計画の項目を含む）。オープンソースとエンタープライズの境界：[docs/editions.md](docs/editions.md)
- 問題と提案：リポジトリの [Issue テンプレート](.github/ISSUE_TEMPLATE) からバグ報告や機能リクエストを送信
- ドキュメントの言語：[English](README.md) · [简体中文](README.zh-CN.md) · [日本語](README.ja.md)

## ライセンス

[MIT](LICENSE) — Copyright (c) 2026 Pingos
