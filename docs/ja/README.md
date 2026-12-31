# LiveForge 日本語ドキュメント

このディレクトリは LiveForge の日本語ドキュメントです。**クイックスタート（Quickstart）/ ガイド（Guides）/ レシピ（Recipes）/ リファレンス（Reference）/ コンセプト（Concepts）** の 5 つのセクションで構成しています。レシピ（`docs/recipes/`）とガイドの多くは英語で管理しているため、詳細が必要な場合は英語のドキュメントへリンクしています。プロジェクトの概要は日本語 [README.ja.md](../../README.ja.md)、英語の原版は [README.md](../../README.md)、英語のドキュメント索引は [docs/README.md](../README.md)、簡体字中国語のドキュメントは [docs/zh-CN/README.md](../zh-CN/README.md) を参照してください。

## クイックスタート（Quickstart）

| ドキュメント | 内容 |
| --- | --- |
| [5 分クイックスタート](quickstart.md) | Docker またはソースから起動、配信、視聴ページ、コンソール |
| [コマンドラインツール](../recipes/cli-setup.md) | `liveforge init` プリセット、`doctor` 事前チェック、`token` 発行（英語） |
| [ローカル Docker Compose](../recipes/docker-local.md) | ソースからビルドするかリリースイメージを使う（英語） |
| [RTMP 再生のトラブルシューティング](../recipes/rtmp-to-hls.md) | 最初のストリーム、プレビューポート、ブラウザー再生の問題（英語） |

## ガイド（Guides）

| ドキュメント | 内容 |
| --- | --- |
| [デプロイガイド](../zh-CN/deployment.md) | Helm、Kubernetes マニフェスト、systemd、本番 Compose、本番チェックリスト（简体中文） |
| [コンソールガイド](../zh-CN/console.md) | 8 つのタブ、AI ワークスペース、配信ワークスペース、简体中文 UI、テーマ、権限（简体中文） |
| [設定ガイド](../zh-CN/configuration.md) | 起動設定、ランタイム設定ソース、検証と適用、環境変数の展開、主な設定セクション（简体中文） |
| [AI 運用ガイド](../zh-CN/ai-operations.md) | 外部分析、キャプチャ/クリップ、モデレーション、文字起こし、音声 AI、クォータ、プライバシー、AIGC ラベル、MCP、通知（简体中文） |
| [SRS/MediaMTX からの移行](../migrate-from-srs-mediamtx.md) | ポート、URL、設定、認証の対応と移行手順（英語） |

## レシピ（Recipes）

英語の原文は [`docs/recipes/`](../recipes/) にあり、領域ごとに分類しています：

