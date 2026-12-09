# PAT自動更新の仕様案

作成日: 2026-12-09

状態: 第1段階（A）の実装を追加。第2段階（B）と認証移行（C）は設計案。実TPM2・systemd・実組織での受入は別途必要。

## 0. 第1段階の実装範囲

第1段階は`update --activate`、`rollback --activate`、`recover`、`confirm-retirement --transaction ID`を実装する。共用設定は`configs/activation.example.yaml`、実際の手順は[PAT運用手順](PAT_OPERATIONS.md)に記載する。

切替成功後は直ちに`manual_retirement_required`となり、旧PATの手動失効後の申告で`completed`となる。第1段階では24時間の猶予監視・自動失効・通知outbox・旧ファイルの自動削除・Entra認証は実装しない。未完了処理の再開は管理者が`recover`で明示的に行う。

新旧両方が利用不能の場合に備え、`manual_intervention`に限り`recover --expires RFC3339`で新しい手動発行PATを入力して復旧できる。以前のトランザクションはroot専用履歴へ保存する。

以下の節は全段階を含む設計である。段階B向けの`rotation:`設定や`login`・`rotate`コマンドは未実装であり、現行設定に追加しない。

## 1. 目的と採用方針

[DESIGN_2.md](DESIGN_2.md)のPATライフサイクル管理を拡張し、新PATの検証、暗号化保存、MCPサービスへの反映、稼働確認、旧PATの失効までを管理する。[現在の手動運用](PAT_OPERATIONS.md)は引き続き利用できるようにする。

対象はAzure DevOps Servicesに接続する単一Linuxホスト・systemd・TPM2環境。複数ホスト、Azure DevOps Server、コンテナ内でのPAT発行、MCPクライアントからの更新操作は対象外とする。PATはこのMCP専用とし、他サービスとの共有を禁止する。共有PATを自動失効すると他サービスが停止するため、自動失効の有効化前に専用であることを管理者が確認する。

次の順序で実装する。

| 段階 | 自動化する範囲 | 人が行う操作 |
|---|---|---|
| A: 切替の自動化（先行実装） | 入力済み新PATの検証、保存、再起動、稼働確認、失敗時の復旧 | PAT発行、実際の期限の入力、旧PATの失効 |
| B: 発行を含む自動更新 | APIでの新PAT発行・期限取得、Aの処理、猶予後の旧PAT失効 | Entra初回ログイン、必要時の再認証、障害対応 |
| C: 将来の認証移行 | Entraトークンを使ってWork Itemsに直接アクセス | 組織側のアプリ・アクセス権設定 |

段階Aを先に採用する。段階Bは組織の認証ポリシーとAPI利用の検証後に有効化する。段階CはPAT更新から独立した後続設計とする。自動更新は既定で無効とし、既存timerの有効化だけで新PATが発行・失効されることはない。

## 2. 外部サービスの制約

### 2.1 PAT管理APIと認証

