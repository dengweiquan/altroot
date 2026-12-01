# 发行版分册：Debian

本册只写 Debian 的差异；公共操作（克隆、快照、备份/恢复、
配置、故障排查）见 [通用使用手册](manual.md)，兼容范围见
README 的兼容表。

## 装包

```sh
sudo dpkg -i altroot_*.deb        # 客户端四件
sudo dpkg -i altserver_*.deb      # 服务器（单独一台机器）
```

裸二进制资产名带架构后缀（`altroot-amd64` / `altroot-arm64`
等）。源码编译安装见手册第 2 节。

## 依赖差异

- grub.cfg 路径 `/boot/grub/grub.cfg`，更新命令 `update-grub`。
- 一次装齐运行依赖：

```bash
apt-get install -y bash lvm2 rsync grub-common grub-pc efibootmgr dosfstools xfsprogs e2fsprogs
```

UEFI 机器把 `grub-pc` 换成 `grub-efi-amd64`（arm64 机为
`grub-efi-arm64`，裸二进制同样分架构）。

- 跨模式克隆时，clone 内缺目标模式 GRUB 模块，工具会在确认
  后于 clone 内自动安装纯模块包（`grub-pc-bin` /
  `grub-efi-amd64-bin` 等）。
- BIOS 源克隆 UEFI 目标且需要 Secure Boot 时，源系统须装好
  签名包 `shim-signed`、`grub-efi-amd64-signed`，否则目标的
  UEFI loader 未签名、SB 机器拒绝启动（手册第 11 节）。

## 固件与启动注意

- UEFI 侧 Secure Boot 开/关两种环境都已实测（见兼容表）。
- `snapshot activate` 等 GRUB 层切换要求
  `GRUB_DEFAULT=saved`。Debian 默认是 `GRUB_DEFAULT=0`：
  `altboot` 遇到时会先说明、经确认后自动改好（原默认项记为
  saved_entry，行为等价）；老版本 altboot 则会明确报错提示
  手工改，新旧行为差异属版本问题、不是故障。
- 老版本来宾可能没有 rsync（如极简安装的 Debian 12 曾缺
  rsync、dosfstools、efibootmgr）：无 rsync 时自动走 tar
  兜底通道（产品明示警告，tar 通道不传播删除）；缺
  dosfstools/efibootmgr 这类硬必需会被动盘前预检一次性
  列清，装齐再跑。

## 已验证版本与特有布局

- **Debian 12**：BIOS（GPT + EF02、MBR 源盘）与 UEFI +
  Secure Boot 均完成整盘克隆/同盘快照/服务器备份恢复全腿；
  PXE 网络恢复（BIOS 与 UEFI 空盘来宾）已产品化实测。
- **Debian 13**：BIOS（MBR 源盘）与 UEFI + Secure Boot 均
  完成三腿（L1 整盘备份恢复 / L2 文件集 / L3 同盘快照）；
  物理机上的同盘快照 create/sync/status 与 altboot UEFI
  按盘切换已实测（物理机的整盘克隆与快照 activate/remove
  未测，见兼容表脚注）。
- **非 LVM 布局**（普通分区：ESP + 根 + 独立 /home + swap
  分区）已实测整盘克隆、服务器备份/恢复与本地目录模式，
  该布局下 `/boot` 在根内可接受、同盘快照不适用（N/A）。
- Debian 12 的直接内核引导（direct kernel boot）来宾不在
  备份/恢复矩阵内，UEFI 验证统一走 OVMF 单盘法。