| 領域 | レシピ |
| --- | --- |
| デプロイと設定 | [ランタイム設定ソース](../recipes/runtime-config-sources.md)、[認証と TLS](../recipes/auth-and-tls.md)、[RBAC と監査](../recipes/rbac-audit.md)、[SIEM への監査エクスポート](../recipes/audit-siem.md)、[Kubernetes Operator](../recipes/kubernetes-operator.md)、[ソースからビルド](../recipes/source-build.md)、[モジュール開発](../recipes/module-development.md) |
| 再生と埋め込み | [視聴ページ/埋め込みページ/プレイヤー/SDK](../recipes/watch-embed-player.md)、[モバイル SDK とネイティブクライアント](../recipes/mobile-sdk.md)、[コンテンツ保護](../recipes/content-protection.md)、[マルチカメラレイアウト合成](../recipes/multicamera-layout.md)、[ブラウザーカメラ配信](../recipes/browser-camera-publishing.md)、[HLS 字幕](../recipes/hls-subtitles.md)、[翻訳字幕](../recipes/translated-subtitles.md)、[ダビング音声トラック](../recipes/dub-audio-renditions.md)、[焼き込み字幕](../recipes/burned-subtitles.md)、[fMP4 タイムドメタデータ](../recipes/timed-metadata.md)、[WebRTC DataChannel メタデータ](../recipes/webrtc-datachannel-metadata.md) |
| 録画と運用 | [録画と DVR 管理](../recipes/recording-dvr-management.md)、[リプレイライブラリと共有リンク](../recipes/replay-library.md)、[SIP ゲートウェイ](../recipes/sipgateway-management.md)、[SIP/GB28181 プロトコルテストラボ](../recipes/protocol-test-lab.md)、[クラスターリレー運用](../recipes/cluster-relay-operations.md)、[マルチ宛先リストリーム](../recipes/restream.md)、[スケジュール再生と EPG](../recipes/playout.md)、[マルチテナント課金](../recipes/billing.md)、[Webhook 通知](../recipes/notifications.md)、[オブザーバビリティ](../recipes/observability.md) |
| AI 機能 | [外部分析バックエンド](../recipes/analysis-backend.md)、[ストリーミング分析セッション](../recipes/analyze-streaming.md)、[分析サンプリング](../recipes/analyze-sampling.md)、[キャプチャとクリップ](../recipes/media-capture.md)、[成果物ストレージ](../recipes/artifact-storage.md)、[ローリング文字起こし](../recipes/transcript.md)、[モデレーション](../recipes/moderation.md)、[配信前遅延モデレーション](../recipes/pre-air-moderation.md)、[視聴者チャット](../recipes/viewer-chat.md)、[弾幕ブリッジ](../recipes/danmaku-bridge.md)、[音声 AI ブリッジ](../recipes/voice-ai-bridge.md)、[AI 参加者](../recipes/ai-participant.md)、[テナントクォータ](../recipes/tenant-quotas.md)、[マルチテナント課金](../recipes/billing.md)、[プライバシー制御](../recipes/privacy-controls.md)、[AIGC ラベル](../recipes/aigc-labeling.md)、[AI データ永続化](../recipes/ai-data-persistence.md)、[AI メトリクス](../recipes/ai-metrics.md)、[コンソール AI ワークスペース](../recipes/console-ai-operations.md)、[オブザーバビリティ](../recipes/observability.md)、[MCP コントロールプレーン](../recipes/mcp-control-plane.md)、[MCP ゲートウェイとマルチエージェント連携](../recipes/mcp-gateway.md)、[参考 AI バックエンド例](../recipes/ai-backend-examples.md)、[音声エージェント 5 分クイックスタート](../recipes/voice-agent-quickstart.md) |
| GB28181 | [GB28181 アラーム](../recipes/gb28181-alarms.md)、[アラームエンリッチメント](../recipes/alarm-enrichment.md)、[音声ブロードキャストとカスケード](../recipes/gb28181-voice-broadcast-cascade.md) |
| 検証 | [プロトコル入力保護](../recipes/protocol-input-safety.md)、[Loop エグゼキューター](../recipes/loop-executor.md)、[プロジェクト検証](../recipes/project-verification.md)、[リリース検証](../recipes/release-verification.md)、[レビュー回帰ゲート](../recipes/review-regression-gate.md) |

## リファレンス（Reference）

| ドキュメント | 内容 |
| --- | --- |
| [FAQ](../faq.md) | ポート、FFmpeg、WebRTC、Apply 409、リリース検証（英語） |
| [日本語 README](../../README.ja.md) | プロジェクト概要、ハイライト、クイックスタート |
| [ショーケース](../showcase.md) | 既存機能で構築するリファレンスパターン（顧客デプロイではありません） |
| [モジュール開発](../recipes/module-development.md) | `core.Module` の実装、フック、設定リロード、管理エンドポイント |
| [REST API（OpenAPI 3.1）](../api/openapi.yaml) | 管理 API の契約 |
| [設定スキーマ](../config/config.schema.json) | Config 検証に使う型付きスキーマ |
| [サンプル設定](../../configs/liveforge.yaml) | ローカル開発の参考（公衆ネットワークに公開しないでください） |
| [変更履歴](../../CHANGELOG.md)、[コントリビューション](../../CONTRIBUTING.md)、[セキュリティポリシー](../../SECURITY.md) | バージョン履歴、参加方法、脆弱性の報告 |
| [オープンソースとエンタープライズの境界](../editions.md)、[ロードマップ](../../ROADMAP.md)、[リリースノート](../releases.md) | コアと商用機能の境界、提供済みと計画中の機能、バージョン番号と非推奨ポリシー |
| [Agent マニフェスト](../../agent-manifest.json)、[llms.txt](../../llms.txt)、[llms-full.txt](../../llms-full.txt)、[AGENTS.md](../../AGENTS.md) | コーディングエージェント向けの機械可読な事実 |
| [プロジェクト進捗](../PROGRESS.md)、[技術リスク](../TECHNICAL-RISKS.md) | 機能の状態とリスクの記録 |

## コンセプト（Concepts）

| ドキュメント | 内容 |
| --- | --- |
| [アーキテクチャ概要](../architecture.md) | モジュール境界、メディアストリーム、起動スナップショット、バッファリング、クラスターリレー、音声トランスコード（英語） |
| [クラスター導入概要](../cluster-guide.md) | トポロジー、プロトコル選択、設定と検証（英語） |
| [簡体字中国語のアーキテクチャ概要](../architecture.zh-CN.md) | 中国語の概要 |
| [簡体字中国語のクラスターガイド](../cluster-guide.zh-CN.md) | 中国語の概要 |
| [日本語 README：AI アーキテクチャと機能](../../README.ja.md#ai-アーキテクチャと機能) | 外部 AI プレーン、モジュールマップ、コントロールプレーン |
