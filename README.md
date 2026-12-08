# altroot

[![GitHub release](https://img.shields.io/github/v/release/dengweiquan/altroot)](https://github.com/dengweiquan/altroot/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

[English](README_EN.md) | [日本語](README_JA.md)

Linux 整盘克隆与恢复工具的**开源客户端**，Apache License 2.0。整盘克隆与快照灵感来自 HP-UX 的 DRD（Dynamic Root Disk），网络备份与 PXE 恢复灵感来自 HP-UX Ignite-UX 的 make_net_recovery。

官网：https://altrootdisk.xmweixun.com/ · 文档：[docs/manual.md](docs/manual.md)

## 免费与企业版的边界

开源客户端**免费**，不计时、不绑机、无需许可证文件：

- **本地整盘克隆**：把运行系统文件级克隆到另一块盘，独立启动。
- **本地备份与恢复**：整盘集、文件集备份到本地目录，整盘恢复到任意目标盘。
- **同盘快照**：本机 VG 内的可启动回滚副本，升级出问题改 GRUB 默认项即回滚。
- **启动切换**：altboot 按盘 / 按 GRUB 菜单项切换启动目标。

以下属于**企业版**，不在本仓库：

- **altserver**：集中备份服务端——内容寻址块去重池、Web 管理台、每机令牌与归属隔离、PXE 网络恢复。
- **`clone --sync`**：整盘克隆的增量再同步（只同步变化文件）。
- 企业版购买与许可：https://altrootdisk.xmweixun.com/contact.html

## 六件套

- **`altroot`**：整盘克隆、同盘快照、整盘备份/恢复（到 altserver 或本地目录）。最小命令面：`altroot -c /dev/sdX`、`altroot -C|-U|-a|-x`、`altroot -b|-R|-l -s <URL>`。
- **`altboot`**：启动目标管理。UEFI 层按盘切换（`-p /dev/sdX`）、GRUB 层按菜单项切换，`-N` 只影响下一次启动，另有失效项清理与导出/导入。
- **`altbackup`**：文件级备份。把文件/目录备成文件集，只传服务器缺失的块：`altbackup -s <URL> -n <集名> <路径...>`。
- **`altrestore`**：文件级恢复。按集名恢复到原路径或改根目录，默认不覆盖已有文件：`altrestore -s <URL> -n <集名> [-S <快照ID>] [-d <目录>]`。
- **`altclient`**：策略执行端。systemd 常驻，按 server 下发的策略到点执行备份（整盘与文件集）并回报结果；另有统一查询面：`altclient -l|-j|-e <策略>`。
- **`altmount`**：只读挂载。把集/快照挂成目录查验、单文件取出（整集固定快照、每卷一个子目录，也可指定单卷）；覆盖文件集与 CAS tar 卷，不整卷恢复；挂载期快照受 pin 保护。

## 拓扑结构

```
被保护的机器（客户端）                    备份服务器（企业版，独立一台）
┌──────────────────────────────┐        ┌───────────────────────────────┐
│ altroot   整盘克隆/快照/备份  │        │ altserver                     │
│ altboot   启动目标管理        │ HTTPS  │  块池 global（CAS 跨机消重）   │
│ altbackup 文件级备份          │ ─────▶ │  整盘集 / 文件集 / 集快照      │
│ altrestore 文件级恢复         │ 只传   │  Web 管理台 /admin/           │
│ altclient 策略到点执行/查询面 │ 缺失块 └───────────────┬───────────────┘
└──────────────────────────────┘                        │ PXE 资产（:8080）
                                             空盘机器网启 → 救援镜像 → 整盘恢复 → 硬盘启动
```

要点：备份数据只从客户端流向服务器（令牌鉴权 + 自签证书指纹钉住）；块池缺省全局共享（`global`）跨机消重，也可按客户分专池；同盘快照与整盘克隆是纯本地功能，不依赖服务器。

## 项目亮点

- **文件级整盘克隆**：不是扇区镜像——克隆盘拿到全新身份（新 VG 名、PARTUUID、文件系统 UUID），与原盘可同时在线，盘符漂移不影响（内部只认 PARTUUID/UUID）。
- **同盘快照**：在本机 VG 里建一个可启动的系统副本，升级出问题改 GRUB 默认项即回滚，只回滚 `/`。
- **CAS 全局消重**：整盘集与文件集入同一内容寻址块池，再备只传变化块（实测：系统无改动再备，新增存储仅为逻辑量的 0.26%）。去重算法是 FastCDC 类内容定义切块（64K–2M 变长块），逐块 SHA-256 寻址。
- **集快照**：每次备份在服务器留一份不可变时间点，集名指向最新，可按快照 ID 恢复任意保留点，保留策略在服务器侧配置。
- **跨固件克隆**：BIOS ↔ UEFI 可强制跨模式，MBR 源盘照样克隆，目标恒为 GPT；Secure Boot 开的环境全腿实测通过（复用发行版签名链）。
- **纯 Go 静态单二进制**：CGO_ENABLED=0 构建，amd64/arm64 双架构，无运行时库依赖；界面中英双语（按 locale 自动）。

## 安装

从 [GitHub Releases](https://github.com/dengweiquan/altroot/releases) 下载对应发行版与架构的安装包，下载后先校验 SHA-256（校验值见 Release 资产 current.json），一致再安装：

```bash
sudo dpkg -i altroot_1.12.0-1_amd64.deb   # Debian / Ubuntu，amd64
sudo dpkg -i altroot_1.12.0-1_arm64.deb   # Debian / Ubuntu，arm64
sudo apt-get install -f -y                # 如 dpkg 提示缺少依赖，补装依赖
sudo dnf install ./altroot-1.12.0-1.x86_64.rpm   # RHEL 系，x86_64
sudo dnf install ./altroot-1.12.0-1.aarch64.rpm  # RHEL 系，aarch64
```

## 快速开始

```bash
# 1) 整盘克隆最小闭环
sudo altroot -c -y /dev/sdb     # 把当前系统盘完整克隆到 /dev/sdb
sudo altboot -py /dev/sdb           # 把主启动盘切到 clone 盘
reboot                                # 重启后即从 clone 盘启动

# 2) 同盘快照：升级前留回退点
sudo altroot -C                 # 创建快照
sudo altroot -U                 # 增量同步快照
sudo altroot -a                 # 回滚时切到快照启动

# 3) 本地备份与恢复（不依赖服务器）
sudo altroot -b -d /data/backups -n myhost   # 备份到本地目录，集名 myhost
sudo altroot -l -d /data/backups             # 列出本地备份集
sudo altroot -R -d /data/backups -n myhost /dev/sdb  # 从集 myhost 恢复到 /dev/sdb
```

完整用法见 [docs/manual.md](docs/manual.md)，兼容范围见官网文档页。

## 从源码构建

```bash
go build ./...                        # 需要 Go 1.23+
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/altroot ./cmd/altroot
```

## 参与贡献

欢迎提 issue 与 PR。请先读 `docs/manual.md` 了解行为口径；大的改动先开 issue 讨论。接受 PR 前需签署 DCO（流程待补）。

## 许可证

Apache License 2.0，见 [LICENSE](LICENSE)；许可细节见 [LICENSING.md](LICENSING.md)。版权归厦门维讯信息科技有限公司所有。
