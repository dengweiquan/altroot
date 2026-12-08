# altroot

[![GitHub release](https://img.shields.io/github/v/release/dengweiquan/altroot)](https://github.com/dengweiquan/altroot/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

[中文](README.md) | [English](README_EN.md)

Linux 整盘クローンとリカバリツール **altroot** のオープンソース・クライアント（Apache License 2.0）。

公式サイト：https://altrootdisk.xmweixun.com/

## 無料 / エンタープライズ

**無料**（ライセンスファイル不要、期限なし、ホスト绑定なし）：

- ローカル整盘クローン（`altroot -c /dev/sdX`）
- ローカルバックアップとリストア
- 同一ディスク内スナップショット（`altroot -C|-U|-a|-x`）
- 起動先の切り替え（`altboot -p /dev/sdX`）

**エンタープライズ**（本リポジトリには含まれません）：

- **altserver**：集中バックアップサーバ（内容アドレス型ブロック重複排除プール、Web 管理コンソール、PXE ネットワークリカバリ）
- **`clone --sync`**：既存クローンの増分再同期

購入・ライセンス：https://altrootdisk.xmweixun.com/contact.html

## ツール

- **`altroot`**：整盘クローン、同盘スナップショット、整盘バックアップ/リストア
- **`altboot`**：起動先管理（UEFI / GRUB）
- **`altbackup`**：ファイル単位バックアップ
- **`altrestore`**：ファイル単位リストア
- **`altclient`**：ポリシー実行デーモン（systemd 常駐）
- **`altmount`**：セット/スナップショットの読み取り専用マウント

## インストール

[GitHub Releases](https://github.com/dengweiquan/altroot/releases) からパッケージをダウンロードし、SHA-256（current.json に記載のチェックサム）を確認してからインストールしてください：

```bash
sudo dpkg -i altroot_1.12.1-1_amd64.deb   # Debian / Ubuntu、amd64
sudo dpkg -i altroot_1.12.1-1_arm64.deb   # Debian / Ubuntu、arm64
sudo apt-get install -f -y                # dpkg が依存関係不足を報告した場合
sudo dnf install ./altroot-1.12.1-1.x86_64.rpm   # RHEL 系、x86_64
sudo dnf install ./altroot-1.12.1-1.aarch64.rpm  # RHEL 系、aarch64
```

詳細は [docs/manual.md](docs/manual.md)（中国語）を参照してください。

## ソースからビルド

```bash
go build ./...                        # Go 1.23+
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/altroot ./cmd/altroot
```

## ライセンス

Apache License 2.0（[LICENSE](LICENSE) 参照）。Copyright Xiamen Weixun Information Technology Co., Ltd.
