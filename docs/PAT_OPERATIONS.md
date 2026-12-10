# PATの登録・更新・復旧

このCLIは、Azure DevOpsで手動発行したPATを管理します。第1段階として、新PATの保存からMCP再起動・稼働確認・失敗時の復旧までを`update --activate`で実行できます。発行、実際の期限の自動取得、旧PATの失効は行いません。期限は発行画面で確認した値をタイムゾーン付きRFC3339で入力します。登録日から90日後とは推定しません。

## 導入

`.deb`から導入する場合は[パッケージ手順](DEBIAN_PACKAGE.md)を使用してください。
パッケージ版のコマンドは`/usr/bin/azdo-pat`（または`azdo-pat`）です。
以下の`make build`と`deploy/install.sh`はソースから手動配置する場合の手順です。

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

## 第1段階：切替の自動化

PATはこのMCP専用に発行してください。新旧PATは別の値とし、旧PATをまだ失効させずに更新します。同じPATの再入力は自動切替では拒否します。

### 有効化

新しいCLIとMCPを両方ビルド・インストールし、先に新しいMCPを起動します。

```sh
make build
sudo sh deploy/install.sh
sudo editor /etc/azure-devops-mcp/activation.yaml
sudo editor /etc/azure-devops-mcp/pat.yaml
sudo systemctl restart azure-devops-mcp.service
```

`activation.yaml`はCLIとMCPが共用する、秘密を含まないroot所有0644の設定です。例をもとに`enabled: true`、実際の組織名、確認対象のプロジェクトとWork Item IDを指定します。

```yaml
enabled: true
organization: your-organization
probes:
  - project: your-project
    work_item_id: 12345
restart_timeout: 60s
verify_timeout: 120s
verify_interval: 10s
operation_timeout: 5m
```

確認用Work Itemは対象プロジェクトごとに用意し、削除しないでください。設定は1〜32件で、全件の読み取り成功が必要です。MCPの`ALLOWED_PROJECTS`を設定している場合、確認対象もその範囲に含めます。組織名はMCPとPAT管理の設定に一致させます。設定の追加・変更後はMCPを再起動します。

既存の`pat.yaml`には次の項目を追加してください。インストーラは既存設定を上書きしません。

```yaml
activation_config_file: /etc/azure-devops-mcp/activation.yaml
```

同梱systemdユニットは`AZURE_DEVOPS_PAT_ACTIVATION_CONFIG_FILE`で同じファイルを読み込みます。従来のPAT管理コマンドだけを利用する場合、共用設定の`enabled: false`のままで構いません。自動切替はAzure DevOps Services、HTTP transport、同梱の固定サービス名とUnixソケットを対象とします。

### 更新と旧PATの手動失効

```sh
sudo /opt/azure-devops-mcp/azdo-pat update --activate -expires '2027-05-01T00:00:00Z'
sudo /opt/azure-devops-mcp/azdo-pat status
```

新PATはエコーなしプロンプトに入力します。CLIは起動中MCPとの設定一致を確認し、新PATで全確認対象を読み取ってから、暗号化・切替・再起動を行います。稼働中MCPが新世代のPATを使って同じ対象を取得できることを、同じプロセスで3回連続確認します。既定では確認間隔10秒、確認上限120秒です。`/healthz`の成功だけでは完了としません。

入力後の通常処理は既定5分を上限とし、失敗時の復旧には別枠で最大5分を確保します。Ctrl+Cでも可能な範囲で復旧を試みます。強制終了・ホスト停止などで中断した場合は`recover`を実行します。

切替成功時は`manual_retirement_required`とトランザクションIDを表示し、終了コード0を返します。この状態は「新PATで稼働確認済み、旧PATの手動失効待ち」です。Azure DevOpsの画面で旧PATを失効させてから、表示されたIDを使って次を実行します。

```sh
sudo /opt/azure-devops-mcp/azdo-pat confirm-retirement --transaction TRANSACTION_ID
```

`TRANSACTION_ID`は`status`の`activation.transaction_id`に置き換えます。独自の`-config`を使う場合は全コマンドで同じパスを指定します。このコマンドは旧PATを遠隔失効せず、管理者が失効済みと申告した事実を記録します。稼働を再確認して`completed`になった後、次の更新が可能になります。確認済みの旧世代への復元は禁止します。旧PATを失効させる前にこのコマンドを実行しないでください。

確認後に一時的な通信障害が発生した場合、旧PATの失効記録を保持したままエラーになります。`recover`で新世代の稼働を確認し、同じトランザクションIDで確認コマンドを再実行してください。完了済みの同じIDによる再実行は冪等です。

### 失敗・中断からの復旧

新PATによる再起動・稼働確認が失敗した場合、旧PATの期限とAPIアクセスを再検証します。使用可能なら旧PATへ戻し、MCPを再起動して同じ内部ソケットで稼働確認します。更新コマンド自体は終了コード1となり、復旧済みの場合は`rolled_back`を記録します。使用しなかった候補PATは管理者が手動失効してください。

