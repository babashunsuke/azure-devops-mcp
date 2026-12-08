# 設計資料

本書は azure-devops-mcp の設計判断と内部構造をまとめたものです。
利用方法は [README.md](../README.md) を参照してください。

## 1. 要求仕様の整理

| # | 要求 | 実現方法 |
|---|---|---|
| R1 | 指定 Work Item から関連 Work Item を再帰取得 | `internal/explorer` の BFS |
| R2 | タイプを限定しない（カスタム含む） | タイプは文字列として扱い、ホワイトリストを持たない |
| R3 | 1 回の呼び出しで関連情報をまとめる | `export_work_item_context` |
| R4 | 読み取り専用 | 変更系 API を実装しない。POST は Batch と WIQL のみ |
| R5 | 公式 Go SDK の利用 | `github.com/modelcontextprotocol/go-sdk` v1.9.1 |
| R6 | stdio / Streamable HTTP | `cmd/azure-devops-mcp/main.go` で切替 |
| R7 | amd64 / arm64 | CGO 無効の静的ビルド |
| R8 | ローカル LLM でも安定 | ツール数 8、明示的な既定値、スキーマを単純な型で公開 |
| R9 | 認証の抽象化 | `auth.Provider`（Azure DevOps）/ `auth.AccessControl`（MCP） |
| R10 | SSRF・パストラバーサル・漏洩防止 | 下記「セキュリティ設計」 |

## 2. レイヤ構成と依存方向

```text
cmd  →  mcp  →  explorer  →  azuredevops  →  auth / model
        ↓        ↓
     converter  model
```

- `azuredevops` は HTTP と API 形状のみを知り、表示形式を知らない
- `explorer` は API クライアントを `WorkItemSource` インターフェース越しに使うため、
  テストではフェイク実装に差し替えられる
- `converter` は純粋関数（HTML→Markdown、レンダリング）で状態を持たない
- `mcp` は入力のデコード・検証と出力整形のみを担う

## 3. Azure DevOps API の利用箇所

| 用途 | メソッド / パス | API バージョン |
|---|---|---|
| 単体取得 | `GET /{org}/{project}/_apis/wit/workItems/{id}?$expand=All` | 7.1 |
| 一括取得 | `POST /_apis/wit/workitemsbatch`（最大 200 件/回） | 7.1 |
| リンク種別 | `GET /_apis/wit/workitemrelationtypes` | 7.1 |
| コメント | `GET /_apis/wit/workItems/{id}/comments?continuationToken=` | 7.1-preview.4 |
| 変更履歴 | `GET /_apis/wit/workItems/{id}/updates?$top=&$skip=` | 7.1 |
| 添付取得 | `GET /_apis/wit/attachments/{id}?fileName=` | 7.1 |
| 検索 | `POST /_apis/wit/wiql?$top=` | 7.1 |

- コメント API のみ preview バージョンが必要（7.1-preview.4）
- バッチ API が失敗した場合は個別取得へフォールバックし、部分結果を保持する
- リンク種別 API が失敗した場合は組み込み定義（`FallbackRelationTypes`）を使い、
  警告として出力する

## 4. 探索エンジン

### 4.1 データ構造

- `Node`: ID、深さ、発見元、Work Item、収集可否、展開可否、循環フラグ
- `Edge`: From / To / Rel / 表示名 / 方向 / 深さ
- `Graph`: ノード・エッジ・循環・深度制限・件数制限・タイプ除外・失敗理由

### 4.2 アルゴリズム

```text
fetch(root)
level = [root]
for depth in 0..max_depth-1:
    candidates = {}          # 未取得ノード
    for node in level:
        for rel in node.relations:
            if not policy.shouldTraverse(rel): continue
            record edge (重複リンクは 1 回だけ記録)
            if rel.target 既知: continue
            candidates.add(rel.target)
    toFetch = candidates のうち max_items に収まるもの
    items, failed = GetWorkItems(toFetch)      # バッチ API
    for each fetched: Node を生成（タイプフィルタは Collected のみ制御）
    level = 次深度で展開可能なノード
detectCycles()
```

### 4.3 設計上の判断

- **取得と展開の分離**: `max_depth` に達したノードも取得はする（`depth_limited`
  に記録）が、その先は展開しない
- **タイプフィルタは出力のみ制御**: Feature を出力対象外にしても探索は継続
- **リンクは常に保持**: 既知ノードへのリンクもエッジとして残す
- **方向制御**: `-Reverse` サフィックスを「上方向」とみなす（表示名は使わない。
  双方向で同じ名前が付くため）
- **循環検出**: Azure DevOps はリンクを双方向に保持するため、
  同じペアを結ぶミラー関係（`X-Forward` ↔ `X-Reverse`、および対称な `Related`）は
  1 本のリンクとして扱い、循環と誤判定しない
- **部分失敗**: 取得できなかった ID は `failed` に理由付きで残し、取得済みの
  データは破棄しない

