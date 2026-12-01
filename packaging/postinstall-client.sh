#!/bin/sh
# altroot client package postinstall: dependency notice.
#
# altroot/altboot drive a chain of external tools (mkfs.*, LVM,
# GRUB, efibootmgr, ...). The package's Depends cover the common
# ones, but some are only needed for some operations (mkfs.vfat
# only for UEFI targets, ...) and manual installs bypass the
# package manager entirely — so after installation, check what is
# actually on PATH and print what is missing, with the install
# command for this distro family. Advisory only: never fail the
# installation (exit 0). The runtime preflight in altroot itself
# re-checks the hard requirements before a disk is touched.
#
# Language follows the locale, mirroring the tools' i18n rule:
# zh* -> Chinese, anything else -> English.

zh=0
for v in "$LC_ALL" "$LC_MESSAGES" "$LANG"; do
    case $v in
        zh*) zh=1 ;;
    esac
    [ -n "$v" ] && break
done

# --- config relocation: /etc/altroot.conf -> /etc/altroot/altroot.conf ---
# Releases up to 1.7 shipped the client config as the flat file
# /etc/altroot.conf; it now lives in the /etc/altroot/ directory
# (the tools keep reading the flat file as a fallback, so nothing
# breaks either way — this migration only tidies up). Rules:
#   old file only            -> move it to the new location;
#   both, identical          -> drop the old copy (content lives on);
#   both, new one is the pristine shipped sample (checksum below)
#                            -> the old file is the admin's real
#                               config: move it over the sample;
#   both, different, new one customized -> keep both, warn that
#                               the new path wins.
# SAMPLE_SHA256 is the sha256 of etc/altroot.conf.example as
# shipped in this package; update it whenever that file changes.
# If it ever goes stale the migration degrades to the safe
# "warn, touch nothing" branch — never to data loss.
SAMPLE_SHA256=d1cb815775ea87006419f848bd5e0e8feeb397b03c2849fd3f69169a3d78e36c
old_conf=/etc/altroot.conf
new_conf=/etc/altroot/altroot.conf
conf_migrated=0
conf_warn=0
if [ -f "$old_conf" ]; then
    if [ ! -f "$new_conf" ]; then
        mkdir -p /etc/altroot 2>/dev/null || true
        if mv "$old_conf" "$new_conf" 2>/dev/null; then
            conf_migrated=1
        else
            conf_warn=1
        fi
    elif cmp -s "$old_conf" "$new_conf"; then
        rm -f "$old_conf" 2>/dev/null || conf_warn=1
        conf_migrated=1
    elif command -v sha256sum >/dev/null 2>&1 && \
         [ "$(sha256sum "$new_conf" 2>/dev/null | awk '{print $1}')" = "$SAMPLE_SHA256" ]; then
        if mv "$old_conf" "$new_conf" 2>/dev/null; then
            conf_migrated=1
        else
            conf_warn=1
        fi
    else
        conf_warn=1
    fi
fi
if [ $conf_migrated = 1 ]; then
    echo "================================================================"
    if [ $zh = 1 ]; then
        echo "altroot：已把旧配置文件 $old_conf 迁移到新位置 $new_conf。"
    else
        echo "altroot: migrated the legacy config $old_conf to $new_conf."
    fi
    echo "================================================================"
elif [ $conf_warn = 1 ]; then
    echo "================================================================"
    if [ $zh = 1 ]; then
        echo "altroot：注意：$new_conf 与旧 $old_conf 都存在且内容不同，"
        echo "新路径优先，旧文件保留未动；确认无用后可手动删除旧文件。"
    else
        echo "altroot: note: both $new_conf and legacy $old_conf exist"
        echo "with different contents. The new path takes precedence;"
        echo "the legacy file was left untouched (delete it once unused)."
    fi
    echo "================================================================"
fi

# Package manager + install verb for this system.
mgr=""
if command -v apt-get >/dev/null 2>&1; then
    mgr="apt-get install -y"
    fam=deb
elif command -v dnf >/dev/null 2>&1; then
    mgr="dnf install -y"
    fam=rpm
elif command -v yum >/dev/null 2>&1; then
    mgr="yum install -y"
    fam=rpm
elif command -v zypper >/dev/null 2>&1; then
    mgr="zypper install -y"
    fam=rpm
else
    fam=other
fi

missing_tools=""
missing_pkgs=""
# note <display> <deb-pkg> <rpm-pkg>: record a missing item.
note() {
    missing_tools="$missing_tools
  - $1"
    pkg=$2
    [ "$fam" = rpm ] && pkg=$3
    case " $missing_pkgs " in
        *" $pkg "*) ;;
        *) missing_pkgs="$missing_pkgs $pkg" ;;
    esac
}
# have <name...>: true when any of the names is on PATH.
have() {
    for n in "$@"; do
        command -v "$n" >/dev/null 2>&1 && return 0
    done
    return 1
}

have sgdisk            || note "sgdisk (gdisk)" gdisk gdisk
have mkfs.vfat         || note "mkfs.vfat" dosfstools dosfstools
have mkfs.xfs          || note "mkfs.xfs" xfsprogs xfsprogs
have mkfs.ext4         || note "mkfs.ext4" e2fsprogs e2fsprogs
have efibootmgr        || note "efibootmgr" efibootmgr efibootmgr
# The command line takes the first package alternative (the
# tool itself ships in grub-pc on BIOS systems, grub-efi-* on
# UEFI ones); the runtime preflight prints the same collapsed form.
have grub-install grub2-install || note "grub-install / grub2-install" grub-pc grub2-tools
have pvcreate lvcreate || note "pvcreate/lvcreate (lvm2)" lvm2 lvm2
if ! have rsync && ! have tar; then
    note "rsync / tar" rsync rsync
fi

if [ -n "$missing_tools" ]; then
    echo "================================================================"
    if [ $zh = 1 ]; then
        echo "altroot 依赖提示：以下工具未找到，整盘克隆/恢复等功能可能不可用："
        printf '%s\n' "$missing_tools"
        if [ -n "$mgr" ]; then
            echo "安装命令：$mgr$missing_pkgs"
        fi
        echo "（本提示不影响安装结果；altroot 在动盘前还会再做一次必需工具预检。）"
    else
        echo "altroot dependency notice: the following tools were not found;"
        echo "whole-disk clone/restore and related features may be unavailable:"
        printf '%s\n' "$missing_tools"
        if [ -n "$mgr" ]; then
            echo "Install them with: $mgr$missing_pkgs"
        fi
        echo "(This notice does not affect the installation; altroot re-checks"
        echo "the hard requirements before a target disk is touched.)"
    fi
    echo "================================================================"
fi
exit 0