```sh
sudo /opt/azure-devops-mcp/azdo-pat status
sudo /opt/azure-devops-mcp/azdo-pat recover
```

プロセス停止や永続化エラーで結果が不明な場合は、journalと`current`の実状態から再開します。更新中は従来の手動`update`や`rollback`も含め、別の更新で上書きできません。確認待ちの状態で旧PATへ明示的に戻す場合は次を実行します。旧PATが失効済み・期限切れの場合は拒否します。

```sh
sudo /opt/azure-devops-mcp/azdo-pat rollback --activate
```

新旧PATの両方が使えない、または復旧後のMCPも確認できない場合は`manual_intervention`とします。通信・サービス設定を修復してから`recover`を再実行してください。新しいPATが必要な場合は手動発行し、次の緊急復旧で入力できます。この経路は`manual_intervention`の場合に限り、起動中MCPへの事前接続を要求しません。

```sh
sudo /opt/azure-devops-mcp/azdo-pat recover -expires '2027-05-01T00:00:00Z'
```

緊急復旧も新PATの検証・再起動・稼働確認を行い、失敗した以前のトランザクションはroot専用の履歴へ残します。過去の未使用PATの失効も管理者が行います。

更新状態は`pat/private/activation.json`、過去の状態は同じディレクトリの`history-*.json`に保存します。秘密は含みませんがroot専用です。journalを直接編集・削除して更新中の保護を解除しないでください。設定を変更した場合、復旧前に元の確認対象設定へ戻す必要があります。

### 稼働確認と互換性

内部ソケットは`/run/azure-devops-mcp/control.sock`です。親ディレクトリ0700、ソケット0600に加え、呼出元UID=0を検査します。公開HTTPやMCPから更新操作は提供しません。

新規保存するcredentialはPATとランダムな世代IDを同じ暗号化データに含めるv2形式です。MCPは起動時に同時に読み込みます。旧形式も読み取り可能で、初回自動切替時には旧PATをv2で暗号化した復旧用コピーを用意します。旧世代を上書きしません。古いバージョンのMCPはv2を読めないため、PATを更新する前にCLIとMCPを同じ新バージョンへ更新してください。

MCPの`get_pat_status`では`loaded_generation`、`generation_matches`、最後の成功時刻`remote_verified_at`を確認できます。未検証の場合は成功時刻を返しません。成功時刻はその時点のアクセス成功を示すもので、以降の失効や権限変更を保証しません。CLIの`status`はローカルの期限・更新journalを表示し、実行のたびにMCPへ接続するものではありません。

第1段階では発行API、Entraログイン、自動失効、24時間の監視・猶予、自動ファイル削除は実装しません。期限チェックtimerの有効化によってPAT切替が実行されることもありません。再起動中は進行中のMCPリクエストが失敗する場合があります。

## 手動更新

Azure DevOpsで新しいPATを発行します。既存PATの再生成では旧値が直ちに使えなくなる可能性があるため、ロールバック可能な期間は新旧を並存させます。

```sh
sudo /opt/azure-devops-mcp/azdo-pat update -expires '2027-05-01T00:00:00Z'
sudo systemctl restart azure-devops-mcp.service
sudo systemctl status azure-devops-mcp.service
sudo /opt/azure-devops-mcp/azdo-pat test
```

続けて実際のMCPクライアントから`get_work_item`などを実行してください。`azdo-pat test`は保存したPATを検証し、稼働中MCPがそれを読み込んだことまでは検証しません。`/healthz`だけでもAzure DevOpsへの認証成功は確認できません。MCP経由の正常動作を確認した後、Azure DevOpsの画面から旧PATを手動失効します。

`--activate`を付けない操作では、再起動と稼働確認は手動です。自動切替を使う場合は上記の第1段階の手順を使用します。
段階別の設計と第2段階以降の計画は[自動更新の設計](DESIGN_3.md)を参照してください。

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

### まず `systemctl status` を見る

MCPサービスが稼働中なら、`systemctl status` の `Status:` 行にPATの状態と**次に実行すべきコマンド**が出ます。

```sh
systemctl status azure-devops-mcp
```

```text
● azure-devops-mcp.service - Azure DevOps read-only MCP server
     Active: active (running) since ...
     Status: "PAT error: PAT の有効期限が切れています（期限 2026-12-07、2 日前に超過） / → 新しい PAT を発行して sudo azdo-pat update --activate -expires '<新しい期限>' を実行してください"
```

| 表示 | 意味 | 対処 |
|---|---|---|
| `PAT ok: …` | 正常 | なし |
| `PAT warning: …期限が近づいています` | 残り14日以内 | 期限前にPATを更新 |
| `PAT error: …有効期限が切れています` | 期限切れ | 新しいPATに更新 |
| `PAT error: PAT が未設定です` | 未登録 | `azdo-pat register` |
| `PAT error: …古い PAT を使い続けています` | 切替が反映されていない | `systemctl restart azure-devops-mcp` |
| `PAT error: …切替が未完了です` | 切替が中断 | `azdo-pat recover` または `rollback` |

