# azure-devops-mcp

[![CI](https://github.com/babashunsuke/azure-devops-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/babashunsuke/azure-devops-mcp/actions/workflows/ci.yml)

Azure DevOps の Work Item（開発要求・不具合・実装内容・議論・試験情報など）を
**読み取り専用**で収集し、MCP（Model Context Protocol）対応の AI エージェントに
提供する Go 製 MCP Server です。

指定した Work Item を起点に、関連する Work Item を**サーバー内部で再帰探索**し、
コメント・添付情報・変更履歴までまとめて LLM が理解しやすい形で返します。
AI エージェントにツール呼び出しを何度も繰り返させる必要はありません。

- 言語: Go 1.26
- MCP SDK: 公式 `github.com/modelcontextprotocol/go-sdk` v1.9.1
- API: Azure DevOps REST API 7.1（コメントは 7.1-preview.4）
- トランスポート: stdio / Streamable HTTP
- プラットフォーム: Linux（amd64 / arm64）
- 読み取り専用。Azure DevOps のデータは一切変更しません。

---

## 目次

1. [システム概要](#1-システム概要)
2. [アーキテクチャ](#2-アーキテクチャ)
3. [インストールとビルド](#3-インストールとビルド)
4. [Azure DevOps PAT の設定](#4-azure-devops-pat-の設定)
5. [起動方法](#5-起動方法)
6. [MCP クライアントの接続設定例](#6-mcp-クライアントの接続設定例)
7. [MCP ツール仕様](#7-mcp-ツール仕様)
8. [出力例](#8-出力例)
9. [エラー処理](#9-エラー処理)
10. [セキュリティ上の注意事項](#10-セキュリティ上の注意事項)
11. [Docker での運用](#11-docker-での運用)
12. [systemd での運用](#12-systemd-での運用)
13. [Caddy での HTTPS 公開](#13-caddy-での-https-公開)
14. [PAT の運用（任意）](#14-pat-の運用任意)
15. [テストと動作確認状況](#15-テストと動作確認状況)
16. [既知の制約・残存課題](#16-既知の制約残存課題)
17. [使用 OSS とライセンス](#17-使用-oss-とライセンス)

---

## 1. システム概要

### 目的

Azure DevOps 上の開発コンテキスト（要求・不具合・議論・試験情報）を、ソースコード解析、
仕様書作成、バグ解析、論文・特許提案書の生成に使える形で AI エージェントへ渡すこと。

### 提供する価値

- **1 回のツール呼び出しで関連情報をまとめて取得**（BFS による再帰探索）
- **Work Item タイプを限定しない**（Task, Bug, Epic, Feature, User Story,
  Product Backlog Item, Requirement, Issue, Test Case, カスタムタイプ）
- **HTML を Markdown へ変換**（表・コードブロック・リンク・日本語を保持）
- **取得できなかった情報・省略した情報を明示**（勝手な要約・補完をしない）
- **読み取り専用**（作成・更新・削除の API は実装しない）

### 提供する MCP ツール

| ツール | 用途 |
|---|---|
| `get_work_item` | 1 件の Work Item の詳細取得 |
| `get_related_work_items` | 関連 Work Item の再帰探索 |
| `get_work_item_tree` | 親子関係のツリー取得 |
| `get_work_item_comments` | コメント取得（ページネーション対応） |
| `get_work_item_history` | 変更履歴取得 |
| `get_work_item_attachments` | 添付ファイル情報取得（任意でテキスト内容） |
| `search_work_items` | WIQL による検索 |
| `export_work_item_context` | **中心ツール**。関連情報を一括で 1 つのドキュメントに出力 |
| `get_pat_status` | ローカルのPAT登録・期限情報の確認（PAT本体は返さない） |

---

## 2. アーキテクチャ

```text
┌──────────────────────────┐
│ AI エージェント           │  Pi / Hermes / その他 MCP クライアント
│ (MCP client)             │
└────────────┬─────────────┘
             │ MCP (stdio / Streamable HTTP)
┌────────────▼───────────────────────────────────────────────┐
│ azure-devops-mcp                                           │
│                                                            │
│  internal/mcp         MCP ツール登録・HTTP・Origin 検証     │
│      │                 Bearer 認証                          │
│  internal/explorer    BFS 探索エンジン（重複排除・循環検出） │
│      │                深度/件数制限・リンク/タイプフィルタ  │
│  internal/converter   HTML→Markdown・Work Item レンダリング │
│  internal/azuredevops REST クライアント（リトライ/レート）   │
│      │                バッチ取得・ページネーション           │
│  internal/auth        PAT 認証（Entra ID 拡張可能）          │
│  internal/config      環境変数 / YAML 設定                   │
└────────────┬───────────────────────────────────────────────┘
             │ HTTPS (Basic: PAT)
┌────────────▼─────────────┐
│ Azure DevOps Services    │  REST API 7.1
└──────────────────────────┘
```

### ディレクトリ構成

```text
azure-devops-mcp/
├── cmd/azure-devops-mcp/main.go    エントリポイント（設定読込・transport 選択・graceful shutdown）
├── internal/
│   ├── azuredevops/                REST クライアント
│   │   ├── client.go               HTTP、リトライ、レート制限、リダイレクト検証
│   │   ├── workitem.go             単体取得・バッチ取得
│   │   ├── relations.go            リンク種別 API・フォールバック
│   │   ├── comments.go             コメント（continuationToken ページング）
│   │   ├── history.go              変更履歴（updates API）
│   │   ├── attachments.go          添付（サイズ上限・テキスト判定・パストラバーサル対策）
│   │   └── wiql.go                 WIQL 生成・エスケープ・インジェクション対策
│   ├── explorer/                   探索エンジン
│   │   ├── bfs.go                  幅優先探索・並列バッチ・制限
│   │   ├── graph.go                ノード/エッジ・循環検出
│   │   └── filter.go               リンク種別・方向・タイプフィルタ
│   ├── converter/                  HTML→Markdown 変換・レンダリング
│   ├── mcp/                        ツール登録・Streamable HTTP・認証
│   ├── config/                     設定
│   ├── auth/                       Azure DevOps 認証 / MCP アクセス制御
│   ├── model/                      共有データ型
│   └── logging/                    slog 設定
├── configs/config.example.yaml
├── deploy/systemd/                 systemd ユニットと環境ファイル例
├── deploy/caddy/Caddyfile          HTTPS リバースプロキシ
├── docs/DESIGN.md                  設計資料
├── Dockerfile                      マルチステージビルド（distroless・非 root）
├── compose.yaml
├── Makefile
├── .env.example
└── README.md
```

### 探索アルゴリズム（要点）

- 起点 Work Item を取得し、**幅優先探索（BFS）**でリンクを辿る
- 同一 Work Item は ID で重複排除し、**1 回だけ取得**（バッチ API でまとめて取得）
- **リンク自体は保持**（既知ノードへのリンクもグラフのエッジとして記録）
- **循環参照**は検出して報告し、再展開しない（Azure DevOps はリンクを双方向に
  保持するため、表裏のリンクを循環と誤判定しない）
- `max_depth` / `max_items` で打ち切り、**未取得の ID を明示**
- `work_item_types` は「出力対象」の絞り込みであり、**探索は継続**する
  （例: Feature を出力対象外にしても、Feature 経由で Bug に到達できる）
- `direction` と `relation_types` で探索方向・リンク種別を制御できる
  （親を取得した際に無関係な兄弟へ探索が広がるのを防ぐ）

---

## 3. インストールとビルド

### 必要環境

- Go 1.26 以上（`go.mod` は go 1.26）
- Linux（amd64 / arm64）。PAT管理はLinux/systemd向けです

### ビルド

```bash
git clone https://github.com/babashunsuke/azure-devops-mcp.git
cd azure-devops-mcp
make build                      # bin/azure-devops-mcp
make build-linux-amd64          # dist/azure-devops-mcp-linux-amd64
make build-linux-arm64          # dist/azure-devops-mcp-linux-arm64
```

直接ビルドする場合:

```bash
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X main.version=$(git describe --tags --always)" \
  -o bin/azure-devops-mcp ./cmd/azure-devops-mcp
```

### チェック

```bash
go build ./...
go test ./...
go test -race ./...
go vet ./...
```

### Debian／Ubuntuパッケージ

```sh
make deb                         # 現在の環境向け .deb と SHA256
make deb-all                     # amd64 / arm64
make deb-all DEB_VERSION=1.1.0-1  # バージョンを指定する例
make check-deb DEB_VERSION=1.1.0-1
```

生成先は`dist/`です。インストール先にGoは不要で、サービス・timerは自動起動しません。
導入・更新・手動インストールからの移行は[debパッケージ手順](docs/DEBIAN_PACKAGE.md)を参照してください。

---

## 4. Azure DevOps PAT の設定

systemdで運用する場合は、`azdo-pat`による暗号化credentialの登録を使用してください。
手動での登録・更新・復旧、`get_pat_status`、期限通知の設定は
[PAT運用手順](docs/PAT_OPERATIONS.md)を参照してください。
第1段階の`azdo-pat update --activate`では、手動発行した新PATへの切替・MCP再起動・稼働確認・失敗時の復旧を実行できます。PATの発行と旧PATの失効は手動です。
以下の環境変数方式は従来のstdio・Docker向けです。

1. https://dev.azure.com/{organization}/_usersSettings/tokens を開く
2. **New Token** で作成
3. **Scopes**: `Work Items` → **Read** のみを選択（最小権限）
4. 有効期限を設定し、値は環境変数 `AZURE_DEVOPS_PAT` に設定

> PAT には原則として **Work Items (Read)** のみを付与してください。
> このサーバーは作成・更新・削除の API を実装していません。

認証は `internal/auth.Provider` インターフェースで抽象化しており、
将来 Microsoft Entra ID（OAuth 2.0）へ差し替え可能な構造です
（`EntraIDProvider` はスキャフォールドのみ、未実装）。

---

## 5. 起動方法

### 設定

環境変数または YAML 設定ファイルで設定します（環境変数が優先）。

| 環境変数 | 既定値 | 説明 |
|---|---|---|
| `AZURE_DEVOPS_ORGANIZATION` | （必須） | 組織名 |
| `AZURE_DEVOPS_PROJECT` | 空 | 既定プロジェクト |
| `AZURE_DEVOPS_PAT` | 空 | 従来方式のPAT指定。systemd credential使用時は設定しない |
| `AZURE_DEVOPS_PAT_CREDENTIAL_FILE` | 空 | PAT credentialファイル。設定時は従来のPAT指定と併用不可 |
| `AZURE_DEVOPS_PAT_METADATA_FILE` | 空 | `get_pat_status` が読むメタデータ（秘密を含まない） |
| `AZURE_DEVOPS_PAT_ACTIVATION_CONFIG_FILE` | 空 | PAT 切替の自動化設定（`configs/activation.example.yaml`） |
| `AZURE_DEVOPS_BASE_URL` | `https://dev.azure.com` | 接続先（テスト用） |
| `ALLOWED_PROJECTS` | 空（制限なし） | アクセス許可プロジェクト（カンマ区切り） |
| `MCP_TRANSPORT` | `stdio` | `stdio` または `http` |
| `MCP_LISTEN_ADDRESS` | `127.0.0.1:8141` | HTTP 待受（`8080` は Tomcat/Jenkins/GitLab/Docker と衝突しやすいため避けています。`ai-task-bridge` の `8140` と対になります） |
| `MCP_ENDPOINT` | `/mcp` | MCP エンドポイント |
| `MCP_AUTH_TOKEN` | 空 | MCP クライアント用 Bearer トークン（16 文字以上） |
| `MCP_ALLOWED_ORIGINS` | 空 | 許可する Origin（カンマ区切り） |
| `MAX_DEPTH` | `3` | 既定の最大探索深度（0〜10） |
| `MAX_ITEMS` | `100` | 既定の最大取得件数（1〜2000） |
| `MAX_CONCURRENCY` | `4` | 並列度（1〜32） |
| `MAX_OUTPUT_CHARS` | `100000` | 出力文字数上限 |
| `MAX_ATTACHMENT_BYTES` | `10485760` | 添付ダウンロード上限（10 MiB） |
| `REQUEST_TIMEOUT` | `30s` | Azure DevOps への 1 リクエストのタイムアウト |
| `MAX_RETRIES` | `3` | 429/5xx の最大リトライ回数（0〜10） |
| `RETRY_BASE_DELAY` | `500ms` | 指数バックオフの基準 |
| `RETRY_MAX_DELAY` | `15s` | バックオフ上限 |
| `TOOL_TIMEOUT` | `5m` | 1 ツール呼び出しの上限 |
| `SHUTDOWN_TIMEOUT` | `15s` | graceful shutdown の猶予 |
| `LOG_LEVEL` | `info` | debug / info / warn / error |
| `LOG_FORMAT` | `text` | text / json |

設定ファイル:

```bash
cp configs/config.example.yaml configs/config.yaml
./bin/azure-devops-mcp -config configs/config.yaml
```

### stdio で起動

```bash
export AZURE_DEVOPS_ORGANIZATION=your-org
export AZURE_DEVOPS_PROJECT=your-project
export AZURE_DEVOPS_PAT=xxxxx
MCP_TRANSPORT=stdio ./bin/azure-devops-mcp
```

> stdio モードでは stdout が MCP プロトコル専用です。ログは必ず stderr に出ます。

### Streamable HTTP で起動

```bash
export AZURE_DEVOPS_ORGANIZATION=your-org
export AZURE_DEVOPS_PAT=xxxxx
export MCP_TRANSPORT=http
export MCP_LISTEN_ADDRESS=127.0.0.1:8141
export MCP_AUTH_TOKEN=$(openssl rand -hex 32)
./bin/azure-devops-mcp
```

- エンドポイント: `POST /mcp`（Streamable HTTP、stateless・JSON レスポンス）
- ヘルスチェック: `GET /healthz`
- `MCP_AUTH_TOKEN` 未設定の場合、**ループバック以外のアドレスでは起動を拒否**します

```bash
curl -s http://127.0.0.1:8141/healthz
curl -s -X POST http://127.0.0.1:8141/mcp \
  -H "Authorization: Bearer $MCP_AUTH_TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'
```

---

## 6. MCP クライアントの接続設定例

### stdio（Pi / Claude Code / Cline など）

```json
{
  "mcpServers": {
    "azure-devops": {
      "command": "/opt/azure-devops-mcp/azure-devops-mcp",
      "args": [],
      "env": {
        "AZURE_DEVOPS_ORGANIZATION": "your-org",
        "AZURE_DEVOPS_PROJECT": "your-project",
        "AZURE_DEVOPS_PAT": "your-pat",
        "MCP_TRANSPORT": "stdio",
        "LOG_LEVEL": "warn"
      }
    }
  }
}
```

### Streamable HTTP

```json
{
  "mcpServers": {
    "azure-devops": {
      "type": "streamable-http",
      "url": "https://mcp.example.com/mcp",
      "headers": {
        "Authorization": "Bearer <MCP_AUTH_TOKEN>"
      }
    }
  }
}
```

### Hermes など HTTP ベースのエージェント

`url: https://mcp.example.com/mcp` と `Authorization: Bearer <token>` を指定します。

---

## 7. MCP ツール仕様

すべてのツールは `annotations.readOnlyHint = true` で公開されます。
`output_format` は `markdown`（既定）または `json`。
JSON の場合は `structuredContent` にも同じ内容が入ります。

### 7.1 `get_work_item`

指定 Work Item の詳細を取得します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `output_format` | string | `markdown` | `json` / `markdown` |
| `include_comments` | boolean | false | コメントも取得 |
| `include_attachments` | boolean | false | 添付メタデータも取得 |
| `include_history` | boolean | false | 変更履歴も取得 |
| `include_fields` | string[] | [] | 追加で表示するフィールド参照名 |

取得項目: ID, タイプ, タイトル, 説明, 状態, 理由, 担当者, 作成者, 作成日時,
変更日時, 優先度, 重大度, タグ, エリアパス, イテレーションパス, 再現手順,
受け入れ条件, システム情報, 関連 Work Item, 添付ファイル情報, 参照 URL,
カスタムフィールド。存在しないフィールドは単に省略されます。

```json
{ "id": 12345, "include_comments": true, "output_format": "markdown" }
```

### 7.2 `get_related_work_items`

起点から関連 Work Item を**サーバー内部で再帰探索**して取得します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | 起点 Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `max_depth` | integer | `MAX_DEPTH` | 最大探索深度。`-1` で起点のみ |
| `max_items` | integer | `MAX_ITEMS` | 最大取得件数 |
| `relation_types` | string[] | 既定セット | 辿るリンク種別 |
| `exclude_relation_types` | string[] | [] | 除外するリンク種別 |
| `direction` | string | `both` | `both` / `children` / `parents` |
| `work_item_types` | string[] | 全タイプ | 出力対象タイプ（探索は継続） |
| `include_comments` | boolean | false | 各 Work Item のコメント |
| `include_attachments` | boolean | false | 各 Work Item の添付情報 |
| `include_history` | boolean | false | 各 Work Item の変更履歴 |
| `include_fields` | string[] | [] | 追加表示フィールド |
| `output_format` | string | `markdown` | `json` / `markdown` |

`relation_types` の既定セット: `Parent`, `Child`, `Related`, `Predecessor`,
`Successor`, `Duplicate`, `Duplicate Of`, `Tested By`, `Tests`。
リンク種別は Relation Types API（`_apis/wit/workitemrelationtypes`）から取得し、
カスタムリンクにも対応します。API が使えない場合は組み込み定義にフォールバックし、
その旨を警告に記載します。

```json
{
  "id": 12345,
  "max_depth": 3,
  "max_items": 100,
  "relation_types": ["Parent", "Child", "Related", "Tested By"],
  "direction": "both",
  "include_comments": true,
  "output_format": "markdown"
}
```

### 7.3 `get_work_item_tree`

親子関係をツリーで取得します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | 起点 Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `direction` | string | `both` | `both` / `parents` / `children` |
| `max_depth` | integer | `MAX_DEPTH` | 最大深度 |
| `max_items` | integer | `MAX_ITEMS` | 最大件数 |
| `output_format` | string | `markdown` | `json` / `markdown` |

```json
{ "id": 2001, "direction": "both", "max_depth": 4 }
```

### 7.4 `get_work_item_comments`

コメント（投稿者・投稿日時・更新日時・本文）を取得します。
`continuationToken` を辿って**全ページを取得**します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `top` | integer | 100 | 1 ページの件数（最大 200） |
| `max_comments` | integer | 無制限 | 最大件数 |
| `include_deleted` | boolean | false | 削除済みを含む |
| `order` | string | `asc` | `asc` / `desc` |
| `output_format` | string | `markdown` | `json` / `markdown` |

### 7.5 `get_work_item_history`

変更履歴（リビジョン番号・変更日時・変更者・フィールドごとの変更前後の値）を取得します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `max_revisions` | integer | 無制限 | 最大リビジョン数 |
| `include_relation_changes` | boolean | false | リンクの追加・削除も含む |
| `output_format` | string | `markdown` | `json` / `markdown` |

### 7.6 `get_work_item_attachments`

添付ファイルのメタデータ（ファイル名・ID・サイズ・形式・URL・コメント）を取得します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `include_content` | boolean | false | テキスト添付の内容も取得 |
| `max_bytes` | integer | `MAX_ATTACHMENT_BYTES` | ダウンロード上限 |
| `output_format` | string | `markdown` | `json` / `markdown` |

- テキスト形式（txt, log, md, json, xml, csv, yaml, ソースコード等）のみ内容を返します
- バイナリは内容を返さず、メタデータのみ（`note` に理由を記載）
- 上限超過時は `ErrAttachmentTooLarge` として理由を返します
- ファイル名は常にサニタイズされ、パストラバーサルは発生しません

### 7.7 `search_work_items`

WIQL で Work Item を検索します。ユーザー入力は WIQL リテラルとして安全にエスケープ
（`'` → `''`）します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `project` | string | 設定値 | プロジェクト |
| `work_item_types` | string[] | - | タイプ |
| `keyword` | string | - | タイトル・説明の部分一致 |
| `state` | string[] | - | 状態 |
| `assigned_to` | string | - | 担当者（`@Me` 可） |
| `tags` | string[] | - | タグ（すべて含む） |
| `area_path` | string | - | エリアパス（UNDER） |
| `iteration_path` | string | - | イテレーションパス（UNDER） |
| `created_after` / `created_before` | string | - | 作成日時（RFC3339 / YYYY-MM-DD） |
| `changed_after` / `changed_before` | string | - | 更新日時 |
| `max_results` | integer | 50 | 最大件数（最大 1000） |
| `wiql` | string | - | 読み取り専用 WIQL を直接指定 |
| `output_format` | string | `markdown` | `json` / `markdown` |

```json
{
  "project": "Payments",
  "work_item_types": ["Bug"],
  "keyword": "二重計上",
  "state": ["Active"],
  "changed_after": "2026-01-01",
  "max_results": 30
}
```

### 7.8 `export_work_item_context`（中心ツール）

起点 Work Item と関連 Work Item・コメント・添付・履歴をまとめて取得し、
1 つの LLM 向けドキュメントとして返します。

| 引数 | 型 | 既定 | 説明 |
|---|---|---|---|
| `id` | integer | （必須） | 起点 Work Item ID |
| `project` | string | 設定値 | プロジェクト |
| `max_depth` | integer | `MAX_DEPTH` | 最大探索深度 |
| `max_items` | integer | `MAX_ITEMS` | 最大取得件数 |
| `include_parent` | boolean | 省略時は既定セット | 親方向を辿る（`false` で無効） |
| `include_children` | boolean | 省略時は既定セット | 子方向を辿る（`false` で無効） |
| `include_related` | boolean | 省略時は既定セット | Related を辿る（`false` で無効） |
| `include_dependencies` | boolean | 省略時は既定セット | 前後関係を辿る（`false` で無効） |
| `include_test_cases` | boolean | 省略時は既定セット | テストリンクを辿る（`false` で無効） |
| `relation_types` | string[] | - | 明示的にリンク種別を指定（include_* より優先） |
| `work_item_types` | string[] | 全タイプ | 出力対象タイプ |
| `include_comments` | boolean | false | コメントを含める |
| `include_attachments` | boolean | false | 添付情報を含める |
| `include_attachment_content` | boolean | false | テキスト添付の内容も含める |
| `include_history` | boolean | false | 変更履歴を含める |
| `include_fields` | string[] | [] | 追加表示フィールド |
| `output_format` | string | `markdown` | `json` / `markdown` |
| `max_output_chars` | integer | `MAX_OUTPUT_CHARS` | 出力文字数上限 |

`include_parent` 等の `include_*` は**省略すると既定のリンクセット**（Parent, Child,
Related, Predecessor, Successor, Duplicate, Duplicate Of, Tested By, Tests）を使い、
`false` を明示したグループだけを除外します。一部だけ指定しても、指定しなかった
グループは既定どおり辿ります。

出力に含まれるもの:

- 起点 Work Item の詳細
- 関連 Work Item の一覧と各詳細（深さ付き）
- Work Item 間の関連性（`#from --Link (Rel)--> #to`）
- コメント、添付情報（任意でテキスト内容）、変更履歴
- 取得した Work Item の件数と**タイプ別件数**
- 取得元 URL、取得日時、組織・プロジェクト
- **取得できなかった項目とその理由**
- **探索上限（max_depth / max_items）により未取得となった ID**
- **タイプフィルタで除外されたが探索した ID**
- **出力上限により省略された場合の明示**
- 検出された循環参照

本文は要約・補完せず、原文を HTML→Markdown 変換したものをそのまま出力します。

```json
{
  "id": 12345,
  "max_depth": 3,
  "max_items": 100,
  "include_parent": true,
  "include_children": true,
  "include_related": true,
  "include_dependencies": true,
  "include_test_cases": true,
  "include_comments": true,
  "include_attachments": true,
  "include_attachment_content": false,
  "include_history": false,
  "output_format": "markdown",
  "max_output_chars": 100000
}
```

### 7.9 `get_pat_status`

ローカルに登録された PAT の**メタデータ**（登録日時・有効期限・世代・状態）を返します。
**PAT 本体やトークン由来の識別子は返しません**（読み取り専用ツール）。

| 引数 | 型 | 必須 | 説明 |
|---|---|---|---|
| （なし） | - | - | 引数は不要です（`{}` を渡します） |

環境変数 `AZURE_DEVOPS_PAT_METADATA_FILE` が未設定の場合は
`{"state":"unmanaged"}` を返します（`azdo-pat` を使わず `AZURE_DEVOPS_PAT` を
直接与えている構成）。

主な出力項目:

| 項目 | 内容 |
|---|---|
| `managed` | ローカルで管理されているか |
| `state` | `valid` / `expiring`（残り 14 日以内）/ `expired` |
| `days_remaining` | 有効期限までの残り日数 |
| `expiration_source` | 期限情報の出所（運用者が入力した値） |
| `generation` | PAT の世代 ID（トークンそのものではない） |
| `loaded_generation` | MCP プロセスが読み込んでいる世代 |
| `generation_matches` | 稼働中の世代と登録世代が一致するか |
| `activation` | PAT 切替（`azdo-pat update --activate`）の進行状態（あれば） |

**注意**: 有効期限は運用者が入力した値であり、Azure DevOps 側での失効・無効化を
反映したものではありません。実際の有効性はツール呼び出しの成否で確認してください。

```json
{ "name": "get_pat_status", "arguments": {} }
```

---

## 8. 出力例

`export_work_item_context`（`output_format: markdown`）の出力（モック API で確認した実出力）:

```markdown
# Azure DevOps work item context

## Root work item

## Epic #1: 決済基盤の刷新

- **ID**: 1
- **Type**: Epic
- **State**: Active
- **Priority**: 1
- **Tags**: payment; 3ds
- **Area Path**: Proj\Payments
- **Iteration Path**: Proj\Sprint 1
- **Project**: Proj
- **Revision**: 3
- **URL**: https://dev.azure.com/fabrikam/Proj/_workitems/edit/1

### Description

## 目的

決済基盤を刷新し、**可用性**を高める。

- 要件A
- 要件B

### Links

- **Child** (System.LinkTypes.Hierarchy-Forward): #2

## Related work items

### Depth 1

## Feature #2: 3Dセキュア対応
...

### Depth 2

## Bug #3: 3Dセキュア認証後に決済が二重計上される
...

### Repro Steps

1. カード情報を入力
2. 認証を完了
3. 残高を確認

## Relationships

- #1 --Child (System.LinkTypes.Hierarchy-Forward)--> #2
- #2 --Child (System.LinkTypes.Hierarchy-Forward)--> #3
- #3 --Tested By (Microsoft.VSTS.Common.TestedBy-Forward)--> #4

## Comments

#### Comment 1 — 山田太郎, 2026-01-05T09:00:00Z

**調査メモ**: 決済APIのレスポンスが `202` のとき再送している。

## Retrieval summary

- Organization: fabrikam
- Project: Proj
- Retrieved at: 2026-01-05T12:00:00Z
- Source URL: https://dev.azure.com/fabrikam/Proj/_workitems/edit/1
- Work items retrieved: 4
  - Bug: 1
  - Epic: 1
  - Feature: 1
  - Test Case: 1
- Exploration limits: max_depth=3, max_items=100
```

JSON 出力（`output_format: json`）は `work_items`、`counts_by_type`、`edges`、
`cycles`、`depth_limited`、`item_limited`、`type_filtered`、`failed`、
`warnings`、`comments`、`attachments`、`history`、`retrieved_at`、
`organization`、`project`、`limits`、`truncated`、`partial`、`context` を含みます。

---

## 9. エラー処理

| 状況 | 挙動 |
|---|---|
| 401 | ツールエラー。PAT の有効性・期限を案内 |
| 403 | ツールエラー。Work Items (Read) 権限を案内 |
| 404 | ツールエラー。存在しない / 権限なし を案内 |
| 429 | `Retry-After` を尊重して再試行。上限超過でエラー |
| 5xx | 指数バックオフ＋ジッターで再試行。上限超過でエラー |
| タイムアウト | リクエスト単位のタイムアウト。再試行後エラー |
| 一部取得失敗 | **取得済みの情報は保持**し、`failed` と `partial: true` で明示 |
| 出力上限超過 | 行境界で切り詰め、`truncated` と注記を出力 |
| コンテキストキャンセル | 即座に中断（部分結果は破棄せず警告に記録） |

- 部分失敗と完全失敗を区別します（完全失敗はツールエラー、部分失敗は `partial`）
- エラーメッセージに PAT・Bearer トークンは含まれません（多重にマスク）
- ログは構造化ログ（text / json）で stderr に出力

---

## 10. セキュリティ上の注意事項

- **読み取り専用**: 作成・更新・削除の API は実装していません。POST は
  読み取り専用の Work Items Batch と WIQL のみです
- **認証情報の非漏洩**: PAT は Basic 認証ヘッダにのみ設定。ログ・エラー・
  MCP レスポンスに出力しません
- **SSRF 防止**: 外部 URL（Hyperlink リンク等）へはアクセスしません。
  Work Item リンクと添付ファイルのみを取得します
- **リダイレクト検証**: ホストが変わるリダイレクトは拒否します
- **TLS 検証**: 無効化しません
- **Origin 検証**: `Origin` ヘッダがある場合は `MCP_ALLOWED_ORIGINS` と照合し、
  不一致は 403
- **DNS リバインディング対策**: ループバック接続で外部 Host ヘッダの場合は 403
- **認証なし公開の禁止**: 非ループバックアドレスでは `MCP_AUTH_TOKEN` 必須
  （未設定なら起動失敗）
- **パストラバーサル対策**: 添付ファイル名・ID をサニタイズ
- **プロンプトインジェクション**: Work Item 本文・コメント・添付は
  信頼できないデータとして扱います。MCP Server は本文中の指示を解釈せず、
  外部コマンド実行や外部送信を行いません
- **サイズ上限**: 添付ダウンロード（`MAX_ATTACHMENT_BYTES`）とレスポンス本文
  （`MAX_BODY_BYTES`）に上限を設けています
- 本番では Caddy 等のリバースプロキシ経由で HTTPS 公開してください

---

## 11. Docker での運用

```bash
cp .env.example .env
# .env に AZURE_DEVOPS_* と MCP_AUTH_TOKEN を設定
docker compose up -d --build
docker compose logs -f
```

- マルチステージビルド（`golang:1.26-alpine` → `distroless/static:nonroot`）
- 実行ユーザーは `nonroot`（uid 65532）
- `CGO_ENABLED=0` の静的バイナリで linux/amd64・linux/arm64 に対応
- ホスト公開は `127.0.0.1:8141`（外部公開する場合は Caddy 経由）

マルチアーキテクチャイメージ:

```bash
make docker-multiarch   # docker buildx build --platform linux/amd64,linux/arm64
```

---

## 12. systemd での運用

```bash
make build
sudo sh deploy/install.sh
sudo editor /etc/azure-devops-mcp/pat.yaml
sudo editor /etc/azure-devops-mcp/azure-devops-mcp.env
sudo /opt/azure-devops-mcp/azdo-pat register -expires '2027-03-01T00:00:00Z'
sudo systemctl enable --now azure-devops-mcp
sudo systemctl status azure-devops-mcp
journalctl -u azure-devops-mcp -f
```

ユニットは `NoNewPrivileges`, `ProtectSystem=strict`, `PrivateTmp` 等でハードニングし、
SIGTERM で graceful shutdown します。
PATは`LoadCredentialEncrypted`で渡します。既存の`AZURE_DEVOPS_PAT`は環境ファイルから削除してください。
更新・復旧と任意の定期期限チェックは[PAT運用手順](docs/PAT_OPERATIONS.md)を参照してください。

---

## 13. Caddy での HTTPS 公開

```bash
sudo cp deploy/caddy/Caddyfile /etc/caddy/Caddyfile
sudo editor /etc/caddy/Caddyfile    # mcp.example.com を自ホスト名に変更
sudo systemctl reload caddy
```

- TLS 証明書は Caddy が自動取得・更新
- `/mcp` と `/healthz` のみ公開し、それ以外は 404
- Streamable HTTP の長いレスポンスに合わせ `flush_interval -1` と長めの
  `read_timeout` / `write_timeout` を設定
- HSTS 等のセキュリティヘッダを付与

MCP Server 側は `127.0.0.1:8141` で待受し、`MCP_AUTH_TOKEN` で Bearer 認証を
行います（TLS 終端は Caddy）。

---

## 14. PAT の運用（任意）

`AZURE_DEVOPS_PAT` を環境変数で直接与える最も簡単な構成に加えて、
**PAT を暗号化して保存し、期限を管理し、切替を自動化する**構成を用意しています。
いずれも任意です。`azdo-pat` を使わない場合、`get_pat_status` は
`{"state":"unmanaged"}` を返します。

### 14.1 `azdo-pat` CLI

| サブコマンド | root | 用途 |
|---|---|---|
| `azdo-pat register` | 要 | PAT を暗号化して**新規登録**（`-expires` で期限を指定） |
| `azdo-pat update` | 要 | 既存の PAT を**更新**（`-expires` 必須） |
| `azdo-pat update --activate` | 要 | 更新に加えて MCP 再起動・稼働確認・失敗時の復旧まで実行 |
| `azdo-pat doctor` | 不要 | **何をすべきかを表示**（`--systemd-status` で `systemctl status` 用の 1 行、`--quiet` で正常時は無出力。終了コード 3＝対処が必要） |
| `azdo-pat status` | 不要 | 登録状態を JSON で表示（`get_pat_status` と同じ内容＋切替ジャーナル） |
| `azdo-pat check` | 不要 | 期限を確認し、必要なら警告を出力（timer から呼ばれる） |
| `azdo-pat test` | 要 | 登録した PAT で Azure DevOps への読み取りを確認 |
| `azdo-pat rollback` | 要 | 直前の PAT へ戻す（`--activate` で再起動まで実行） |
| `azdo-pat recover` | 要 | 中断した切替からの復旧（`-expires` で代替 PAT を指定可） |
| `azdo-pat confirm-retirement` | 要 | 旧 PAT の失効を確認して切替を確定（`--transaction` が必要） |

```bash
# 登録（期限は運用者が指定。Azure DevOps 側の失効は自動判定しない）
sudo /opt/azure-devops-mcp/azdo-pat register -expires '2027-03-01T00:00:00Z'

# 接続確認
sudo /opt/azure-devops-mcp/azdo-pat test

# 状態確認（root 不要）
/opt/azure-devops-mcp/azdo-pat status
```

### 14.2 暗号化と保存先

- PAT は **TPM2（`host+tpm2`）またはローカルの鍵で暗号化**して保存できます
- 平文の PAT はファイルにもログにも残しません（`internal/auth` の
  `DisableCoreDumps` でコアダンプも無効化）
- 保存先は systemd credential としてサービスへ渡されます

### 14.3 状態の確認（`systemctl status`）

`systemctl status` の `Status:` 行に PAT の状態と**次に実行すべきコマンド**が出ます。

```text
Status: "PAT error: PAT の有効期限が切れています（期限 2026-12-07、2 日前に超過） / → 新しい PAT を発行して sudo azdo-pat update --activate -expires '<新しい期限>' を実行してください"
```

| 表示 | 対処 |
|---|---|
| `PAT ok` | なし |
| `PAT warning: 期限が近づいています` | 期限前に更新 |
| `PAT error: 有効期限が切れています` | 新しい PAT に更新 |
| `PAT error: PAT が未設定です` | `azdo-pat register` |
| `PAT error: 古い PAT を使い続けています` | `systemctl restart azure-devops-mcp` |
| `PAT error: 切替が未完了です` | `azdo-pat recover` / `rollback` |

PAT が未設定または期限切れの場合、**サービスは起動しません**（`ExecStartPre` で停止）。`systemctl status` は `failed` になり、`journalctl` に対処案が記録されます。

詳しくは `azdo-pat doctor`（root 不要）で確認できます。

### 14.4 期限の管理と通知

`azdo-pat-check.timer` で定期的に期限を確認できます（既定では自動有効化されません）。

```bash
sudo systemctl enable --now azdo-pat-check.timer
```

状態は MCP ツール `get_pat_status` でも確認できます（第 7.9 節）。

### 14.5 切替の自動化（第 1 段階）

`configs/activation.example.yaml` で有効化します。

```yaml
enabled: false
organization: your-organization
probes:
  - project: your-project
    work_item_id: 12345
restart_timeout: 60s
verify_timeout: 120s
verify_interval: 10s
operation_timeout: 5m
```

有効化すると `azdo-pat update --activate` が次を実行します。

1. 事前検証（`Preflight`）
2. 新しい PAT の保存と設定の更新（journal に元・目標・フォールバック世代を記録）
3. systemd 経由で MCP を再起動
4. 内部制御ソケットで稼働世代と実際の Work Item 取得を検証
5. 失敗した場合は元の世代へ戻して再起動し、復旧結果を記録

**PAT の発行と旧 PAT の失効は手動**です（本ツールは Azure DevOps のトークンを
発行・失効しません）。

### 14.6 関連ドキュメント

| ドキュメント | 内容 |
|---|---|
| [docs/PAT_OPERATIONS.md](docs/PAT_OPERATIONS.md) | 登録・更新・復旧の手順 |
| [docs/DESIGN_2.md](docs/DESIGN_2.md) | PAT 管理の設計 |
| [docs/DESIGN_3.md](docs/DESIGN_3.md) | PAT 自動更新（第 2 段階）の設計案 |
| [docs/DEBIAN_PACKAGE.md](docs/DEBIAN_PACKAGE.md) | Debian パッケージの作り方と検証 |

---

## 15. テストと動作確認状況

### テスト（モック API 使用、Azure DevOps 接続不要）

```bash
go build ./...       # 成功
go test ./...        # 成功
go test -race ./...  # 成功
go vet ./...         # 成功
```

カバーしているシナリオ:

- 単一 Work Item の取得（カスタムフィールド含む）
- Task から Bug への関連探索 / 異なる Work Item タイプの混在
- 親子関係・多階層の再帰探索・親方向／子方向の制御
- 循環参照（双方向リンクの誤検出防止を含む）・重複参照
- 探索深度の制限・取得件数の制限・未取得 ID の報告
- コメントのページネーション・最大件数
- 変更履歴（フィールド差分）
- HTML→Markdown（表・コード・リンク・日本語・エンティティ・リスト）
- 存在しない Work Item（404）・権限不足（403）
- HTTP 429 のリトライと Retry-After・5xx リトライ・リトライ枯渇
- API タイムアウト・コンテキストキャンセル
- 添付ファイルのサイズ制限・バイナリ非返却・パストラバーサル
- 不正な外部 URL（Hyperlink）へアクセスしないこと
- 認証情報の漏洩防止
- WIQL のエスケープ・インジェクション対策
- バッチ API 失敗時の個別取得フォールバック
- MCP の tools/list・tools/call（stdio 相当の in-memory transport）
- Streamable HTTP の Bearer 認証（401）・Origin 検証（403）・MCP セッション

### 実際に確認した動作（モック API + 実バイナリ）

- stdio で `initialize` → `tools/list` → `export_work_item_context` が成功
- Streamable HTTP で `/healthz` 200、トークン無し 401、不正 Origin 403、
  正しいトークンで `tools/list` 成功、SIGTERM で graceful shutdown
- `search_work_items` / `get_work_item_tree` / `get_work_item_history` /
  `get_work_item_attachments` の出力を確認

### 実際に確認したビルド・実行

- `Dockerfile` のマルチステージビルド成功（distroless 実行イメージ）
- コンテナ起動確認: 実行ユーザー `nonroot:nonroot`、`/healthz` 200、
  トークン無し 401、正しいトークンで 8 ツールの `tools/list` 成功
- linux/amd64・linux/arm64 の静的バイナリ生成成功（`file` で確認）
- 設定ファイル読込・検証（不正値で起動失敗）を確認

### 実 Azure DevOps 環境での確認（実施済み）

Azure DevOps Services の実組織に対して、実バイナリを stdio で接続して確認しました。

| 項目 | 結果 |
|---|---|
| 認証（PAT / Basic） | OK |
| Relation Types API | OK（16 種を取得。標準リンクの解決を確認） |
| `get_work_item` | OK（38 フィールド、親 1・子 18 リンク、カスタムフィールド含む） |
| `get_work_item_comments` | OK（コメント無しの項目で `totalCount: 0`） |
| `get_work_item_history` | OK（3 リビジョン、フィールド差分・リンク追加を取得） |
| `get_work_item_attachments` | OK（動画 17MB はメタデータのみ返却、内容は返さない） |
| `search_work_items` | OK（WIQL 生成・実行、複数タイプのヒット） |
| `export_work_item_context` | OK（20 件、タイプ別集計、部分失敗なし、上限は `item_limited` で報告） |

実環境で発見・修正した不具合:

- **履歴 API の `relations` 形状**: 実 API は `{"added": [ ... ]}`（キーが
  `added`/`removed`、値が配列）を返す。単一オブジェクトを想定していたため
  JSON デコードに失敗していた。`json.RawMessage` で受けて明示的にデコードする
  方式に変更し、実際の形を再現するテストを追加
- **`max_items` 到達時の誤報告**: 件数上限で取得しなかった Work Item を
  「API が返さなかった」失敗として報告していた。上限は `item_limited` のみで
  報告するよう修正

### 未検証の項目（明示）

- テキスト添付ファイルの内容取得（実環境のサンプルにテキスト添付が無かったため。
  モックでは検証済み）
- 大規模プロジェクトでのレート制限（429）の実挙動
- カスタムリンク種別の実データ（組織の Relation Types は標準 16 種のみ）
- systemd ユニットの実機適用（ユニットの文法・内容の確認まで）
- Caddy の実機適用（`caddy validate` は Caddy 未導入のため未実行）
- Pi / Hermes 等の実クライアントからの接続（公式 SDK のクライアントで確認）

---

## 16. 既知の制約・残存課題

- **Entra ID 認証は未実装**（`auth.EntraIDProvider` はスキャフォールド）。
  `auth.Provider` インターフェースで差し替え可能
- **OAuth による MCP アクセス制御は未実装**。現状は静的 Bearer トークン。
  `auth.AccessControl` インターフェースで拡張可能
- Streamable HTTP は **stateless モード**（JSON レスポンス）。サーバー起点の
  通知・サンプリングは使用しません
- `include_*` の部分指定は「省略＝既定、false＝除外」の意味です。
  既定セットにないリンク（例: `Affects`）を辿る場合は `relation_types` で明示してください
- 添付ファイルはテキスト形式のみ内容を返します（画像・Office 文書等はメタデータのみ）
- 大量 Work Item のエクスポートは `max_items` / `max_output_chars` で調整してください
- リンク種別の双方向判定は参照名の `-Forward` / `-Reverse` サフィックスと
  ミラー判定に基づきます。Azure DevOps の標準的な格納方法を前提としています

---

## 17. 使用 OSS とライセンス

| モジュール | 用途 | ライセンス |
|---|---|---|
| `github.com/modelcontextprotocol/go-sdk` | 公式 MCP Go SDK | MIT |
| `github.com/google/jsonschema-go` | ツール入出力スキーマ | Apache-2.0 |
| `golang.org/x/net` (`html`) | HTML パース | BSD-3-Clause |
| `gopkg.in/yaml.v3` | YAML 設定 | MIT / Apache-2.0 |
| `golang.org/x/oauth2`, `golang.org/x/sync`, `golang.org/x/time`, `golang.org/x/sys` | SDK の間接依存 | BSD-3-Clause |
| `github.com/segmentio/encoding`, `github.com/segmentio/asm`, `github.com/yosida95/uritemplate/v3` | SDK の間接依存 | MIT |

Docker 実行イメージは `gcr.io/distroless/static-debian12:nonroot` を使用しています。

本プロジェクトのライセンスはリポジトリの LICENSE に従います。