## 5. データ変換

- `converter.HTMLToMarkdown` は `golang.org/x/net/html` のトークナイザで
  HTML フラグメントを走査し、以下を Markdown に写像する
  - 見出し、段落、改行、水平線
  - 強調（`**`, `*`, `~~`）、インラインコード
  - 順序付き／順序なしリスト（ネスト対応）
  - 表（ヘッダ行 + 区切り行、セル内の整形を保持）
  - コードブロック（`language-*` クラスから言語を推定、バッククォート衝突時は
    フェンスを拡張）
  - リンク、画像
  - ブロック引用
- HTML エンティティはパーサがデコードする（`&amp;` → `&`、`&lt;` → `<`）
- `script` / `style` / `head` は出力しない
- 空白はブラウザ同様に正規化するが、インライン要素間の空白（`<b>x</b> y` の
  空白）と U+00A0 は内容として保持する
- テキストは書き換えない（要約・補完・技術的意味の変更をしない）
- 日本語・その他 Unicode はそのまま保持する

## 6. MCP 実装

- 低レベル API（`Server.AddTool` + `ToolHandler`）で登録し、入力は自前で
  厳密にデコードする（`decodeArgs`）
  - 数値は `3.0` や `"3"` も整数として受理（モデルの表記ゆれ対策）
  - 未知のキーはエラーにする（タイポの検出）
- 入力スキーマは `jsonschema.ForType` で構造体から生成し、公開スキーマと
  デコード型が一致することを保証する
- ツール出力は Markdown を `content[0].text` に、JSON 形式の場合は同じ内容を
  `structuredContent` にも設定する
- ツールエラーは `IsError: true` として返し、プロトコルエラーにしない
  （LLM が内容を読んで対処できるようにする）
- すべてのツールに `readOnlyHint` / `idempotentHint` を設定する

## 7. セキュリティ設計

| 脅威 | 対策 |
|---|---|
| 認証情報の漏洩 | PAT は `auth.Provider` のみが保持。エラー・ログ・レスポンスで多重マスク。`Redacted()` は固定文字列 |
| SSRF | リクエスト先は設定したベース URL のみ。Hyperlink / ArtifactLink の URL へはアクセスしない |
| リダイレクトによる資格情報送信 | `CheckRedirect` でホスト・スキーム一致を要求 |
| TLS ダウングレード | `BaseURL` は https のみ（ループバックの http のみ許可） |
| DNS リバインディング | ループバック接続 + 外部 Host ヘッダを 403 |
| CSRF / ブラウザ経由の攻撃 | Origin ヘッダ検証 |
| 認証なし公開 | 非ループバックでは `MCP_AUTH_TOKEN` 必須（起動時検証） |
| パストラバーサル | 添付 ID の文字種検証、ファイル名の `path.Base` + 文字置換 |
| 巨大レスポンス | 本文・添付のサイズ上限、出力文字数上限 |
| プロンプトインジェクション | 本文をデータとして扱い、サーバーは指示を実行しない。MCP の Instructions でも明示 |
| タイミング攻撃 | Bearer トークンは `subtle.ConstantTimeCompare` |

## 8. 信頼性

- HTTP 接続再利用（`MaxIdleConns` / `MaxIdleConnsPerHost`）
- 429: `Retry-After` を尊重。5xx: 指数バックオフ + フルジッター
- リトライ回数・バックオフ上限を設定可能
- ツール呼び出し単位のタイムアウト（`TOOL_TIMEOUT`）とリクエスト単位の
  タイムアウト（`REQUEST_TIMEOUT`）の二段構え
- `context` のキャンセルを全層で伝播
- ページネーションは重複トークン検出で無限ループを防止
- Graceful shutdown（SIGTERM → 接続ドレイン）

## 9. テスト戦略

- `internal/azuredevops`: `httptest` によるモック API（失敗注入・遅延・ページング・
  添付・リトライ検証）
- `internal/explorer`: インメモリのフェイク `WorkItemSource` で探索ロジックのみを検証
- `internal/converter`: 表・コード・日本語・エンティティ・空白のゴールデン的検証
- `internal/mcp`: in-memory transport と Streamable HTTP の両方で `tools/list` /
  `tools/call` / 認証 / Origin 検証を検証
- `internal/config`, `internal/auth`: 設定の優先順位・検証・漏洩防止

## 10. 将来拡張

1. **Entra ID 認証**: `auth.Provider` を実装（client credentials / OBO）
2. **MCP OAuth**: `auth.AccessControl` を OAuth リソースサーバー実装に差し替え。
   `StreamableHTTPOptions.OAuthHandler` も利用可能
3. **キャッシュ**: Work Item の短時間キャッシュで同一探索内の重複をさらに削減
4. **Attachments**: テキスト抽出（PDF 等）はサイズ・セキュリティの観点から
   明示的な有効化オプションとして追加する
