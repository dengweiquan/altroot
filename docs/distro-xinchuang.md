# 发行版分册：信创（麒麟 / 统信 UOS）

本册只写信创发行版的差异与现状；公共操作见
[通用使用手册](manual.md)，兼容范围以 README 的兼容表为准。

> **现状（务必先读）**：信创两系统的验证战役仍在进行。
> 麒麟 V10 SP3 尚未完成任何一腿；UOS 20 的 BIOS 台已完成
> 建机与系统层问题的定性修复、三腿（整盘备份恢复 / 文件集 /
> 同盘快照）待跑。兼容表中信创各行按证据标为「验证中」，
> **不构成已验证承诺**；验证结论落地后本册与兼容表会同步
> 更新。

## 麒麟 Kylin V10 SP3

- 家族：RHEL 系（Anaconda 安装器），按 rpm 包与 EL 口径
  操作：`dnf/yum install ./altroot-*.rpm`，grub.cfg 走
  grub2 路径，细则回链 [Oracle 分册](distro-oracle.md) 的
  EL 共性（rd.lvm.lv/BLS、原生 GPT、SELinux 口径）。
- 测试介质：Kylin-Server-V10-SP3-2403 官方 ISO，无官方
  校验文件，战役侧已自算 sha256 存证。
- 验证状态：BIOS 与 UEFI 两台均待建机/待跑（验证中）。

## 统信 UOS Server 20（1070e）

- 介质：uos-server-20-1070e-amd64 官方 ISO（无官方校验
  文件，已自算 sha256 存证）。
- 安装器自动化程度以现场为准；战役建机（BIOS 台）的实证
  注意事项有二：
  1. **来宾需带 VNC graphics 才能正常启动**：virtio 显存
     且无 display 时，UOS 内核在战役的 KVM 环境里启动挂死
     （已实证）。给虚拟机配置 VNC 图形后再装机/启动。
  2. **装机后文件系统大面积未打 SELinux 标签时，SSH 登录
     会在认证后立即断开**：已离线定性——文件系统大面积
     缺 `security.selinux` 标签，而 `/etc/selinux/config`
     为 enforcing + targeted（配置本身无误）；enforcing
     下 sshd 认证后 `setcon` 设会话上下文被拒，日志形如
     `fatal: sshd_selinux_copy_context: setcon failed with
     Permission denied`。修复办法是全盘重打标：离线在根
     文件系统写入 `/.autorelabel` 后开机，系统自动重打标
     并重启，之后 SSH 恢复（实测 getenforce=Enforcing、
     会话上下文正常、关键文件标签已生）。遇到同类现象先
     查标签、不要改 SELinux 模式掩盖问题。
  3. **服务器整盘恢复完成会对目标树重贴标签（与 clone 同口径）**：
     恢复出的文件若未带标签，恢复流程在卸载前用目标树自身
     的 file_contexts 做 `setfiles -r` 重贴，恢复后 SSH 不再因
     unlabeled_t 被拒；非 SELinux 系统静默跳过。
- 验证状态：BIOS 台三腿待跑；UEFI 台待建机（验证中）。
