# altroot 通用使用手册

七件套的完整操作手册：概念、命令与参数、配置参考、故障排查。
命令口径以各命令的 man 页与 `-h` 帮助为准；本文与之冲突时以
man 页为准。

- 发行版差异（装包、依赖包名、固件/SELinux 注意）见分册：
  [Debian](distro-debian.md)、[Ubuntu](distro-ubuntu.md)、
  [Oracle Linux](distro-oracle.md)、[信创（麒麟 / UOS）](distro-xinchuang.md)。
- altserver 的部署与运维见 [altserver 使用手册](altserver-manual.md)，
  其部署专章为 [altserver-deploy.md](altserver-deploy.md)。

## 1. 六件套与概念

| 命令 | 角色 |
|---|---|
| `altroot` | 克隆工具：整盘克隆、同盘快照、服务器/本地整盘备份与恢复 |
| `altboot` | 启动目标管理：UEFI 层按盘切换、GRUB 层按菜单项切换 |
| `altbackup` | 文件级备份客户端（把文件/目录备成**文件集**） |
| `altrestore` | 文件级恢复客户端 |
| `altclient` | 策略执行端：从服务器同步备份策略、按策略时区到点执行、向服务器回报每次执行（见第 13 节） |
| `altmount` | 服务器侧只读挂载：把集/快照挂成目录查验、单文件取出，挂载期快照受 pin 保护（见第 15 节） |

核心概念：

- **整盘集**：`altroot backup` 产生的整机备份。范围与整盘克隆
  一致：每个 LV、`/boot` 与 ESP 各一个 tar 流，外加一份清单
  （manifest）。可整盘恢复到任意目标盘。
- **文件集**：`altbackup` 产生的文件/目录集合，与整盘集是两个
  互不干扰的命名空间，归属隔离规则相同。
- **同盘快照**：`altroot snapshot` 在本机 VG 内建的 LV 副本，
  靠改 GRUB 默认项在本机切换启动，用于快速回滚 `/`。
- **集快照**：服务器侧备份集的历史版本。每次备份提交都为该集
  留一份**不可变快照**，集名本身指向最新一份。快照 ID 是提交
  时刻的 UTC 时间戳，形如 `20261023T041500Z`（同一秒内多次提交
  依次加 `-2`、`-3` 后缀），字典序即时间序。
  **同盘快照与集快照是两回事、互不影响**，下文凡说集快照
  指的都是服务器侧的。
- **CAS（内容寻址块存储）**：备份内容被切成内容定义块
  （FastCDC 类算法，64K–2M 变长块），逐块以 SHA-256 寻址、
  逐块 gzip 存储。上传前客户端先探针问服务器缺哪些块，
  **只传缺失块**——再备、小改后再备、多机备相同内容，重复块
  不传也不重复存。备份结束打印三段账：逻辑大小 / 命中已有块 /
  新增存储。
- **池（pool）**：块的存放域。缺省所有客户端与超级令牌共用
  全局池 `global` 跨机消重；需要隔离时可在管理台为单个客户端
  指定专有池，其块只在该池内消重。改池仅影响新提交，已提交的
  集按提交时记录的池继续可读可恢复。在同一池内可以探知某个块
  是否存在（这正是探针的前提），但块内容仍须通过归属校验
  才能下载。
- **本地目录模式**：`backup --to DIR` / `restore --from DIR`
  把备份集写到本地目录，目录布局与服务器数据目录逐字节同构、
  提交走同一套校验：本地集可直接拷入服务器数据目录使用，
  服务器数据目录拷出后也能本地恢复。本地模式维持整包格式
  （不入 CAS）、**没有集快照**。

## 2. 安装

**方式一：装 Release 包（推荐）**。在 GitHub Release 页面下载
对应文件安装：

- 客户端包 `altroot`（含 altroot/altboot/altbackup/altrestore/
  altclient 五件，altclient 装包不自动启用）：`.deb`（Debian
  系）或 `.rpm`（RHEL 系），分 amd64 /
  arm64；裸二进制资产名带架构后缀（如 `altroot-amd64`、
  `altserver-arm64`），十件全发。
- 服务器包 `altserver`（单件），部署见
  [altserver 使用手册](altserver-manual.md)。

依赖（bash、lvm2、rsync、grub、efibootmgr、dosfstools、gdisk）
由包管理器自动拉齐。

**方式二：源码编译**：

```bash
go build -o /usr/local/sbin/altroot ./cmd/altroot
go build -o /usr/local/sbin/altboot ./cmd/altboot
go build -o /usr/local/sbin/altbackup ./cmd/altbackup
go build -o /usr/local/sbin/altrestore ./cmd/altrestore
go build -o /usr/local/sbin/altserver ./cmd/altserver
mkdir -p /etc/altroot
cp etc/altroot.conf.example /etc/altroot/altroot.conf   # 按需修改
```

源码编译本身只需要 Go 工具链；运行依赖见下节。

### 2.1 运行依赖

七件套本体是静态二进制（不依赖任何运行库），但整盘克隆/恢复
要驱动一串外部工具，逐项口径如下（与包声明、安装后提示、
动盘前预检三处一致）：