起動時にPATが未設定または期限切れの場合、`ExecStartPre` が失敗して**サービスは起動しません**。`systemctl status` は `failed` となり、`journalctl -u azure-devops-mcp` に同じ対処案が記録されます。起動してから初回リクエストで失敗するより、起動しない方が原因が分かりやすいためです。

### 詳細を確認する

```sh
azdo-pat doctor                 # すべての所見と対処（root 不要）
azdo-pat doctor --quiet         # 正常時は何も表示しない（スクリプト向け）
azdo-pat doctor --systemd-status  # systemd Status= に出す1行
azdo-pat status                 # JSON で全項目
```

`doctor` の終了コードは、0＝対処不要、3＝対処が必要、1＝引数・読み取りエラーです。

```sh
sudo /opt/azure-devops-mcp/azdo-pat status
sudo /opt/azure-devops-mcp/azdo-pat check
```

`status`およびMCPの`get_pat_status`は登録日時、申告された期限、残日数、状態だけを返します。PATやそのハッシュは返しません。`valid`は申告された期限がまだ遠いという意味で、Azure DevOps側の失効・権限変更は判定しません。MCPにメタデータパスが未設定なら`unmanaged`を返します。読み取り不能・破損時はエラーです。

期限情報はディスク上の現在の世代の情報です。v2の場合は稼働中MCPの読み込み世代との一致も表示します。従来形式では読み込み世代を特定できず、追加項目は省略します。

`check`は14日前、7日前、3日前、期限切れの閾値を経過したときに通知します。停止中に複数の閾値を通過した場合は最も緊急の閾値を通知します。同じ世代・閾値の通知は重複抑制し、失敗した送信は次の実行時に再試行します。送信成功後の記録前に異常終了した場合は再送されることがあります。期限切れの通知が成功した後は毎日再送しません。

通知は`notification.method: stdout`または`webhook`です。stdoutは手動実行時には端末、systemd実行時にはjournalに出ます。WebhookはHTTPSのみで、`{"text":"..."}`をPOSTします。リダイレクトは拒否し、本文にPATは含めません。Webhook URLは秘密を含む場合があるため設定はroot所有0600を維持してください。`check`の終了コード0はチェック・必要な通知の成功を表し、PATが期限内であることを意味しません。

毎日チェックするtimerユニットを同梱していますが、インストーラは有効化しません。定期実行を採用する場合に管理者が次を実行します。

```sh
sudo systemctl enable --now azdo-pat-check.timer
systemctl list-timers azdo-pat-check.timer
journalctl -u azdo-pat-check.service
```

## 秘密情報の扱い

`/etc/azure-devops-mcp/pat.yaml`は秘密を含まないため`0640 root:azuredevops-mcp`とします。
サービスユニットの`ExecStartPre=/usr/bin/azdo-pat doctor`は`User=azuredevops-mcp`で実行され、
このファイルを読む必要があるため、`0600 root`では起動が
`azdo-pat: cannot read PAT management configuration`で失敗します。
(`azure-devops-mcp.env`は`MCP_AUTH_TOKEN`を含むので`0600 root`のままにします。)

PAT本体は暗号化ファイルでは0600、メタデータはPATを含まない0644です。ストアのディレクトリはroot所有0755とし、サービスユーザーはメタデータだけを直接読めます。systemdがcredentialを復号し、MCPは`$CREDENTIALS_DIRECTORY/azure-devops-pat`から読み込みます。復号結果を通常ファイルや環境変数へコピーしません。

Goプロセスはコアダンプとdumpabilityを無効化し、systemdユニットも`LimitCORE=0`を設定します。暗号化・復号コマンドのエラー詳細をそのままログへ転送しません。Goの不変文字列や実行時内部のコピーの完全消去は保証できず、実行中の認証にはメモリ上にPATが存在します。root・カーネル侵害からの秘匿を保証する方式ではありません。

### TPM2を使う場合のサンドボックス制約(必須)

`host+tpm2`で暗号化したPATは、systemdが**ExecStartより前**に`/dev/tpmrm0`を使って復号します。
このためユニットで`PrivateDevices=true`を設定すると復号に失敗し、サービスは起動しません。

```text
Failed to open specified TCTI device file /dev/tpmrm0: Operation not permitted
azure-devops-mcp.service: Failed to set up credentials: Protocol error
Main process exited, code=exited, status=243/CREDENTIALS
```

必要な設定は次の2つです。

```ini
PrivateDevices=false
SupplementaryGroups=tss
```

`/dev/tpmrm0`は`crw-rw----`の所有者`tss`なので、サービスユーザーを`tss`グループに加えます
(グループが存在しない環境では無害)。`ai-task-bridge`も同じ理由で同じ設定を使っています。

なお、`PrivateDevices=false`にしても`ProtectSystem=strict`、`ProtectHome`、
`RestrictNamespaces`、`MemoryDenyWriteExecute`、`CapabilityBoundingSet=`などの
他の制限は有効なままです。デバイス分離のみを外す形でTPMと両立させます。

TPMを使わずデバイス分離を維持したい場合は、`host`鍵のみで暗号化してください
(`systemd-creds encrypt --with-key=host`)。