PAT Lifecycle Management APIはユーザー委任のMicrosoft Entraアクセストークンを必要とする。既存PATを使って次のPATを発行する方式は採用できない。サービスプリンシパルやマネージドIDも、このPAT管理の認証方式には使用しない。管理API向けの`vso.pats`と、発行PATに付けるWork Items読み取り権限`vso.work`は別の権限として扱う。[MicrosoftのPAT管理説明](https://learn.microsoft.com/en-us/azure/devops/organizations/accounts/use-personal-access-tokens-to-authenticate?view=azure-devops#manage-pats-with-the-lifecycle-management-apis)

このため、無期限・完全無人のPAT更新は保証しない。バックグラウンドでのトークン取得が拒否された場合は`auth_required`へ移行し、管理者に通知する。パスワードの保存、ROPC、MFAの迂回、timerからの対話ログインは行わない。

### 2.2 期限とAPIバージョン

PATの期限を「必ず90日」と決め打ちしない。段階Aは発行画面の値、段階BはAPI応答の`validTo`を実際の期限として保存する。希望の寿命と実際に発行された期限は分ける。更新判定はUTCの時刻差を使い、残日数の整数表示では判定しない。

段階Bでは既存PATの期限延長や再生成ではなく、別の新PATを作り、新旧を一時的に並存させる。API要求は組織を限定し、`allOrgs: false`、`scope: vso.work`を指定する。応答の`authorizationId`、期限、スコープ、対象組織を検査し、PAT本体は保存処理にだけ渡す。[Create API](https://learn.microsoft.com/en-us/rest/api/azure/devops/tokens/pats/create?view=azure-devops-rest-7.1)

初期実装のAPIバージョンは個別リファレンスに合わせて`7.1-preview.1`に固定する。Microsoftの概要ページでは`7.1`表記もあるため、実装前にテスト組織でCreate・List・Get・Revokeの組合せを検証する。自動フォールバックや実行中のバージョン変更は行わない。HTTP成功だけでなく`patTokenError`などの業務エラーも判定する。

## 3. コマンドと設定

段階Aの`update --activate`、`rollback --activate`、`recover`は実装済み。`login`、`auth-status`、`rotate`は将来案であり、現行CLIでは使用できない。段階Aの追加の手動失効確認・緊急復旧コマンドは第0節と運用手順に記載する。

| 操作 | 仕様案 |
|---|---|
| `azdo-pat update --activate` | 段階A。従来の対話入力後、再起動と稼働確認まで実行する |
| `azdo-pat login` | 段階B。Entraへ対話ログインし、暗号化した認証キャッシュを作成・更新する |
| `azdo-pat auth-status` | 秘密を含まないログイン状態と、直近の認証エラー分類を表示する |
| `azdo-pat rotate` | 段階B。期限判定、進行中処理の再開、必要時の発行・切替・失効処理を行う |
| `azdo-pat rotate --dry-run` | 状態、期限、設定を検査する。PATの発行・切替・失効・再起動は行わない |
| `azdo-pat recover` | 保存済み更新処理を照合し、稼働確認または安全な復旧を試みる |
| `azdo-pat rollback --activate` | 復元可能性を検査して旧世代へ切替・再起動・稼働確認する |

`rotate`に期限判定を無視するオプションは初期実装では用意しない。通常の`update`、`rollback`の意味を変えず、サービス操作を行う場合は`--activate`を明示する。更新操作はrootに限定する。PATを受け取る引数・環境変数は追加しない。`--dry-run`はネットワークでの遠隔状態照会を許すが、認証キャッシュを含め永続状態を書き換えず、バックグラウンド認証が必要なら「認証確認未実施」と明示する。

```yaml
# 追加予定。現行Configは未知フィールドを拒否するため、今は設定しない。
rotation:
  enabled: false
  mode: manual_issue          # manual_issue / delegated_issue
  renew_before: 336h          # 実際の期限の14日前
  requested_lifetime: 720h    # 希望30日。組織ポリシーに合わせて設定
  minimum_candidate_lifetime: 504h # 更新閾値14日 + 猶予1日より十分長い21日
  revoke_old: false           # 段階Bでのみ指定可。明示的に有効化する
  overlap: 24h
  service_unit: azure-devops-mcp.service
  control_socket: /run/azure-devops-mcp/control.sock
  restart_timeout: 60s
  verify_timeout: 120s
  verify_interval: 10s
  operation_timeout: 5m
  max_pending_age: 48h
  probes:
    - project: your-project
      work_item_id: 12345     # 管理者が用意する、削除しない確認用Work Item
  entra:
    tenant_id: your-tenant-id
    client_id: your-public-client-id
    cache_file: /var/lib/azure-devops-mcp/entra/cache.cred
```

`minimum_candidate_lifetime > renew_before + overlap`を必須とする。`operation_timeout`は通信・再起動の合計上限であり、24時間の猶予を含めない。候補PATの実際の期限が必要期間に満たない場合、既存PATの期限や要求寿命を自動延長せず停止・通知する。初期実装では対象サービス名とソケットパスを上記値に固定し、任意コマンドや任意unitを実行できる設定は提供しない。

## 4. 段階BのEntra認証

管理者が対象テナントのアプリ登録、ユーザー委任権限、同意、対象ユーザーのAzure DevOpsアクセス権を準備する。個人の普段使いの認証キャッシュやAzure CLIのログイン状態には依存しない。

サーバー上の初回ログインは、組織が許可する場合にDevice Code Flowを採用する。許可されない場合はAuthorization Code Flow + PKCEの追加を別途設計し、Device Code Flowの強行やパスワード認証への切替は行わない。[Entra Device Code Flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-device-code)

MSAL Go等のMicrosoft公式ライブラリで、対話ログインとサイレント取得を分離する。Azure DevOpsリソースの委任権限`vso.pats`を必要最小限で同意させる。`offline_access`を含む要求スコープの具体的な組合せ、対象リソース、public clientの設定は、採用SDKとテナントでの接続試験で確定する。CLIログイン自体にclient secretは保存しない。

アクセストークンは原則メモリ内に置き、SDKが管理する更新可能な認証キャッシュを`host+tpm2`で暗号化して保存する。キャッシュの更新も一時ファイル、fsync、renameで置換する。平文のキャッシュファイルは作らず、秘密はsystemd-credsの標準入力で渡す。認証キャッシュ専用ロックを取り、PAT更新ロックとの取得順を固定する。

リフレッシュトークンにも失効・再認証がある。トークン更新後は最新のキャッシュを保存し、更新失敗時に古い状態を無条件で上書きしない。SDKのキャッシュ更新成功とPAT発行成功は別の処理として記録する。[Entraリフレッシュトークン](https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens)

`interaction_required`、`invalid_grant`、同意不足、ユーザー無効化は短時間の再試行を繰り返さず、再ログインを要求する。手動操作以外ではログイン用URLやコードを通知先へ送らない。MCPサービスはこの管理用キャッシュを読めない権限にする。

## 5. 保存形式と責務の分離

### 5.1 不変条件

1. 切替前に候補PATの検証、暗号化、復号確認、永続化を完了する。
2. 新世代の稼働確認が完了するまで旧PATを失効しない。
3. 更新途中は1件だけとする。手動更新も同じロックと進行中処理の検査を通す。
4. 失効は追跡できる専用PATの`authorizationId`だけに対して行う。表示名検索だけで失効対象を決めない。
5. 更新元と更新先の世代はランダムIDで識別し、PATのハッシュや一部文字列を識別子にしない。
6. 認証情報の原文、HTTPヘッダ、API応答本文をログ・通知・MCPに出さない。

### 5.2 ストアの拡張

`Store.Install`の互換性を保ち、候補の準備と切替を分離する。段階Aでは`Prepare`と内部切替処理、`Activator`による更新・復旧を実装している。

| 処理 | 責務 |
|---|---|
| `Prepare` | 検証済みPATと期限情報を候補世代へ保存する。`current`は変えない |
| `Activate` | journalを先に永続化してから`current`をアトミックに切り替える |
| `VerifyLoaded` | 稼働中MCPが対象世代で遠隔APIにアクセスできることを確認する |
| `Restore` | 明示した旧世代の利用可能性を検査し、切替・再起動・再確認する |
| `Finalize` | 猶予経過後の失効、結果の照合、完了記録を行う |

従来の`Install`はこれらの組合せとして互換性を保つ。ロールバック先は更新開始時に固定する。`previous`を何度もたどって未知の世代を復元しない。

```text
/var/lib/azure-devops-mcp/
  pat/
    .lock
    current -> <generation>
    <generation>/
      pat.cred
      metadata.json
    private/
      rotation.json
      generations/<generation>.json
  entra/
    cache.cred
```

公開メタデータは従来の登録日時・期限に、スキーマ版、ランダム世代ID、`expiration_source`（`operator` / `azure_devops_api`）を加える。PAT管理ID、トランザクションの詳細、認証状態はroot専用の`private/`へ置く。`private/`と`entra/`は0700、内容は0600とする。MCPへ返す状態は明示した公開型に詰め直す。

`rotation.json`には`transaction_id`、`phase`、旧・新世代ID、管理対象PAT ID、開始・更新時刻、`next_attempt_at`、猶予終了時刻、試行回数、エラー分類を保存する。PAT本体やEntraトークンは保存しない。状態更新は一時ファイルへの書込、fsync、rename、ディレクトリfsyncで行う。破損時はAPIによる発行・失効を止め、手動復旧へ移す。

### 5.3 読み込んだ世代の証明

現在の`get_pat_status`はディスク上のメタデータを読むため、サービスが新PATを読み込んだ証明にはならない。PATと世代IDを別ファイルから読むだけでも、切替境界をまたぐ可能性がある。

新形式では暗号化credentialの中に`schema_version`、ランダム`generation`、`pat`を同梱し、systemdの単一credentialとして復号・受け渡しする。MCPは起動時にその1つの内容からPATと世代IDを同時に読み込む。世代IDは暗号化前に割り当てる。従来のPAT文字列形式も読めるようにするが、その状態では`loaded_generation: unknown`とし、自動失効を許可しない。移行時は旧形式の旧世代と新形式の新世代の双方へ戻せることを検証する。

systemdのcredentialは起動時にサービスへ渡されるため、保存先の切替だけで稼働中サービスのPATが更新されたとは扱わない。[systemd.execのcredential仕様](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html)

## 6. 更新処理

### 6.1 開始条件

段階Bの`rotate`は排他ロック取得後、未完了処理があれば先に再開する。未完了処理がなければ、`enabled`、認証状態、時刻同期、ストア整合性、専用PAT登録を検査し、`expires_at - now <= renew_before`のときだけ開始する。

APIで管理IDを持たない既存の手動登録PATは自動失効対象にしない。移行時に管理者が正確な管理IDと所有者・組織を確認して登録するか、最初の一度は旧PATを手動失効する。PAT本体から管理IDを推測しない。期限切れでも、Entra認証が利用できれば新規発行による復旧を試みられるが、旧PATへのロールバック可能性とは区別する。

### 6.2 切替手順

1. ランダムなトランザクションIDと候補世代IDを生成し、旧世代を固定して`planned`を永続化する。
2. 段階Aは対話入力、段階BはEntra認証とCreate APIで候補PATを得る。要求前に発行意図を記録し、応答を検査する。
3. 候補PATで設定された全プロジェクトの確認用Work Itemを読む。期限・組織・要求スコープも検査する。1件でも失敗したら切り替えない。空の検索結果だけで成功にしない。
4. PATと世代IDを一緒に暗号化し、候補ファイルを永続化・復号確認する。検証済み候補の保存後に`prepared`を記録する。
5. `switch_pending`を永続化してから`current`を候補へ切り替え、ストアのディレクトリをfsyncする。
6. 対象MCPサービスを再起動する。systemdが再起動を受理したこと、起動状態を確認する。
7. 下記の内部制御ソケットで、候補世代による稼働中MCPのアクセスを確認する。
8. 10秒間隔で3回連続成功したら`verified`、続けて`grace`へ移行する。猶予終了時刻は稼働確認の完了時刻から計算する。
9. ロックを解放して終了する。猶予中の監視・最終処理は次のtimer実行で行い、1プロセスを24時間待機させない。

この各操作の前後をjournalで識別する。全体タイムアウト時もjournalを消さず、次の実行で実状態と照合する。

### 6.3 稼働中MCPの検証

MCPサービスにUnix domain socketの内部制御APIを追加する。HTTP公開ポート、Caddy、通常のMCPツールには公開しない。

| 項目 | 仕様 |
|---|---|
| 接続先 | `/run/azure-devops-mcp/control.sock` |
| 権限 | systemdの`RuntimeDirectory`で作成。ディレクトリ0700、ソケット0600 |
| 認可 | Linuxのpeer credentialで呼出元UID=0を確認する |
| 要求 | ランダムな検証ID、期待世代ID。対象Work ItemはMCP起動設定に固定する |
| 処理 | 起動時に読み込んだ世代を比較し、稼働中の同じRESTクライアントで全確認用Work Itemを取得する |
| 応答 | 検証ID、読み込んだ世代、プロセス起動ID、結果分類、実施時刻のみ |

レスポンスはキャッシュせず、要求ごとに遠隔APIへアクセスする。Work Item本文、PAT、Authorizationヘッダは返さない。世代不一致は遠隔アクセス前に失敗とする。確認用Work Itemの設定はCLI側とMCP側で同じファイルから読み込み、不一致は起動・更新前に検出する。

`systemctl is-active`、`/healthz`、ディスク上の`get_pat_status`、CLI単独の`test`だけでは成功扱いにしない。通常のMCP認証用Bearerトークンを更新CLIへコピーする必要もない。この内部検証で通信障害や権限変更が分かっても、PAT故障と断定せず、エラー分類を保持する。

再起動では進行中MCPリクエストの一部が失敗し、クライアントの再試行が必要になる場合がある。単一プロセス構成で無停止を保証しない。

## 7. 猶予と旧PATの失効

猶予中は新規PATを発行せず、各実行で同じ世代・プロセスの稼働状態を確認する。失敗時は原因を分類し、復元可能なら旧世代への復旧処理へ移る。次の更新までの余裕が足りない、または`max_pending_age`を超える場合は、無制限に世代を作らず運用介入を要求する。

旧PATの自動失効には次のすべてを必要とする。

- 段階Bで`revoke_old: true`が明示されている。
- 旧PATの正確な`authorizationId`、所有者、対象組織が登録され、このMCP専用である。
- `current`、内部制御APIの読み込み世代、トランザクションの候補世代が一致している。
- 猶予が経過し、失効直前の稼働確認が再び成功している。
- 復旧要求や未処理の稼働障害がない。

`revoke_pending`を永続化し、Entra認証で旧PATをRevokeする。対象IDは新PATと異なることを直前に再検査する。成功または照会で失効済みが確認できた場合に`completed`を記録する。[Revoke API](https://learn.microsoft.com/en-us/rest/api/azure/devops/tokens/pats/revoke?view=azure-devops-rest-7.1)

失効要求のタイムアウト時は、旧PATをまだ使えるとも失効したとも決めつけない。照会で結果が確定するまで`revoke_unknown`として保持し、この旧PATへの自動ロールバックを禁止する。権限不足や照会失敗を「失効済み」と解釈しない。新PATの稼働が正常なら維持し、照合と通知を続ける。失効のネットワーク処理はローカルに取り消せる操作ではない。

段階Bで`revoke_old: false`の場合は、猶予後に`manual_retirement_required`へ移る。段階Aでは猶予監視を行わず、稼働確認直後に同じ状態へ移る。管理者が旧PATの手動失効結果を登録するまでは「更新完了」と表示しない。初期実装は未完了の旧世代を1つに制限し、放置によるPAT増殖を防ぐ。この状態での次回期限接近は警告・介入要求とする。

失効が確定した旧PATは復元不可と表示する。暗号化旧ファイルは既定7日保持後、未参照であることを検査して削除する。削除は監査用の非秘密メタデータを残し、ストレージ上の完全消去を保証するものとはしない。

## 8. 障害・中断からの復旧

| 状態・障害 | 次回実行・復旧動作 |
|---|---|
| 認証取得、候補検証、暗号化が失敗 | 旧世代を維持。候補が遠隔発行済みなら管理対象として後始末を記録する |
| Createの応答を受け取れない | `create_unknown`を保存。POSTを自動再送しない。以下の照合手順へ進む |
| 発行応答後、秘密保存前に停止 | 管理IDまたは発行意図で孤立候補を調べる。PAT本体を再取得できると仮定しない |
| 候補保存後、切替前に停止 | 候補の整合性を確認し、再発行せず既存候補で再開する |
| 切替直前・直後に停止 | journalだけで断定せず、`current`と稼働中世代を照合して確認または復旧する |
| サービス再起動または新世代検証が失敗 | 旧PATを直接検証。利用可能なら旧世代へ切替・再起動・内部検証する |
| 新旧両方の遠隔検証が失敗 | 外部障害・権限変更の可能性を通知。旧PAT失効・候補削除・切替のループを止める |
| 旧PATが期限切れ・失効済み | 復元しない。候補を保持し、新世代復旧または手動発行へ進む |
| 旧世代へ戻したが稼働確認も失敗 | `manual_intervention`。候補・旧世代・journalを保持し、それ以上自動操作しない |
| 旧PAT失効の応答が不明 | `revoke_unknown`。新世代を維持し、遠隔状態を照合する |
| 再起動後に新世代が読めていない | 検証失敗。猶予開始・旧PAT失効を禁止する |
| journal破損、時刻同期不良、TPM利用不可 | 発行・切替・失効を停止。状態と秘密を保持して通知する |

Createには本設計で保証できる冪等キーがないため、HTTP層の一般的なPOST自動リトライを使用しない。発行前に記録したランダムなトランザクションIDを表示名に含め、Listのページングをすべて処理して候補を照合する。表示名だけでなく所有ユーザー、組織、作成時間帯、スコープを一致させる。複数候補・不一致は自動判断しない。記録済みの管理IDがあれば必ずそれを優先する。

応答喪失で秘密を保存できなかった孤立PATは、正確な対象が確認できた場合だけ失効する。照合できなければ`manual_intervention`へ移し、次のPATを無制限に発行しない。失敗候補の後始末を行う場合も、その候補が`current`でも稼働中世代でもなく、復旧に使う候補でもないことを確認する。

猶予期間はロックを保持しない。各timer実行・手動操作は同一のストアロックを取得し、進行中処理を検査する。従来の`update`や`rollback`を含め、未完了journalを無視した世代変更を拒否する。運用者は`recover`で既存処理を収束させる。プロセス強制終了によるロック解放を更新完了と扱わない。

## 9. 定期実行・再試行・通知

段階B用に`azdo-pat-rotate.service`と`azdo-pat-rotate.timer`を追加する。`OnCalendar=hourly`、ランダム遅延、停止中の実行漏れを補う`Persistent=true`を採用する。期限の14日前から開始することで、認証復旧・一時障害に対応する時間を残す。

サービスはrootのoneshotとし、書込先をPATストア、Entraキャッシュ、必要なランタイム領域に限定する。TPMアクセスとsystemdへの固定サービス操作に必要な権限は実機で検証する。既存MCP用の`PrivateDevices=true`等をそのままコピーしてTPMを利用不能にしない。timerはインストーラで有効化しない。

GET等の安全な照会は429・一時的5xx・通信障害に限り、`Retry-After`と指数バックオフ・ジッターを使って時間上限内で再試行する。Createは結果不明時の照合を優先する。Revokeも結果不明時は照合へ移る。全体で5分、サービス側の停止上限は復旧記録用の余裕を加えて設定する。

`next_attempt_at`は1分、5分、15分、その後最大1時間のバックオフを基本にする。ただし実際の起動機会はtimerの次回起動以降であり、分単位の即時再試行を保証しない。短い再試行が必要な安全な照会は同一oneshotの時間上限内で行う。認証要求、設定誤り、権限不足はバックオフ再試行では直らないため通知・介入要求へ分類する。

通知は既存のstdout／Webhookを再利用し、次を追加する。

- 更新開始、切替成功、旧PAT失効完了。
- 再認証要求、候補検証失敗、ロールバック成功・失敗。
- 発行・失効の結果不明、手動対応要求、猶予の長期化。
- 従来の14日・7日・3日・期限切れ通知。更新開始通知とは別に重複抑制する。

通知にはトランザクションID、段階、エラー分類、期限、対応方法を載せる。トークン値、Entraログインコード、HTTP応答本文は載せない。送信失敗を更新処理の失敗と混同せず、通知用outboxを保存して再送する。送信直後の停止では重複し得ることを明示する。

## 10. MCPとログの公開範囲

`get_pat_status`は読み取り専用のままとし、既存の期限情報に、保存先世代・読み込み世代の一致、更新の公開状態、最後の正常確認時刻、ロールバック可否を追加する。現在の`valid`は遠隔有効性の保証ではないため、`remote_verified_at`と区別する。追加項目を省略可能にして既存クライアントとの互換性を保つ。

MCPからPAT取得、Entraログイン、PAT発行、失効、再起動、任意の制御API実行を行うツールは追加しない。外部Work Item本文を更新処理の設定・命令として解釈しない。

管理用APIクライアントはWork Itemsの読み取り専用クライアントと別パッケージに置く。読み取り専用であるというMCPの性質を維持し、ライフサイクルAPIの書込権限をMCPへ渡さない。ログは操作種別・ランダムID・状態遷移・ステータス分類を許可リストで構築する。秘密を含む構造体の`%v`出力、HTTPデバッグダンプ、子プロセスstderrの無加工転送は禁止する。

## 11. 実装対象

| 対象 | 追加・変更内容 |
|---|---|
| `internal/pat/store.go` | 準備・切替・指定世代復旧の分離、credential形式v2 |
| `internal/pat/rotation.go`（新規） | 状態遷移、journal、復旧、猶予と失効判定 |
| `internal/pat/lifecycle/`（新規） | PAT管理API専用クライアント、厳密な応答処理・照合 |
| `internal/auth/entra/`（新規） | ユーザー委任認証、暗号化キャッシュ、再認証判定 |
| `cmd/azdo-pat/` | 段階別の追加コマンド、終了状態、秘密を含まない診断 |
| MCP起動処理・`internal/mcp/` | 起動時世代の保持、内部検証ソケット、公開状態の拡張 |
| `internal/config/` | CLI・MCPで共用する確認対象設定、互換性と値の検証 |
| `deploy/systemd/` | runtime directory、更新service・timer、権限の実機検証 |
| インストーラ・運用手順 | 明示的な導入・移行・有効化・再認証・障害復旧 |

`auth.Provider`はWork Itemsへの認証を担う既存の役割を維持する。段階Bの管理用ユーザー委任認証を、現在スキャフォールドであるclient credentials型`EntraIDProvider`と混同しない。

## 12. 検証・受入条件

### 自動テスト

- 更新閾値、希望期限と実期限、短すぎる候補、期限切れ、時刻逆行を検証する。
- 候補不正、401、403、空結果、部分取得失敗では切り替えない。
- 暗号化・復号・fsync・rename失敗時、旧世代とメタデータが混在しない。
- 各状態遷移の直前・直後でプロセスを停止し、再開しても重複発行・誤失効しない。
- 古いプロセスの`/healthz`が成功しても、期待世代と違えば検証は失敗する。
- 期待世代が一致しても遠隔APIアクセスに失敗したら成功扱いしない。
- 新世代失敗、旧世代失効、新旧両方失敗、復旧失敗の各分岐を確認する。
- 同時の手動更新・復元・timer、未完了処理の放置を検証する。
- Create応答喪失、PAT保存前停止、Listの複数ページ・候補重複を検証する。
- Revoke応答喪失、失効後のjournal更新失敗でも旧PATへ戻さない。
- 通知障害・再送、Entraキャッシュ保存失敗、再認証要求を検証する。
- 生PAT、Basicのbase64表現、Entraトークンがログ・エラー・MCP応答・通知に含まれない。

### Linux実機・テスト組織での受入

段階Aは、実TPM2で暗号化し、systemd経由でMCPへ反映し、内部APIで読み込み世代と実Work Item取得を確認する。再起動失敗を発生させて復旧できることまでを受入条件とする。

段階Bは、対象テナントでの委任権限・同意・非対話取得、Create・List・Get・RevokeのAPI版と応答、組織の期限ポリシーを先に検証する。テスト専用PATを用い、失効確認まで実施する。実運用PATを試験のために失効しない。

本番有効化前には、対象PATがMCP専用であること、確認用Work Item、通知先、再認証できる管理者、期限切れ時の手動復旧手順を確定する。導入は無効状態で行い、まず段階Aを運用し、その後段階Bを明示的に有効化する。

## 13. 第2段階実装前に確定する事項

1. 組織がDevice Code Flowと`vso.pats`のユーザー委任利用を許可するか。
2. Entraアプリ登録・同意・専用ユーザーの運用担当と再認証の手順。
3. APIバージョン、SDKと委任スコープ要求の具体的な組合せ。
4. 組織ポリシーに適合するPAT寿命、更新閾値、猶予、保持日数。
5. 各対象プロジェクトの確認用Work Itemと、旧PATを共有していないこと。

認証ポリシー上、定期的な対話が避けられず運用目的を満たせない場合、段階Bの自動化を無理に続けず、Work ItemsへのEntra直接認証（段階C）を優先して比較検討する。
