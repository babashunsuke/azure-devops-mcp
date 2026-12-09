# Debian／Ubuntuパッケージ

`.deb`にはMCPサーバー、PAT管理CLI、systemdユニット、設定のひな形、運用手順を含めます。PAT、ローカル設定、既存の暗号化credential、Goビルドキャッシュは含めません。
Go標準ライブラリと実際にリンクする依存モジュールのライセンス文書も`/usr/share/doc/azure-devops-mcp/licenses/`へ同梱します。

対象はamd64／arm64、実行環境はsystemd 252以降です。Debian 12以降、Ubuntu 24.04以降を想定します。PATを`host+tpm2`で暗号化する運用には利用可能なTPM2が必要です。インストールするだけならTPMやPATは不要で、サービスも自動起動しません。

## 作成

Linux上でGo 1.26以降、Make、Git、dpkgのツール、標準のcoreutilsを使います。sudo、fakeroot、debhelperは不要です。

```sh
# ホストと同じアーキテクチャ向け
make deb

# amd64・arm64の両方
make deb-all

# 明示したバージョンで作成（例）
make deb-all DEB_VERSION=1.1.0-1

# パッケージの内容も検査（Python 3が必要）
make check-deb DEB_VERSION=1.1.0-1
```

生成先は`dist/azure-devops-mcp_VERSION_amd64.deb`と`dist/azure-devops-mcp_VERSION_arm64.deb`です。それぞれに`.sha256`チェックサムを付けます。`DEB_VERSION`未指定時は`0.0.0+git日時.コミットID[.dirty]-1`という開発版になります。リリース名を指定する場合は、配布する内容に応じてバージョンを指定してください。

同じコミットの未コミット変更を繰り返しビルドすると開発版のバージョンは同じになります。既に同じバージョンを導入済みのホストへ入れ直す場合は`apt install --reinstall ./対象.deb`を使うか、`DEB_VERSION`を更新します。

```sh
make deb DEB_ARCH=arm64 DEB_VERSION=1.1.0-1 DIST=dist/packages
```

スクリプト単独でも使えます。

```sh
sh scripts/build-deb.sh --arch amd64 --version 1.1.0-1 --output dist
sh scripts/build-deb.sh --help
```

常にソースから両実行ファイルをビルドします。以前の`bin/`を流用しません。Goモジュールの初回取得にはネット接続が必要です。ビルドは`-mod=readonly`で行い、`go.mod`と`go.sum`を書き換えません。

同じ内容・Goツールチェーン・バージョンでの比較には`SOURCE_DATE_EPOCH`を固定できます。archiveの所有者をrootに正規化し、ソースパス、VCS自動メタデータ、gzipの生成時刻を含めない構成です。ビルド対象に未コミット変更があっても、その内容が入るため配布前に差分を確認してください。

## インストール

対象ホストのアーキテクチャに合うファイルを選びます。例のバージョンは実際の生成物に合わせてください。

```sh
cd dist
sha256sum -c azure-devops-mcp_1.1.0-1_amd64.deb.sha256
sudo apt install ./azure-devops-mcp_1.1.0-1_amd64.deb
```

aptが`systemd`、`adduser`、`ca-certificates`、`init-system-helpers`の依存関係を解決します。インストール先にGoは不要です。

| 対象 | 配置先 |
|---|---|
| MCPサーバー | `/usr/bin/azure-devops-mcp` |
| PAT管理CLI | `/usr/bin/azdo-pat` |
| 設定 | `/etc/azure-devops-mcp/` |
| systemdユニット | `/usr/lib/systemd/system/` |
| 暗号化PAT・更新journal | `/var/lib/azure-devops-mcp/pat/`（実行時に作成） |
| credential参照 | `/etc/credstore.encrypted/azure-devops-pat.cred` |
| ドキュメント | `/usr/share/doc/azure-devops-mcp/` |

パッケージはサービスユーザー`azuredevops-mcp`と空のデータディレクトリを用意します。既存のcredential参照があればその内容を維持し、新規の場合だけ既定ストアへのシンボリックリンクを作成します。参照先が独自設定の場合は、PAT管理設定・MCPユニットとの整合を管理者が確認します。

PAT登録、サービス開始、期限チェックtimer、自動切替の有効化はすべて管理者が明示的に行います。

```sh
sudo editor /etc/azure-devops-mcp/azure-devops-mcp.env
sudo editor /etc/azure-devops-mcp/pat.yaml
sudo azdo-pat register -expires '2027-03-01T00:00:00Z'
sudo systemctl enable --now azure-devops-mcp.service
sudo azdo-pat test
```