| 依赖 | 用途 | 条件 |
|---|---|---|
| bash | 发行版工具链与 chroot 内脚本的运行环境 | 必需 |
| lvm2（pvcreate/vgcreate/lvcreate） | 建目标 VG/LV、同盘快照 | LVM 布局必需 |
| grub 工具（grub-install/grub2-install） | 给目标盘安装引导 | 必需（两模式都走） |
| mkfs.vfat（dosfstools） | 给目标 ESP 建 FAT 文件系统 | 仅 UEFI 目标 |
| efibootmgr | 建/改 UEFI 启动项（altboot 与克隆收尾） | 仅 UEFI 场景；当前为 BIOS 启动做跨模式克隆时靠 fallback，不强制 |
| mkfs.xfs（xfsprogs）/ mkfs.ext4（e2fsprogs） | 给目标 LV/分区建文件系统 | 按源文件系统类型：源是 xfs 就需要 xfsprogs |
| rsync | 文件级复制的主通道 | 可选：缺失时自动改用 tar 兜底（仅提示，不拦） |
| tar | rsync 缺失时的兜底复制通道 | 基础系统自带 |
| gdisk（sgdisk） | 仅便于人工排查分区表 | 可选：GPT 由程序原生读写，运行时并不依赖它 |

一次装齐的命令见各发行版分册。

**三层保障**：①装 Release 包时，声明依赖由包管理器自动拉齐，
装完 postinstall 还会逐项自检——缺什么当场打印清单与本发行版
的安装命令（只警告，不拦安装）；②手工编译/拷贝二进制部署
（不走包管理）须按上表自行装齐；③`altroot clone`/`restore`
在动目标盘之前再做一次必需工具预检，硬必需缺失会一次性列清
（工具名+包名+安装命令）并停下——不会出现盘已清空才发现缺
`mkfs.vfat` 的情况（该事故即本机制的由来）。

### 2.2 发行版系探测

发行版通过 `/etc/os-release` 识别，关键路径和工具名运行时
探测，衍生版一般也能直接工作：

| 发行版系 | 代表系统 | grub.cfg 路径 | 更新命令 | 包 |
|---|---|---|---|---|
| Debian 系 | Debian、Ubuntu | `/boot/grub/grub.cfg` | `update-grub` | deb |
| RHEL 系 | RHEL、CentOS、Rocky、AlmaLinux、Oracle Linux、Fedora | `/boot/grub2/grub.cfg` | `grub2-mkconfig` | rpm |
| SUSE 系 | openSUSE、SLES | `/boot/grub2/grub.cfg` | `grub2-mkconfig` | 源码编译安装（未在兼容表验证范围内） |
| Arch | Arch Linux | `/boot/grub/grub.cfg` | `grub-mkconfig` | 源码编译安装（未在兼容表验证范围内） |

RHEL 系 7/8/9（CentOS、Oracle Linux 等）注意：源盘布局探测和
目标盘分区都走原生 GPT 解析/写入，不依赖新版 util-linux，
也不需要 gdisk；克隆时会把 `/etc/default/grub` 的 `rd.lvm.lv`
和 BLS 条目（`/boot/loader/entries/*.conf`，8/9 才有）里的
VG 名改到新 VG；`rd.lvm.lv` 集合还会按目标实际存在的 LV
修正（剔除不存在的条目、保证根 LV 在集合内，同盘快照条目
继承的参数同样处理），因为 dracut 只激活清单里列出的 LV。
拷贝优先用 rsync，缺失时自动降级为 tar 管道（属性/ACL/xattr/
SELinux 上下文照常保留，但 tar 通道不传播删除）；必备工具
只有 `lvm2`、`grub2-tools`、以及各发行版都自带的基础命令；
UEFI 时另需 `dosfstools`、`efibootmgr`。

**启动模式**：整盘克隆支持 UEFI + GPT（源盘有 ESP 分区）和
传统 BIOS + GPT（源盘有 BIOS boot 分区）；**MBR 分区表的源盘
同样支持**（传统 BIOS，如 CentOS 7 的默认安装布局），克隆
目标始终是 GPT。启动模式默认按源盘布局自动判定，可用
`--boot-mode` 强制指定目标模式（见第 3 节）。快照不限启动模式。

## 3. 整盘克隆（altroot clone）

```bash
altroot clone -t /dev/sdb -y           # 把当前系统盘完整克隆到 /dev/sdb（-y 跳过二次确认）
altroot clone -t /dev/sdb --vg-name myvg # 指定 clone 的 VG 名（默认 <源VG>-alt）
altroot clone -t /dev/sdb --boot-mode=bios # 目标盘的启动模式：auto（默认，与源系统一致）| uefi | bios
altroot clone -t /dev/sdb --lv-size home=600G --lv-size root=30G # 指定单个 LV 的目标大小（可重复）
altroot clone -t /dev/sdb --sync        # 把既有克隆盘增量再同步到当前状态（见 3.3）
```

目标盘的启动模式默认与源系统一致，也可以强制跨模式克隆——
例如在 UEFI 系统上 `--boot-mode=bios` 直接克隆出一块传统
BIOS 可启动的盘（或在 BIOS 系统上 `--boot-mode=uefi`）。
跨模式时若 clone 内缺少目标模式的 GRUB 模块，工具会提示并
在确认后于 clone 内自动安装（Debian 为 grub-pc-bin /
grub-efi-amd64-bin 等纯模块包）。注意：在 BIOS 模式下运行、
克隆 UEFI 目标时无法创建 NVRAM 启动项，但目标盘装有
`EFI/BOOT/BOOTX64.EFI` fallback 可直接启动，之后用
`altboot -p` 补建正式启动项即可。

### 3.1 复制范围与容量规则

**复制范围**：root VG（`/` 所在的 VG）里**所有已挂载的 LV**
全量复制，未挂载的 LV 跳过；swap 始终复制（原大小不变）。
是**文件级复制**（`rsync -aAXH --delete`，含权限/ACL/xattr/
硬链接），不是 dd 扇区镜像。

