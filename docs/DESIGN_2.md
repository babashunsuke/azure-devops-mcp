### PATのライフサイクル管理機能

Azure DevOpsのPATは90日ごとに更新が必要であるため、PAT管理用CLIをGoで実装すること。

- CLI名は `azdo-pat` とする。
- register、update、status、test、rollback、check サブコマンドを実装する。
- PATはエコーバックしない対話型入力で受け取ること。
- PATをコマンドライン引数や環境変数に渡さないこと。
- systemd-credsのhost+tpm2方式で暗号化すること。
- PATの登録日時と実際の有効期限をメタデータとして管理すること。
- 新PATによるAzure DevOps REST APIへのアクセスおよび必要なWork Items権限を検証してから、旧PATと交換すること。
- 暗号化された認証情報ファイルの交換はアトミックに行うこと。
- PAT更新後はMCPサービスを自動的に再起動し、正常性を確認すること。
- 更新に失敗した場合は、旧PATが有効である限りロールバックできること。
- 旧PATの失効は新PATによる正常動作を確認してから行うこと。
- systemd timerによる毎日の有効期限チェックを実装すること。
- 有効期限の14日前、7日前、3日前、期限切れ時に通知すること。
- 通知方法は設定ファイルで選択可能とすること。
- MCPツールとしてget_pat_statusを提供すること。
- PAT本体を取得するMCPツールは絶対に実装しないこと。
- ログ、エラーメッセージ、コアダンプなどからPATが漏洩しない設計にすること。
- 将来的なMicrosoft Entra ID認証への移行を考慮し、認証処理をインターフェースとして分離すること。
- インストールスクリプト、systemdサービス、systemd timer、運用マニュアルも用意すること。

----
名称の例

対象	名前
開発フォルダ	azure-devops-mcp
Gitリポジトリ	azure-devops-mcp
MCPサーバー実行ファイル	azure-devops-mcp
PAT管理コマンド	azdo-pat
systemdサービス	azure-devops-mcp.service
設定ディレクトリ	/etc/azure-devops-mcp/
データディレクトリ	/var/lib/azure-devops-mcp/
暗号化PAT	/etc/credstore.encrypted/azure-devops-pat.cred