組織名・プロジェクト名・MCP接続用Bearerトークンを設定し、実際のPAT期限を指定します。PAT本体はエコーなしプロンプトにだけ入力してください。第1段階の自動切替を使う場合は[PAT運用手順](PAT_OPERATIONS.md)の共用設定を有効化します。パッケージ版では、同手順の`/opt/azure-devops-mcp/azdo-pat`を`azdo-pat`または`/usr/bin/azdo-pat`に読み替えます。

## 更新

```sh
sudo apt install ./azure-devops-mcp_NEW_VERSION_amd64.deb
sudo systemctl restart azure-devops-mcp.service
```

設定3ファイルはdpkgのconffileとして管理します。管理者が編集していればdpkgの設定保持ルールに従い、必要時は旧設定を残すか新設定を使うかを確認します。古い設定を保持した場合、新しい項目の追加は運用手順に沿って管理者が行います。PAT世代とjournalはパッケージに含めず、更新時に上書きしません。[Debianの設定ファイル管理](https://www.debian.org/doc/debian-policy/ch-files.html#configuration-files)

パッケージ更新では実行中サービスを自動再起動しません。既に有効化したサービス・timerの状態も勝手に変更しません。設定とPAT更新処理が落ち着いていることを確認し、手動でMCPを再起動して新しい実行ファイルを読み込ませます。

## 手動インストールからの移行

`deploy/install.sh`のユニットは`/etc/systemd/system/`に配置され、パッケージのユニットより優先されます。古い`/opt`の実行ファイルを使い続ける事故を避けるため、それを参照するローカルユニットがあればパッケージの導入前検査で停止します。

既存設定・PATデータをバックアップし、PAT更新が進行中でないことを確認して、次の順序で移行します。

```sh
sudo systemctl stop azdo-pat-check.timer azdo-pat-check.service azure-devops-mcp.service
sudo mkdir -p /etc/azure-devops-mcp/manual-units-backup
sudo mv /etc/systemd/system/azure-devops-mcp.service /etc/azure-devops-mcp/manual-units-backup/
sudo mv /etc/systemd/system/azdo-pat-check.service /etc/azure-devops-mcp/manual-units-backup/
sudo mv /etc/systemd/system/azdo-pat-check.timer /etc/azure-devops-mcp/manual-units-backup/
sudo systemctl daemon-reload
sudo apt install ./dist/azure-devops-mcp_VERSION_amd64.deb
```

存在する手動ユニットだけを移動してください。独自のdrop-inや起動引数がある場合は、新しい`/usr/bin`のパスに合わせて見直します。既存設定がdpkgのひな形と異なる場合、保持する選択をしてください。データストアの既定パスは共通なので、PATを再発行する必要はありません。`azdo-pat test`と設定確認後にサービスを再開します。既存の`/opt`のバイナリは自動削除しません。

## 削除

```sh
sudo apt remove azure-devops-mcp
# 設定も削除する場合
sudo apt purge azure-devops-mcp
```

removeはサービス・timerを停止し、設定とPATデータを残します。purgeはdpkgの設定ファイルと既定のcredential参照リンクを削除しますが、暗号化PAT、journal、サービスユーザーは意図的に保持します。独自のcredentialファイルも削除しません。遠隔のPATを失効する処理はありません。不要なPATはAzure DevOps側で失効し、データの廃棄は管理者の保管方針に沿って行ってください。

## 検証範囲

`make check-deb`はarchiveのファイル一覧、root所有、設定・実行ファイルの権限、conffiles、ELFアーキテクチャ、ネイティブMCPのバージョン表示、maintainer scriptの文法、チェックサムを検査します。ホストへインストールせず、PATも使用しません。

Dockerを利用できる場合は、使い捨てコンテナで実際のインストール・設定保持・更新・削除・purgeを確認できます。対象ファイルはホストと同じアーキテクチャを選びます。初回はイメージと依存パッケージの取得にネット接続が必要です。

```sh
sh scripts/test-deb-install.sh dist/azure-devops-mcp_VERSION_amd64.deb
sh scripts/test-deb-install.sh dist/azure-devops-mcp_VERSION_amd64.deb debian:trixie-slim
```

この検証はホストへインストールせず、ホストの設定・PATにアクセスしません。コンテナは検証後に削除します。コンテナはsystemdをPID 1として起動せず、実際のMCP稼働・TPM利用は試験しません。

パッケージ導入の成功は、実TPM2での暗号化やAzure DevOpsへの実接続の確認とは別です。稼働環境ではPAT登録・MCP稼働・自動切替・復旧を別途確認してください。