**容量规则**：目标盘不要求 ≥ 源盘。LV 大小默认**与源 LV 等大**
（不多给）：目标盘装得下源 LV 时逐个 1:1，多出的空间留在
新 VG 里未分配（日后可用 `lvextend` 扩容；LV 只扩不缩，
xfs 更是无法缩小，所以默认不放大）；**只有目标盘更小时才
按比例缩小**：先预留 swap（原大小），剩余数据空间按源 LV
的占比分配，每个 LV 下限为已用空间 × 1.2。目标盘只要装得下
「Σ已用×1.2 + swap」就能克隆；若空间只差一点、把 swap 缩小
即可装下，工具会列出明细并提示确认。单个 LV 的大小可手动
指定：交互模式下打印规划后会询问是否逐个调整（交互编辑器
用全局 `-y` 跳过），脚本里用可重复的 `--lv-size LV=大小`
（如 `--lv-size home=600G`，下限同上，swap 不小于 1G）。

说明：交互确认一律用 `-y` 应答；不要用 `yes |` 管道喂入，
它会干扰 `--lv-size` 的交互编辑器。

### 3.2 克隆流程

1. 校验目标盘：必须是磁盘设备；其上有已挂载分区时拒绝操作。
2. 打印 LV 规划（每个 LV 的目标大小、共需空间 vs 目标盘容量），
   二次确认后清盘。
3. 目标盘新建 GPT：ESP（沿用源盘大小）、`/boot`（沿用源盘
   大小）、LVM PV。
4. 逐 LV 挂载全量拷贝（swap 只 mkswap）；拷贝 ESP 和 `/boot`
   的内容。
5. 目标盘身份全新：新分区表/PARTUUID、新文件系统 UUID、
   新 VG 名；fstab 全量 UUID 重映射，chroot 内重建 initramfs
   （认新 VG），安装 GRUB。
6. 目标盘若有上次克隆的旧状态（同名 VG、残留 PV 签名、半截
   /dev 项）自动清理；UEFI 下建好启动项后恢复原 BootOrder
   ——切换启动盘只经 `altboot -p` 显式进行。
7. `altboot -p /dev/sdb -y && reboot` 即从 clone 盘启动
   （UEFI）；BIOS 下直接重启，在 BIOS 里选择 clone 盘启动
   （或把它排第一）。

工作原理小结：整盘新建 GPT → 逐 LV `lvcreate` → mkfs → 挂载
→ `rsync -aAXH --delete` → 重写 clone 内 fstab（各挂载点指向
新 UUID，文件系统类型按新分区实际类型填写）→ chroot 重建
initramfs、`grub-install`、重生成内嵌纯 UUID 搜索的
`grubx64.efi`、`efibootmgr` 建启动项 → 恢复原 BootOrder。

**fstab 守卫**：finalize 会逐条分类克隆的 fstab，未被克隆的
本地设备挂载（nofail/noauto/网络/伪文件系统除外）会被列出
并询问是否注释（`-y` 自动同意），注释行加
`# altroot: device not cloned` 前缀——防止克隆系统首启因
挂不上不存在的设备掉进 emergency mode。

要求：源盘为 GPT（UEFI 要求有 ESP，传统 BIOS 要求有 BIOS
boot 分区）；源盘需独立的 `/boot` 分区；LV 文件系统仅支持
ext4/xfs/swap。BIOS 下目标盘 p1 为 1M BIOS boot 分区（无
文件系统），其余布局与 UEFI 相同。

挂/摘盘后**绝不能只信 /dev 字母**：盘符会随启动顺序与枚举
变化，核对一律按 VG 名 / PARTUUID / LABEL 进行；工具内部
也只认 PARTUUID/UUID。

### 3.3 增量再同步（clone --sync，企业版）

`altroot clone -t <盘> --sync` 是企业版功能，开源客户端不包含。
它在已有整盘克隆的基础上只同步变化文件（rsync 文件级），同步前
全套校验防错盘，并给每个被同步的 LV 建快照作安全带。需要该功能
请联系 sales@xmweixun.com 了解企业版。
### 3.4 非 LVM 布局

源盘 `/` 在普通分区上（非 LVM）时，整盘克隆以分区为单位
进行——已挂载的分区与 swap 分区逐个文件级克隆（未挂载的
普通分区跳过并在输出中明示），目标盘仍为 GPT 且布局按源
顺序 1:1 复刻（装不下时与 LV 路径同一套缩小规则）；
`--lv-size` 的键可用分区号（`p3`）、挂载点（`/home`）或
`swap`。fstab 按新 UUID 全量重写，启动链复用同一套
finalize。根分区上的 swapfile 不拷贝数据，在 clone 内按
同尺寸重建。非 LVM 布局不支持快照（`snapshot` 为 N/A）与
`clone --sync`。

## 4. 同盘快照（altroot snapshot）

```bash
altroot snapshot create [--with-var]  # 在同 VG 建快照 LV：mkfs -> 全量拷贝 -> 改 fstab -> 加 GRUB 菜单项
altroot snapshot sync                 # 增量同步快照到最新
altroot snapshot status               # 看快照状态
altroot snapshot mount [DIR]          # 把快照挂到 DIR 查看（缺省为配置的挂载点）
altroot snapshot unmount [DIR]        # 卸载 snapshot mount 挂上的快照
altroot snapshot activate             # 把 GRUB 默认启动项切到快照（二次确认）
altroot snapshot deactivate           # 切回原系统
altroot snapshot remove               # 删除快照（二次确认）
```

