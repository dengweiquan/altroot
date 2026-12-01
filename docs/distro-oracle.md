# 发行版分册：Oracle Linux

本册只写 Oracle Linux 的差异；公共操作见
[通用使用手册](manual.md)，兼容范围见 README 的兼容表。
同为 RHEL 系的 CentOS / Rocky 的已验证范围也在兼容表内，
其 EL 共性口径与本册大体一致。

## 装包

```sh
sudo dnf install ./altroot-*.rpm      # 客户端四件
sudo dnf install ./altserver-*.rpm    # 服务器
```

老系统把 dnf 换成 yum。裸二进制资产名带架构后缀。

## 依赖差异

- grub.cfg 路径 `/boot/grub2/grub.cfg`，更新命令
  `grub2-mkconfig`。
- 一次装齐运行依赖：

```bash
dnf install -y bash lvm2 rsync grub2-tools grub2-common efibootmgr dosfstools xfsprogs e2fsprogs
```

- 源盘布局探测与目标盘分区走原生 GPT 解析/写入，不依赖
  新版 util-linux、不需要 gdisk——EL7 这类老系统同样适用。
- EL 系克隆会改写 `/etc/default/grub` 的 `rd.lvm.lv` 与 BLS
  条目（`/boot/loader/entries/*.conf`，8/9/10 有）里的 VG
  名，并把 `rd.lvm.lv` 集合按目标实际 LV 修正（见手册
  2.2）。同盘快照条目在 RHEL 系 UEFI 下使用
  `linuxefi`/`initrdefi` 命令词，工具按本机形态生成。

## 内核口径：RHCK 优先

- 测试床建机口径：`%packages` 显式加 `kernel` 并排除
  `-kernel-uek*`，`%post` 用 grubby 把默认内核设为
  **RHCK**，UEK 源禁用双保险。克隆/快照/恢复系统的默认
  内核均验证为 RHCK。
- OL9/OL10 注意 LVM devices file：恢复产生的新 PV 要经
  restore 的 vgcreate 登记才在源系统可见；单盘启动的恢复
  系统里普通 `vgs` 可能为空（其 `system.devices` 是备份
  时点副本），加 `--devicesfile ""` 可见——这是 OL 的
  devices file 正常行为，不是故障。

## SELinux

- 全腿在 SELinux Enforcing 下通过（UEFI 台同时 Secure
  Boot 开）。EL 的 `snapshot sync` / `clone --sync` 在
  Enforcing + rsync ≥ 3.1 时自动排除 `security.selinux`
  属性过滤并在同步后 `setfiles -r` 重贴标签；同步日志里
  的 relabel 提示是 EL 正常口径、非失败。
- EL7 无 rsync 的系统（或不装 rsync 时）走 tar 通道：整盘
  克隆/备份可用，删除类改动不经 tar 传播（手册第 12 节）。

## 已验证版本与布局

- **OL 7.9 / 8.10 / 9.8 / 10.2**：BIOS 与 UEFI + Secure
  Boot 两种固件均完成四腿（整盘克隆、单盘启动、同盘
  快照全程、服务器备份/恢复），见兼容表。
- **MBR 源盘**：OL7 与 OL8 的 BIOS 台源盘为 MBR（OL8 带
  2M BIOS 引导分区），克隆按 GPT + EF02 重建并单盘启动
  通过——MBR 源盘克隆有实机证据（手册 2.2 的通用口径）。
- RHEL 8 系 UEFI 的完整 grub.cfg 在 ESP 上：快照 create
  会按内容指纹分类 ESP 布局、同步重生 ESP 副本（该行为
  是 OL8-UEFI 实测逼出的修复，现为产品行为）。
