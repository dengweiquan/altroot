# altroot

[![GitHub release](https://img.shields.io/github/v/release/dengweiquan/altroot)](https://github.com/dengweiquan/altroot/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

[中文](README.md) | [日本語](README_JA.md)

The **open-source client** of the altroot Linux whole-disk clone and recovery tool, under the Apache License 2.0. Whole-disk cloning and snapshots take inspiration from HP-UX DRD (Dynamic Root Disk); network backup and PXE recovery take inspiration from HP-UX Ignite-UX's make_net_recovery.

Website: https://altrootdisk.xmweixun.com/ · Manual: [docs/manual.md](docs/manual.md) (Chinese)

## Free vs Enterprise

The open-source client is **free**: no time limit, no host binding, no license file.

- **Local whole-disk clone**: file-level clone of the running system onto another disk, independently bootable.
- **Local backup and restore**: whole-disk and file-set backups to a local directory; restore a whole disk onto any target disk.
- **Same-disk snapshot**: a bootable rollback copy inside the local VG; if an upgrade goes wrong, switch the GRUB default entry to roll back.
- **Boot switching**: altboot switches the boot target by disk or by GRUB menu entry.

The following are **Enterprise** products and are **not** in this repository:

- **altserver**: the centralized backup server — content-addressed block dedup pool, web console, per-machine tokens with ownership isolation, PXE network recovery.
- **`clone --sync`**: incremental re-sync of an existing whole-disk clone (only changed files).
- Enterprise purchase and licensing: https://altrootdisk.xmweixun.com/contact.html

## The six tools

- **`altroot`**: whole-disk clone, same-disk snapshot, whole-disk backup/restore (to altserver or a local directory). Minimal surface: `altroot -c /dev/sdX`, `altroot -C|-U|-a|-x`, `altroot -b|-R|-l -s <URL>`.
- **`altboot`**: boot target management. Switch by disk at the UEFI layer (`-p /dev/sdX`) or by menu entry at the GRUB layer; `-N` affects only the next boot; also stale-entry cleanup and export/import.
- **`altbackup`**: file-level backup. Back up files/directories into a file set, uploading only blocks the server does not already have: `altbackup -s <URL> -n <set> <paths...>`.
- **`altrestore`**: file-level restore. Restore by set name to the original path or a changed root; never overwrites existing files by default: `altrestore -s <URL> -n <set> [-S <snapshot-id>] [-d <dir>]`.
- **`altclient`**: policy executor. A systemd daemon that runs backups (whole-disk and file sets) on the schedule the server sends and reports each run; also a unified query surface: `altclient -l|-j|-e <policy>`.
- **`altmount`**: read-only mount. Mount a set/snapshot as a directory for inspection and single-file retrieval (one subdirectory per volume, or a single volume); covers file sets and CAS tar volumes, not whole-volume restore; snapshots under mount are pin-protected.

## Topology

```
Protected machine (client)               Backup server (Enterprise, separate host)
┌──────────────────────────────┐        ┌───────────────────────────────┐
│ altroot   clone/snapshot/    │        │ altserver                     │
│ altboot   boot switching     │ HTTPS  │  block pool global (CAS,      │
│ altbackup file backup        │ ─────▶ │  cross-machine dedup)         │
│ altrestore file restore      │ only   │  whole-disk sets / file sets  │
│ altclient policy execution   │ missing│  / set snapshots              │
└──────────────────────────────┘ blocks└───────────────┬───────────────┘
                                                        │ PXE assets (:8080)
                                    bare machine netboots → rescue image → whole-disk restore → disk boot
```

Key points: backup data flows only from client to server (token auth + pinned self-signed certificate fingerprint); the block pool is shared globally (`global`) for cross-machine dedup by default, with per-client pools available; same-disk snapshots and whole-disk clones are purely local and need no server.

## Highlights

- **File-level whole-disk clone**: not a sector image — the clone disk gets a fresh identity (new VG name, PARTUUID, filesystem UUIDs), can stay online alongside the original, and device-name drift does not matter (internals only trust PARTUUID/UUID).
- **Same-disk snapshot**: a bootable copy of the system inside the local VG; switch the GRUB default entry to roll back, rolling back only `/`.
- **CAS global dedup**: whole-disk and file sets enter the same content-addressed block pool; a re-backup uploads only changed blocks (measured: re-backing up an unchanged system adds only 0.26% of the logical size in new storage). Chunking is FastCDC-style content-defined chunking (64K–2M variable blocks), each addressed by SHA-256.
- **Set snapshots**: every backup leaves an immutable point in time on the server; the set name points at the latest, and any retained point can be restored by snapshot ID; retention is configured server-side.
- **Cross-firmware clone**: BIOS ↔ UEFI can be forced across modes, MBR source disks clone fine, target is always GPT; Secure Boot-on environments pass the full test matrix (reusing the distro signing chain).
- **Pure Go static binaries**: built with CGO_ENABLED=0, amd64/arm64, no runtime library dependencies; bilingual UI (Chinese/English, auto by locale).

## Install

Download the package for your distro and architecture from [GitHub Releases](https://github.com/dengweiquan/altroot/releases). Verify the SHA-256 checksum (listed in the current.json release asset) before installing:

```bash
sudo dpkg -i altroot_1.12.0-1_amd64.deb   # Debian / Ubuntu, amd64
sudo dpkg -i altroot_1.12.0-1_arm64.deb   # Debian / Ubuntu, arm64
sudo apt-get install -f -y                # if dpkg reports missing dependencies
sudo dnf install ./altroot-1.12.0-1.x86_64.rpm   # RHEL family, x86_64
sudo dnf install ./altroot-1.12.0-1.aarch64.rpm  # RHEL family, aarch64
```

## Quick start

```bash
# 1) Whole-disk clone, minimal loop
sudo altroot -c -y /dev/sdb     # clone the running system disk to /dev/sdb
sudo altboot -py /dev/sdb           # switch the primary boot disk to the clone
reboot                                # boots from the clone disk

# 2) Same-disk snapshot: a rollback point before an upgrade
sudo altroot -C                 # create a snapshot
sudo altroot -U                 # incrementally sync the snapshot
sudo altroot -a                 # switch to the snapshot to roll back

# 3) Local backup and restore (no server needed)
sudo altroot -b -d /data/backups -n myhost   # back up to a local directory, set name myhost
sudo altroot -l -d /data/backups             # list local backup sets
sudo altroot -R -d /data/backups -n myhost /dev/sdb  # restore set myhost to /dev/sdb
```

Full usage: [docs/manual.md](docs/manual.md) (Chinese). Compatibility scope: see the docs page on the website.

## Build from source

```bash
go build ./...                        # Go 1.23+
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/altroot ./cmd/altroot
```

## Contributing

Issues and PRs are welcome. Please read `docs/manual.md` first to understand the behaviour contract; discuss large changes in an issue first. A DCO sign-off is required before a PR is accepted (process to be added).

## License

Apache License 2.0, see [LICENSE](LICENSE); licensing details in [LICENSING.md](LICENSING.md). Copyright Xiamen Weixun Information Technology Co., Ltd.