快照 LV 名固定为配置键 `CLONE_LV`（默认 `altroot-root`）。
默认只克隆 `/`（root LV）。`/var`、`/home`、`/tmp`、`/boot`
等独立挂载点默认不纳入——快照启动后继续挂载原来的它们
（fstab 里除了 `/` 指向快照 LV，其余保持不变）。
`snapshot create --with-var` 可把 `/var` 也纳入（`/var` 须是
同 VG 内的独立 LV）。

`snapshot activate` 只是改 GRUB 默认项，不动 UEFI。想验证
快照又不想改默认：

```bash
altboot --next "Debian GNU/Linux (altroot)" && reboot
```

下次启动进快照，再重启就自动回到原系统。`--next` 的参数
也可以用菜单项编号（`altboot` 列表左侧的标号，如
`--next 1`），不必写全标题。

注意区分：同盘快照的 sync 在 EL 系 SELinux Enforcing 下的
口径与 3.3 节相同（rsync 排除伪文件系统挂载点目录、同步后
重贴标签）；无 rsync 的系统走 tar 通道，删除类改动不传播
（产品会明示警告）。

## 5. 启动目标管理（altboot）

```bash
altboot                     # 显示当前主/备启动设置（缺省只列硬盘项）
altboot --all               # 列表里也显示非硬盘项（PXE/USB/shell 等）
altboot -p /dev/sda         # 主启动：从 /dev/sda 启动（调 BootOrder，UEFI 层；
                            # BIOS 下不支持按磁盘切换，请在 BIOS 里调启动顺序）
altboot -a /dev/sdb         # 备用启动：把 /dev/sdb 放到 BootOrder 第二位
altboot -p "Debian GNU/Linux (altroot)"
                            # 主启动：GRUB 默认进快照（需 GRUB_DEFAULT=saved）
altboot --next /dev/sda     # 只下一次从 /dev/sda 启动
altboot --next 1            # 只下一次进菜单项 1（编号就是 altboot 列表左侧的标号，也可直接用标题）
altboot -p 1                # 把菜单项 1 设为 GRUB 默认
altboot --delete <编号|标题>  # 删除一条 UEFI 启动项（当前启动项拒绝删）
altboot cleanup             # 预览并删除失效/重复的 UEFI 启动项
altboot export <文件|->     # 把硬盘启动项导出为 JSON
altboot import <文件|->     # 按导出文件在本机重建启动项
```

列表顶部明示本次/下次启动盘（按 PARTUUID 解析到 /dev/sdX；
BIOS 侧为推断）。当 BootCurrent 所在盘与 BootOrder 首位盘
不一致、且两边都能按 PARTUUID 解析到盘时，会 Warn 提示用
`altboot -p` 对齐（只警告，绝不自动改 NVRAM）。

`-p` 在目标盘没有启动项时会新建一条：加载器按「发行版
原生 → EFI/altroot/ → EFI/BOOT/」的顺序从该盘 ESP 上实际
扫描，建完会校验加载器确实存在于 ESP；若不存在则删除
刚建的条目、恢复创建前的 BootOrder 并报错，不会留下断
条目（也不用指望回退猜测路径能启动）。

GRUB 层切换需要 `GRUB_DEFAULT=saved`。若当前不是 saved，
`altboot` 会先说明、经确认后自动改好（把 `/etc/default/grub`
改为 saved 并重生成 grub.cfg，原默认项会先记为 saved_entry，
行为等价）；也可以手工改：

```bash
sed -i 's/^GRUB_DEFAULT=.*/GRUB_DEFAULT=saved/' /etc/default/grub && update-grub
```

## 6. 服务器备份与恢复（altroot backup / restore）

灵感来自 HP-UX Ignite-UX 的 make_net_recovery：把系统打包
上传到网络服务器保管，也可从服务器整盘恢复。服务器部署见
[altserver 使用手册](altserver-manual.md)。

客户端：

```bash
export ALTROOT_TOKEN=<令牌>
altroot backup --server https://srv:8443 [--name NAME] [--force] [--spool-dir DIR]  # 打包上传当前系统
altroot backups --server https://srv:8443                          # 列出服务器上的备份
altroot backups --server https://srv:8443 --snapshots NAME        # 列出某个备份的全部集快照（见 6.2）
altroot rm-backup --server https://srv:8443 --name NAME            # 删除备份
altroot rm-backup --server https://srv:8443 --name NAME --snapshot ID  # 只删除该备份的一个快照
altroot restore --server https://srv:8443 --name NAME /dev/sdX     # 从备份整盘恢复到目标盘
altroot restore --server https://srv:8443 --name NAME /dev/sdX --snapshot ID  # 恢复指定快照而非最新
altroot backup --to /mnt/backups [--name NAME] [--force]           # 或写入本地目录（布局同服务器数据目录）
altroot restore --from /mnt/backups --name NAME /dev/sdX           # 从本地目录整盘恢复
```

备份范围与整盘克隆一致：每个 LV、/boot 与 ESP 各一个 tar 流，
外加一份清单（manifest）；上传先入暂存区，服务器在提交时
逐个校验，全部通过才算备份成立，半截上传不算数。

### 6.1 存储形态与 spool

