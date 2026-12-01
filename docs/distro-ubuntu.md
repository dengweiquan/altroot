# 发行版分册：Ubuntu

本册只写 Ubuntu 的差异；公共操作见
[通用使用手册](manual.md)，兼容范围见 README 的兼容表，
装包与依赖的 Debian 系共性见 [Debian 分册](distro-debian.md)。

## 装包与依赖

与 Debian 同为 deb 口径：

```bash
sudo dpkg -i altroot_*.deb
apt-get install -y bash lvm2 rsync grub-common grub-pc efibootmgr dosfstools xfsprogs e2fsprogs
```

UEFI 机器把 `grub-pc` 换成 `grub-efi-amd64`（arm64 为
`grub-efi-arm64`）。grub.cfg 路径 `/boot/grub/grub.cfg`，
更新命令 `update-grub`。

## 布局差异（重要）

- **Ubuntu 24.04（实测布局）**：ESP（约 953M）独立 + `/boot`
  为独立 ext4（约 1.8G）+ 单根 LV。注意：早期资料曾记载
  「/boot 与 ESP 是同一个 3.5G FAT 分区」，与现行安装实测
  不符，**以实测的分离布局为准**。
- **Ubuntu 22.04**：ESP 独立（vda1）+ `/boot` 独立 ext4
  （vda2），标准分离布局。
- **fstab 引用形态差异（缺陷 D-2）**：curtin 安装的系统，
  fstab 以 `/dev/disk/by-id/dm-uuid-LVM-…` 引用各 LV。
  1.4.1 恢复时 finalize 的 fstab 守卫未识别该引用形态，
  把非根 LV（如独立 `/var`）的挂载行误注释，恢复系统首启
  `/var` 未挂载（degraded）。根行不受影响、数据无损。
  **该缺陷已修复（v1.8.0）**：finalize 的守卫现识别
  by-id 的 dm-uuid/dm-name 形态，dm-uuid 中内嵌的源
  VG/LV UUID 会重映射为新 VG/LV 的 UUID（备份清单自
  v1.8.0 起记录 LV UUID；更早的备份恢复时按挂载点改指
  新 LV 路径）。使用 v1.8.0 之前版本恢复此类系统后，
  仍请检查 `/var` 等非根 LV 的挂载行，被误注释的行
  （带 `# altroot: device not cloned` 前缀）可手工恢复。
  非 by-id 形态 fstab 的同版本系统恢复正常。
- 独立 `/var` 为小 LV（如 2G）时，整盘备份的 spool 预检会
  按最大卷估算拦截（v1.7.1 起秒级报错而非跑到一半
  ENOSPC）：用 `--spool-dir` 把 spool 指到空间充足的目录
  即可（见手册 6.1）。

## 已验证版本

- **24.04 / 22.04**：UEFI + Secure Boot 与 BIOS 两种固件
  均完成三腿（整盘备份恢复、文件集、同盘快照六件套）。
  22.04 台另切过独立 `/var` LV，是 `--with-var` 快照形态
  的测试床（双 LV 克隆、隔离验证已通过）。
- **20.04**：BIOS 与 UEFI + Secure Boot 均完成三腿。
- 三个版本的快照 activate 都走过 `GRUB_DEFAULT` 由 0 自动
  改 saved 的路径（altboot 自动改并明示，行为与 Debian
  分册所述一致）。
