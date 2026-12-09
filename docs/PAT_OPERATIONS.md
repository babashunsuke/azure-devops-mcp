# PATの登録・更新・復旧

このCLIは、Azure DevOpsで手動発行したPATを管理します。発行、実際の期限の自動取得、旧PATの失効は行いません。期限は発行画面で確認した値をタイムゾーン付きRFC3339で入力します。登録日から90日後とは推定しません。

## 導入

Linux、systemd（`LoadCredentialEncrypted`対応）、`systemd-creds`、`systemd-ask-password`、使用可能なTPM2が必要です。`host+tpm2`を必須とし、TPMがない環境で別の方式へ自動的に切り替えません。通常のDockerコンテナでの利用は今回の対象外です。

```sh
make build
sudo sh deploy/install.sh
sudo editor /etc/azure-devops-mcp/pat.yaml
sudo editor /etc/azure-devops-mcp/azure-devops-mcp.env
```

両設定ファイルの組織・プロジェクトを揃えてください。PAT管理設定の`store_dir`を変更する場合、credentialのシンボリックリンク、MCPのメタデータパス、チェックサービスの`ReadWritePaths`も合わせて変更します。

インストーラはサービスを起動せず、timerも有効化しません。既存設定ファイルは上書きしません。旧環境ファイルに`AZURE_DEVOPS_PAT`がある場合は削除してください。credentialと従来のPAT設定が混在するとMCPの起動は失敗します。既存の暗号化credentialを異なる方式で配置している場合、インストーラは上書きせず停止します。

## 登録

```sh
sudo /opt/azure-devops-mcp/azdo-pat register -expires '2027-03-01T00:00:00Z'
sudo systemctl enable --now azure-devops-mcp.service
sudo /opt/azure-devops-mcp/azdo-pat test
```

PATはエコーなしのプロンプトに入力します。PATを引数、環境変数、YAMLに入れないでください。標準入力へPATをパイプする運用も前提にしていません。プロンプトは120秒でタイムアウトします。

CLIは指定プロジェクトのWIQL検索と、結果がある場合のWork Item取得を検証してから保存します。検索結果が0件の場合は検索の成功までの確認です。最小権限はWork Items (Read)です。この検証はPATに不要な追加権限が付いていないことまでは保証しません。

## 手動更新

Azure DevOpsで新しいPATを発行します。既存PATの再生成では旧値が直ちに使えなくなる可能性があるため、ロールバック可能な期間は新旧を並存させます。

```sh
sudo /opt/azure-devops-mcp/azdo-pat update -expires '2027-05-01T00:00:00Z'
sudo systemctl restart azure-devops-mcp.service
sudo systemctl status azure-devops-mcp.service
sudo /opt/azure-devops-mcp/azdo-pat test
```

続けて実際のMCPクライアントから`get_work_item`などを実行してください。`azdo-pat test`は保存したPATを検証し、稼働中MCPがそれを読み込んだことまでは検証しません。`/healthz`だけでもAzure DevOpsへの認証成功は確認できません。MCP経由の正常動作を確認した後、Azure DevOpsの画面から旧PATを手動失効します。

更新後のサービス再起動・稼働中MCPの検証の自動化は、別途検討する事項として残しています。

## 復旧

```sh
sudo /opt/azure-devops-mcp/azdo-pat rollback
sudo systemctl restart azure-devops-mcp.service
sudo /opt/azure-devops-mcp/azdo-pat test
```

復元前に旧PATの期限と実際のAPIアクセスを確認します。旧PATが失効・期限切れの場合、ロールバックは拒否します。復元後もMCPクライアントから動作を確認してください。初回登録には復元先がありません。

暗号化PATとメタデータは`/var/lib/azure-devops-mcp/pat/<世代>/`に保存します。`current`シンボリックリンクを同一ファイルシステム内でアトミックに置換し、PATと期限が異なる世代になることを防ぎます。排他ロックで同時操作を拒否します。更新・復旧後はサービスの再起動が必要です。

途中で異常終了した場合、`current`が指す世代が有効です。不完全な未参照世代は使用しません。ディレクトリ同期のエラーや切替直後のプロセス停止では、操作結果が不明な場合があります。再操作の前に`status`、`test`、サービス状態を確認します。これは単一ホスト・ローカルファイルシステム向けの設計です。

旧世代の暗号化ファイルは自動削除しません。旧PATを手動失効した後、保管ポリシーに従って管理者が削除します。削除した世代へのロールバックはできません。ホスト鍵・TPMに結び付くため、暗号化ファイルだけを別ホストにコピーしても復元できません。TPMやホストの復旧ができない場合は新しいPATを発行します。

## 状態と期限チェック

```sh
sudo /opt/azure-devops-mcp/azdo-pat status
sudo /opt/azure-devops-mcp/azdo-pat check
```

`status`およびMCPの`get_pat_status`は登録日時、申告された期限、残日数、状態だけを返します。PATやそのハッシュは返しません。`valid`は申告された期限がまだ遠いという意味で、Azure DevOps側の失効・権限変更は判定しません。MCPにメタデータパスが未設定なら`unmanaged`を返します。読み取り不能・破損時はエラーです。

`get_pat_status`はディスク上の現在の世代の情報です。稼働中MCPが同じPATを使っていることの証明にはなりません。

`check`は14日前、7日前、3日前、期限切れの閾値を経過したときに通知します。停止中に複数の閾値を通過した場合は最も緊急の閾値を通知します。同じ世代・閾値の通知は重複抑制し、失敗した送信は次の実行時に再試行します。送信成功後の記録前に異常終了した場合は再送されることがあります。期限切れの通知が成功した後は毎日再送しません。

通知は`notification.method: stdout`または`webhook`です。stdoutは手動実行時には端末、systemd実行時にはjournalに出ます。WebhookはHTTPSのみで、`{"text":"..."}`をPOSTします。リダイレクトは拒否し、本文にPATは含めません。Webhook URLは秘密を含む場合があるため設定はroot所有0600を維持してください。`check`の終了コード0はチェック・必要な通知の成功を表し、PATが期限内であることを意味しません。

毎日チェックするtimerユニットを同梱していますが、インストーラは有効化しません。定期実行を採用する場合に管理者が次を実行します。

```sh
sudo systemctl enable --now azdo-pat-check.timer
systemctl list-timers azdo-pat-check.timer
journalctl -u azdo-pat-check.service
```

## 秘密情報の扱い

PAT本体は暗号化ファイルでは0600、メタデータはPATを含まない0644です。ストアのディレクトリはroot所有0755とし、サービスユーザーはメタデータだけを直接読めます。systemdがcredentialを復号し、MCPは`$CREDENTIALS_DIRECTORY/azure-devops-pat`から読み込みます。復号結果を通常ファイルや環境変数へコピーしません。

Goプロセスはコアダンプとdumpabilityを無効化し、systemdユニットも`LimitCORE=0`を設定します。暗号化・復号コマンドのエラー詳細をそのままログへ転送しません。Goの不変文字列や実行時内部のコピーの完全消去は保証できず、実行中の認証にはメモリ上にPATが存在します。root・カーネル侵害からの秘匿を保証する方式ではありません。