**服务器模式的整盘集入内容寻址块存储（与文件集同一套
CAS）**：tar 流不做整流 gzip、被切成内容定义块，只上传
服务器缺的块、逐块 gzip 存入共享块池（默认全局池 `global`，
所有客户端与超级令牌同池消重；也可在注册时为单个客户端
指定专有池）。恢复时按清单取块重组 tar 流、先验整流
SHA-256 再解包，恢复语义与整包格式完全一致。

兼容性：整盘集入 CAS 之前的整包格式集，新服务器照常列出、
新客户端照常恢复；块化集只能由新版客户端恢复（旧版会明确
报错）；**本地目录模式维持整包格式不变**，去重只发生在
服务器存储侧。

服务器模式下客户端会先把每卷的去重块暂存（spool）到本地
目录、再按服务器探针结果上传缺失块，因此 spool 所在文件
系统需要约最大卷 tar 流大小的可用空间；每卷打包前客户端
会先估算并预检，不足立即报错（写明需要约多少、当前可用
多少、spool 目录在哪，并指引改法），不再打包到一半才
ENOSPC。估算口径是该卷 tar 原始流长的单文件系统遍历
（稀疏文件、硬链接按全额计，故为实占的可靠上界），再加
5% + 64KiB 余量。spool 目录缺省 `/var/tmp/altroot-restore`，
可用 `--spool-dir` 或环境变量 `ALTROOT_SPOOL_DIR` 改到空间
充足的目录（参数优先于环境变量；`/var` 为小型独立文件
系统时尤其需要）。本地目录模式写入前同样做空间预检；
目标目录位于被备份文件系统内时会被自动排除（目录恰为其
挂载根则拒绝）。

下载（恢复）侧有断点续传：部分载荷缓存在
`/var/tmp/altroot-restore/`（0700），坏分片会被自动删除
重下；该下载缓存目录与备份 spool 是两回事，本节的
`--spool-dir` 只作用于备份 spool。

服务器模式的整盘备份在打包时还会随 tar 流逐条生成目录
索引（catalog v1：路径、类型、大小、mode、mtime、tar
逻辑流偏移、链接目标，外加格式版本与对应清单整流摘要
绑定）。索引取自实际写出的 tar 流本身（在写出路径上随写
随记），绝不另扫源目录代替，否则排除规则、路径转换与打包
失败都会导致索引与归档不一致。索引随备份上传、提交时由
服务端校验结构与清单绑定后存入快照，供管理台浏览直接建
视图、不读卷内容块；生成或上传失败不影响备份（无索引引用
时打开走扫描路径，扫描建出的索引会回填为该快照的
catalog）。本地目录模式没有可上传的服务端，不生成客户端
catalog，但本地快照被服务器接管浏览时扫描同样会回填。

备份为文件级热备份，语义与克隆相同（打包期间发生变化的
文件会被跳过并给出提示）。

### 6.2 集快照（服务器侧的时间点）

服务器模式下，每次备份提交都为该集留一份不可变快照，集名
本身指向最新一份——同名再备（仍需 `--force`，防误撞名）
不是覆盖旧数据，而是追加一个时间点。用
`backups --snapshots NAME` 列出（`*` 标最新），
`restore --snapshot <ID>` 恢复任意保留点，
`rm-backup --snapshot <ID>` 只删一份（删掉最新一份后指针
自动回指上一份；只剩一份时拒绝单删，删整集仍用不带
`--snapshot` 的原命令）。

**保留策略**在服务器侧配置：环境变量
`ALTSERVER_SNAPSHOT_KEEP_COUNT`（保留最近 N 份）与
`ALTSERVER_SNAPSHOT_KEEP_DAYS`（保留最近 N 天），每次提交后
自动回收超额快照；两个同时设置时须**同时**超限才删（保守
口径），最新一份永不删，都不设则全部保留；被删快照释放的
块由 GC 回收（GC 以「被任一保留快照引用」为存活标准）。
快照功能之前提交的老集没有快照存储，服务器按其清单创建
时间呈现为一份 **legacy 快照**，照常列出与恢复，无需迁移
数据。**本地目录模式没有集快照**（`--snapshots`/`--snapshot`
在本地模式会明确报错）。

### 6.3 证书指纹与令牌

客户端首次连接自签服务器时要核对证书指纹并确认（之后钉住
保存到 `~/.config/altroot/pins/`），或用 `--pin <指纹>` 直接
指定；指纹以服务端启动日志打印的 SHA-256 为准，不要从来路
不明的渠道抄。令牌经 `--token` 或环境变量 `ALTROOT_TOKEN`
提供；注册制下每台机用自己的令牌（见 altserver 手册的注册表
一节）。

## 7. 文件级备份（altbackup / altrestore）

```bash
altbackup docs-20261023 /srv/docs /etc/myapp.conf   # 备份为文件集（可多路径）
altbackup --exclude '*.tmp' docs-20261023 /srv/docs # 排除匹配路径（可重复；对全路径或尾部匹配）
altbackup --no-compress docs-20261023 /srv/docs     # 块不压缩存储（缺省逐块 gzip）
altbackup list                                      # 列出本客户端的文件集
altbackup files docs-20261023                       # 列出集内条目
altbackup snapshots docs-20261023                   # 列出该集的全部快照（每次备份留一份，集名即最新）
altbackup rm docs-20261023                          # 删除文件集
altbackup rm docs-20261023@20261023T041500Z          # 只删除该集的一个快照
altrestore docs-20261023                            # 恢复到原始绝对路径
altrestore docs-20261023@20261023T041500Z            # 恢复指定快照而非最新
altrestore docs-20261023 /srv/docs --to /tmp/out    # 只恢复某子路径、改根到 /tmp/out
altrestore docs-20261023 --overwrite                # 允许覆盖已存在文件
```

连接参数与用法六完全一致（`--server` 必填、`--token`、
`--pin`、`--insecure` 不推荐）。名为 `list`/`files`/
`snapshots`/`rm` 的集不能创建（命令保留字）。

工作方式：文件在客户端被切成内容定义块（FastCDC 类算法，
64K–2M 变长块），逐块以 SHA-256 寻址；上传是两遍流式——
先流式扫描算哈希，再按服务器探针逐块直传，全程不在本地
落整流 spool、内存恒为一块。`altbackup` 结束打印三段账：
逻辑大小 / 命中已有块 / 新增存储。

`altrestore` **默认不覆盖**：目标已存在的文件逐个跳过并
报告，结束汇总「已恢复 / 跳过（已存在）/ 失败」，退出码
仅当无失败时为 0；每个文件都先重组校验整文件哈希、通过
才落盘。

文件集与整盘集共用同一套集快照语义（每次备份留一份不可变
快照、ID 形态与保留策略相同，见 6.2）；老文件集同样呈现
为一份 legacy 快照。删除文件集只删清单，孤儿块由 GC 回收
（见 altserver 手册 GC 一节）。

已知口径：符号链接的 mtime 不恢复（Go 无 lutimes，已知限制）。

## 8. PXE 网络恢复（概览）

空盘机器可经 PXE 网启进入救援镜像、从 altserver 整盘恢复
并直接从硬盘启动（BIOS 与 UEFI 均已实机验证，见兼容表）。
组件在仓库 `contrib/pxe/`：

- `build-rescue-image.sh`：构建救援镜像（debootstrap）；
- altserver 以 `--pxe-dir <目录>` 分发 `boot.ipxe`/`vmlinuz`/
  `initrd.img`，`--pxe-listen`（缺省 `:8080`）为明文 HTTP
  监听；Release 另附现成的 `vmlinuz`/`initrd.img` 资产；
- `dnsmasq.conf.template`、`boot.ipxe.template` 为随附模板。

细节与踩坑记录见 `docs/pxe-restore-prototype.md`，服务器侧
开关见 altserver 手册。

## 9. 配置参考

### 9.1 客户端配置 /etc/altroot/altroot.conf

主路径 `/etc/altroot/altroot.conf`（见仓库
`etc/altroot.conf.example`，主要影响快照模式）；新路径不
存在时回退读旧路径 `/etc/altroot.conf`（永久兼容），装包
升级时 postinstall 会把旧文件迁入新位置（新旧都被改过则
只警告、不覆盖）。

| 键 | 含义 |
|---|---|
| `VG_NAME` | 留空自动探测 `/` 所在 VG |
| `CLONE_LV` | 快照 LV 名，默认 `altroot-root` |
| `CLONE_SIZE` | 快照大小，留空则与 `/` 同大小 |
| `MOUNT_POINT` | `snapshot mount` 的缺省挂载点 |
| `GRUB_TITLE` | 快照 GRUB 条目标题 |

文件不存在时用内置默认值。`altroot -h` 页脚给出的
Config 行以程序实际解析结果为准。

### 9.2 许可证（开源版）

开源客户端不需要许可证文件：本地克隆、本地备份/恢复、同盘快照、
启动切换全部免费，不计时、不绑机。企业版服务端（altserver）仍
是商业授权产品，见官网购买与许可页。
### 9.3 环境变量（客户端）

| 变量 | 作用 |
|---|---|
| `ALTROOT_TOKEN` | 备份/恢复的访问令牌（`--token` 的替代） |
| `ALTROOT_SPOOL_DIR` | 备份 spool 目录（`--spool-dir` 优先） |
| `ALTROOT_LICENSE` | 许可证文件路径覆盖 |
| `ALTROOT_LANG` | 界面语言（见 9.4） |

### 9.4 界面语言（i18n）

检测顺序：`ALTROOT_LANG` > `LC_ALL` > `LC_MESSAGES` > `LANG`。
值为 zh 用中文，其余（含未设置、C/POSIX）用英文——无 CJK
字体的 console 因此默认可读。

### 9.5 日志与状态

- 日志：`/var/log/altroot.log`、`/var/log/altboot.log`；
- 状态：`/var/lib/altroot/altroot.state`；
- 克隆指纹：目标盘根的 `/.altroot-clone.json`（普通文件）；
- 证书指纹钉住：`~/.config/altroot/pins/`。

## 10. 安全注意事项

- 目标盘校验：非磁盘设备拒绝；有已挂载分区拒绝。
- 清盘前有二次确认（`-y/--yes` 跳过），规划先行：先看大小
  规划再决定。
- 目标 VG 名不允许等于源 VG 名；同名旧 VG 只有当其全部 PV
  都在目标盘上（确是上次 clone 的残留）才自动删除，PV 在
  别的盘上则拒绝并提示换名。
- 恢复同理：目标 VG 名与在线 VG 冲突时守卫拒绝，用
  `--vg-name` 换一个未被占用的名字（战役中的常规操作）。
- 整盘克隆与原系统完全独立，可同时在线；快照与原系统共享
  `/var`、`/home` 等独立 LV，升级回滚只回滚 `/`。
- altboot 只警告、绝不自动改 NVRAM 启动项；删启动项走
  `--delete`/`cleanup` 的预览+确认，BootCurrent 永不删。

## 11. 限制

- 整盘克隆：UEFI + GPT 与传统 BIOS + GPT 均支持；源盘既无
  ESP 也无 BIOS boot 分区时无法判断启动方式。BIOS 下
  `altboot -p /dev/sdX` 不可用（无 UEFI BootOrder），请在
  BIOS 里调整启动顺序。
- 跨模式克隆（`--boot-mode`）：BIOS 源克隆 UEFI 目标时，若
  源系统未安装签名版 GRUB/shim（Debian 的 shim-signed、
  grub-efi-amd64-signed），目标盘的 UEFI loader 为未签名版，
  开启 Secure Boot 的机器会拒绝启动；需要 SB 的环境请先在
  源系统装好签名包再克隆。
- LV 文件系统：仅 ext4/xfs/swap。
- 不支持 `/boot` 在 LVM 内或与 `/` 同 LV 的布局（需要独立
  `/boot` 分区；非 LVM 布局下 `/boot` 在根内可接受，见 3.4
  的实测布局）。
- 块管线吞吐：单线程实现，未做并行（大量小文件/大卷备份
  以扫描+逐块传输速度为准）。
- altclient：整盘与文件集策略均完整执行（整盘策略走抽
  取后的整盘备份引擎，与 `altroot backup` 服务器模式同
  一套引擎，不调外部二进制）。老工具（altroot/altbackup
  直接运行）不向服务器上报机器码，疑似克隆标记只覆盖
  上报的客户端（altclient）。

## 12. 故障排查

| 现象 | 先查什么 |
|---|---|
| clone/restore 动盘前报缺工具 | 预检会一次性列清（工具名+包名+安装命令）；按发行版分册的命令装齐后重跑，目标盘未被动过 |
| 备份在打包阶段报「spool 空间不足」 | 报错含需要/可用/目录三要素；用 `--spool-dir` 或 `ALTROOT_SPOOL_DIR` 把 spool 指到空间充足的目录（约最大卷大小），或清理 spool 所在文件系统 |
| `--sync` 被拒绝 | 逐项核对：目标盘指纹是否与当前源 VG（名+UUID）一致、目标 VG 是否全在目标盘、LV 是否一一对应、有无目标 LV 已挂载；无指纹的克隆不能 sync，只能重克隆 |
| 克隆/恢复系统首启掉 emergency mode | 多半是 fstab 里未克隆设备的挂载：看 finalize 的守卫输出与被注释行（`# altroot: device not cloned` 前缀）；源系统新增本地挂载后应重跑克隆/恢复让守卫处理 |
| 快照 activate 后没进快照 | GRUB 层需 `GRUB_DEFAULT=saved`：`altboot` 会提示并经确认自动改；或先用 `altboot --next` 一次性验证 |
| EL 系快照 status 报 rd.lvm.lv 警告 | 清单过期只警告不阻断：按警告把 `/etc/default/grub` 的 `rd.lvm.lv` 修正为实际 LV 集合并重生成 grub.cfg；生成的条目本身已由工具修正 |
| 恢复时报 VG 名冲突 | 源/克隆 VG 在线同名触发守卫：`restore --vg-name <新名>` 换名恢复 |
| 连不上服务器/证书报错 | 核对 `--pin` 指纹与服务端启动日志打印值是否一致；令牌是否与服务端一致（注册制下用本机令牌）；首次连接先交互确认钉住 |
| 无 rsync 的系统 sync 删除不传播 | tar 通道的已知口径（产品会明示警告）：删除类改动需手工处理或装 rsync 后重跑 |
| 块化集被旧版客户端恢复报错 | 块化集只能由新版客户端恢复（错误是明确的）；升级客户端，或用服务器上的旧整包集 |
| 策略到点不执行 | 先看 `altclient jobs`：策略是否已同步到本机、cron/时区是否合法（非法策略永不触发）；再看 daemon 日志与管理台执行史；服务器短时不可达时执行照常排队、恢复后补报 |
| altclient sync 报 403 | 同步仅限注册客户端：超级令牌没有策略，须用管理台为本机注册的客户端令牌 |
| 整盘策略执行失败 | 先看失败原因：磁盘布局发现失败（见 daemon 日志）、服务器不可达（执行照常排队、恢复后补报）；定时重备每次以新快照提交，旧快照保留 |
| 主机绑定不符 | 绑定不符即拒（无宽限）：请在销售网站自助解绑后重新签发，或联系销售；UUID 未对上、但锚点仍对上时只提示降级、授权仍有效，建议续期时重新绑定；恢复与只读不受影响 |

## 13. 策略下发与 altclient

管理台配策略、客户端到点执行、执行结果回管理台——
服务器绝不主动连接客户端，所有流量都是客户端发起的，
服务器短时不可达时本地排队、恢复后补报。

### 13.1 策略是什么

一条策略绑定：一个**注册客户端**（令牌身份）＋一个
**备份集**（集名）＋**集类型**（整盘 `disk` 或文件集
`fileset`）＋**标准五段 cron**（分 时 日 月 周）＋
**时区**（IANA 名，如 `Asia/Shanghai`，留空为 UTC）＋
**执行参数**＋**版本号**＋一次性**立即跑一次**标记。

- 文件集参数形如
  `{"paths": ["/etc", "/home"], "excludes": ["*.tmp"]}`，
  路径须为绝对路径；新建策略时参数沿用该客户端与集的
  上次策略（表单预填、留空则沿用），首次建策略请填写。
  注意：手动跑的备份（`altbackup` 直接运行）不记录扫描
  参数，文件集清单里也没有扫描根——所以手动备份的参数
  无法被策略表单沿用，这是已知口径，不是 bug。
- 整盘策略无参数（整盘备份本来就覆盖整个系统；服务器
  会把整盘策略的执行参数规范化为 `{}`，带参数的整盘
  策略会被拒绝）。执行参数映射因此是固定的：集名来自
  策略，服务器/令牌/PIN 来自 altclient 自身配置
  （`/etc/altroot/altclient.conf`），spool 目录来自客户
  机环境变量 `ALTROOT_SPOOL_DIR`（未设则为引擎缺省
  目录，没有按策略设置的 spool 字段），定时提交一律
  `force=true`（每次以新快照提交、旧快照保留），确认
  永不弹窗（daemon 不能问）。
- 每次编辑版本号加一；客户端同步时只拉取版本变化的
  策略与已删除策略的 ID，不重复拉全量。
- 立即跑一次：客户端下次同步后执行一次，不影响周期；
  执行回报到达服务器后标记即被消耗，不会重复跑。
  手动 `altclient run` 一个带标记的策略即消耗该标记。

### 13.2 altclient 安装与启停

客户端包自带 altclient，但**装包不自动启用**：

```sh
# 填 /etc/altroot/altclient.conf：SERVER_URL、TOKEN（注册
# 客户端令牌，不是超级令牌）、可选 PIN 与 SYNC_INTERVAL
systemctl enable --now altclient
```

服务以 root 运行（文件集备份要读系统路径），前台跑
`altclient daemon`（systemd `Type=simple`）；停止时等
待执行中的备份结束（最长 300 秒，见 service 文件的
`TimeoutStopSec`）。配置路径可用环境变量
`ALTCLIENT_CONFIG` 覆盖，状态目录可用
`ALTCLIENT_STATE_DIR` 覆盖（主要用于测试）。

### 13.3 altclient 命令

- `altclient daemon`：前台调度器。启动即同步一次，之后
  每 `SYNC_INTERVAL` 秒（缺省 300，最小 30）同步一次；
  每 30 秒 tick 一次，按策略时区判断当前分钟是否到点。
  同一策略同一分钟只跑一次（去重键为策略时区的分钟），
  秋季回拨重复的那一小时因此只跑一次；上一跑未结束时
  新到点报跳过（原因 `already running`）；错过的分钟不
  补跑（标准 cron 语义），用立即跑一次或 `run` 手动补。
- `altclient sync`：同步一次策略并补报排队回报。
- `altclient backups`：一处看全本身份可见的整盘集与
  文件集；服务器不可达时显示上次缓存列表并注明。
- `altclient jobs`：本机策略（ID、集名、类型、周期、
  时区、版本、立即跑一次）与最近执行史、待补报条数。
- `altclient run <策略 ID 或集名>`：立即执行一个策略；
  集名对应多个策略时须用 ID；仅成功时退出 0。

### 13.4 执行与回报

每次执行（成功、失败、跳过原因）都会回报服务器，
管理台执行史页可见全网记录。服务器不可达时回报进入
本地队列（上限 500 条，超了丢最旧的），每次同步时重
试；服务器明确拒绝的回报（400/403/404）不重试，直接
丢弃并在本地执行史里注明。开源客户端本身不受许可证门控；执行失败时看 daemon
日志与管理台执行史，不会把 daemon 拖死。

### 13.5 整盘策略执行

整盘备份引擎已从 altroot 主程序抽成可导入的库
（`internal/diskbackup`），altclient 的整盘策略直接调
库执行，不调外部 altroot 二进制（免版本漂移）。执行
链路与 `altroot backup` 服务器模式完全一致：发现本机
磁盘布局 → 逐 LV＋/boot＋ESP 的 tar 流 → CAS 分块
上传（spool 落盘＋预检，见第 12 节的 spool 报错行）→
清单上传 → `force=true` 提交新快照。手动 `altroot
backup` 的默认行为不变（无 `--force` 时同名集拒绝，
须显式加 `--force` 才以新快照重备）。开源客户端本身不受许可证门控；整盘执行与文件集路
径一致。

## 14. 许可证（开源版）

本客户端按 Apache License 2.0 开源，无许可证文件、无评估期、
无主机绑定。`altroot machine-id show` 显示的硬件锚点与主机标识
仍可用于向企业版服务端注册；企业版服务端的授权规则见官网。

## 15. 只读挂载（altmount）

`altmount` 是服务器侧的只读挂载工具：把服务器数据目录中的集
或集快照挂成目录，用标准工具查验内容、单文件取出，不整卷恢复。

- `altmount mount <集名> <挂载点> --data <服务器数据目录>`：默认把整集固定到解析出的快照，每卷一个子目录（`lv-root/`、`boot/`……）；`--volume <卷>` 只挂单卷。
- `altmount prepare <集名>`：为无可用索引的集显式生成挂载索引（sidecar，存于快照目录，随快照生命周期）；索引缺失或损坏时挂载明确失败，不隐式全量扫描。
- `altmount pins` / `altmount release`：查看与释放残留的挂载保护。
- 挂载只读（`ro,nodev,nosuid,noexec`，不开 `allow_other`），写操作一律拒绝；挂载期间快照受 pin 保护，删除、保留剪枝与 GC 不得破坏正在读的快照（删挂载中快照报“正在使用中”）。
- 支持文件集与 CAS tar 卷；无随机访问索引的整流 gzip 卷 v1 不支持挂载。挂载不进 producing 许可门控；符号链接保留原文；不提供 ACL/xattr/SELinux 的完整还原。

完整参数见 `man altmount.1`。
