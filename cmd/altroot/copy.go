package main

// copy.go: file-tree copying for the whole-disk clone.
//
// rsync is the preferred copier but is NOT part of minimal installs
// (absent on stock CentOS 7). The clone's destinations are always
// freshly-created filesystems, where rsync's --delete is a no-op, so
// a GNU tar pipe is a faithful substitute: --acls --xattrs --selinux
// preserve what -aAX preserves, tar keeps hard links natively (the -H
// semantics), and --one-file-system matches rsync's -x. When neither
// rsync nor full-featured tar exists, flag support is probed once and
// degraded step by step rather than failing the whole clone.
//
// The same-disk LV create/sync mode prefers rsync for its
// --delete semantics (see copySameDisk); when rsync is absent
// it falls back to the tar path with a warning, because a stock
// minimal EL install has no rsync at all and create would
// otherwise be unusable there.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/run"
)

type copyOpts struct {
	hardlinks   bool     // preserve hard links (rsync -H)
	oneFS       bool     // stay on one filesystem (rsync -x)
	tarExcludes []string // tar --exclude patterns (tar fallback only)
	excludes    []string // rsync-style anchored patterns ("/swapfile"), applied to both paths
	incremental bool     // reconcile against an existing tree (clone --sync): enables the SELinux xattr governance below
}

// pseudoFSMountPoints are the mount points of kernel pseudo
// filesystems directly below /: /dev (devtmpfs), /proc (proc),
// /run (tmpfs) and /sys (sysfs). An incremental sync must not
// reconcile them. With -x only the mount-point directory itself
// is visited, and its source-side xattr list — a pseudo fs has
// no security.selinux to offer — disagrees with the label the
// target directory carries on its real filesystem, so rsync -X
// tries to lremovexattr("security.selinux") on the target,
// which SELinux refuses (EPERM; rsync exits 23 — seen on OL7
// with SELinux Enforcing, where sync failed deterministically
// while the create-time copy into a fresh filesystem had no
// pre-existing label to delete and passed). Excluding the
// directories in sync mode leaves them exactly as create made
// them: an rsync exclude also protects the target side from
// --delete, so the (empty) mount-point directories survive,
// ready to be mounted over when the snapshot boots. The first
// copy (create) deliberately keeps the historic behaviour and
// copies them like everything else.
var pseudoFSMountPoints = []string{"/dev", "/proc", "/run", "/sys"}

// SELinux xattr governance for incremental (reconcile) copies.
//
// The pseudo-fs exclusion above fixes the mount-point
// directories, but the same refusal lurks on EVERY source file
// that carries no security.selinux at all: files written while
// the filesystem was mounted on a non-SELinux system (a rescue
// host's chroot regenerating /boot/grub2/grub.cfg is the field
// case) have no label; rsync -X creates the target file — which
// the kernel stamps with a creation-default label — then tries
// to lremovexattr("security.selinux") to match the source, and
// SELinux Enforcing refuses (EPERM, rsync rc 23; reproduced on
// CentOS 7.9 / rsync 3.1.2). Reconciliation must therefore not
// transfer security.selinux verbatim on Enforcing systems:
//
//   - rsync >= 3.1.0: --filter="-x security.selinux" leaves that
//     one xattr out of the transfer; every other attribute
//     (ACLs, remaining xattrs, hard links, --delete) is
//     untouched, so deletion propagation is exact.
//   - older rsync: -X is dropped for the governed run (-aA);
//     all xattrs ride along no more, the weakest form, kept so
//     even ancient builds reconcile instead of dying.
//
// Either way the copied tree is relabelled afterwards with the
// target tree's own file_contexts (setfiles -r), which is the
// authoritative outcome anyway: a clone of this system should
// carry this system's policy labels, and the label-less source
// files get their proper policy type instead of none.
//
// The governance applies ONLY to incremental copies. First
// copies (create / full clone) keep the byte-for-byte historic
// argument lists: their targets are fresh filesystems and -X
// preserves labels verbatim there.
const (
	xattrFull = iota // historic: -aAX transfers xattrs verbatim
	xattrFilterSelinux
	xattrDropX
)

// selinuxSyncMode is the pure decision: (SELinux enforcing,
// rsync version) -> xattr treatment for an incremental copy.
func selinuxSyncMode(enforcing bool, rsyncMajor, rsyncMinor int) int {
	if !enforcing {
		return xattrFull
	}
	if rsyncMajor > 3 || (rsyncMajor == 3 && rsyncMinor >= 1) {
		return xattrFilterSelinux
	}
	return xattrDropX
}

var (
	syncModeOnce  sync.Once
	syncModeValue int
)

// incrementalXattrMode probes the running system once per
// process: SELinux state from the kernel interface and the
// rsync version from its banner.
func incrementalXattrMode() int {
	syncModeOnce.Do(func() {
		maj, min := rsyncVersion()
		syncModeValue = selinuxSyncMode(selinuxEnforcing(), maj, min)
	})
	return syncModeValue
}

// selinuxEnforcing reports whether SELinux is enabled and
// enforcing on the running kernel.
func selinuxEnforcing() bool {
	b, err := os.ReadFile("/sys/fs/selinux/enforce")
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// rsyncVersion parses "rsync  version 3.1.2  protocol version
// 31" into (3, 1); (0, 0) when rsync is absent or unparsable.
func rsyncVersion() (int, int) {
	out, err := exec.Command("rsync", "--version").Output()
	if err != nil {
		return 0, 0
	}
	fields := strings.Fields(string(out))
	for i, f := range fields {
		if f == "version" && i+1 < len(fields) {
			var maj, min int
			if _, err := fmt.Sscanf(fields[i+1], "%d.%d", &maj, &min); err == nil {
				return maj, min
			}
		}
	}
	return 0, 0
}

// governRsyncArgs rewrites the -aAX... head of an rsync
// argument vector for a governed incremental run: mode
// xattrFilterSelinux appends the xattr filter rule, xattrDropX
// strips the X flag from the bundled archive flags, xattrFull
// (and any non--aAX head) leaves the vector untouched.
func governRsyncArgs(args []string, mode int) []string {
	out := append([]string{}, args...)
	switch mode {
	case xattrFilterSelinux:
		out = append(out, "--filter=-x security.selinux")
	case xattrDropX:
		for i, a := range out {
			if strings.HasPrefix(a, "-a") && strings.Contains(a, "X") {
				out[i] = strings.Replace(a, "X", "", 1)
			}
		}
	}
	return out
}

// relabelTree canonicalises the SELinux labels of a copied
// or restored tree against the tree's own file_contexts,
// treating the tree as an alternate root (setfiles -r) — for
// clonesync the tree is mounted at a scratch path its policy
// patterns do not know, so a plain restorecon there would
// mislabel; for a server restore the extracted stream may
// carry no labels at all (D-3: the restored disk boots with
// everything unlabeled_t and sshd refuses to start). Best
// effort: anything missing (no setfiles, no file_contexts in
// the tree) or failing downgrades to a warning, never a failed
// sync or restore — the content is already reconciled at that
// point. It reports whether setfiles actually ran clean, so
// callers can announce the relabel; a skip on a non-SELinux
// tree and a failed run both report false.
func relabelTree(root string) bool {
	setfiles, err := exec.LookPath("setfiles")
	if err != nil {
		return false
	}
	matches, _ := filepath.Glob(filepath.Join(root, "etc/selinux/*/contexts/files/file_contexts"))
	if len(matches) == 0 {
		return false
	}
	if err := run.Live(setfiles, "-r", root, matches[0], root); err != nil {
		run.Warn("同步后重贴 SELinux 标签失败: %v（内容已同步；目标系统启动后可 restorecon -R / 修复）", err)
		return false
	}
	return true
}

// sameDiskRsyncArgs builds the rsync argument vector (without
// source and destination) for a same-disk copy of srcMount.
// incremental is the snapshot sync form — an existing target
// tree reconciled against the source; it additionally excludes
// the pseudo-filesystem mount points (see pseudoFSMountPoints)
// and applies the SELinux xattr governance of mode (create
// passes xattrFull). The create form (incremental=false) is
// byte-for-byte the historic argument list.
func sameDiskRsyncArgs(srcMount string, incremental bool, mode int) []string {
	args := []string{"-aAXH", "--delete", "-x"}
	if srcMount == "/" {
		args = append(args, "--exclude=/swapfile")
		if incremental {
			for _, d := range pseudoFSMountPoints {
				args = append(args, "--exclude="+d)
			}
		}
	}
	if incremental {
		args = governRsyncArgs(args, mode)
	}
	return args
}

// copySameDisk copies one source mountpoint ("/", or "/var" for
// a --with-var clone) into the matching directory of the
// same-disk clone. rsync is preferred for its --delete semantics:
// files deleted on the source disappear from the clone. Minimal
// EL installs ship no rsync; there the tar fallback keeps
// create/sync usable, with the caveat — announced to the user —
// that stale files linger. Both paths stay on one filesystem, so
// a separate /var is never pulled into the root copy (nor the
// other way round). incremental selects the sync form (see
// sameDiskRsyncArgs); create passes false.
func copySameDisk(srcMount, dstDir string, incremental bool) error {
	if _, err := exec.LookPath("rsync"); err == nil {
		mode := xattrFull
		if incremental {
			mode = incrementalXattrMode()
		}
		if mode != xattrFull {
			run.Info("SELinux 强制模式：增量同步不逐字复制 security.selinux 标签，同步后按策略重贴")
		}
		args := sameDiskRsyncArgs(srcMount, incremental, mode)
		src := srcMount
		if !strings.HasSuffix(src, "/") {
			src += "/" // contents, not the directory itself
		}
		if err := run.Live("rsync", append(args, src, dstDir+"/")...); err != nil {
			return err
		}
		if mode != xattrFull {
			relabelTree(dstDir)
		}
		return nil
	}
	run.Warn("rsync 不可用：改用 tar 全量拷贝（源端已删除的文件不会从快照里清掉；要精确同步请安装 rsync）")
	var tarExcludes, excludes []string
	if srcMount == "/" {
		tarExcludes = []string{"./swapfile"}
		if incremental {
			// copyTree turns rsync-style "/sys" into tar's
			// "./sys"; the mount-point directories then stay
			// untouched in sync mode, as with rsync.
			excludes = append(excludes, pseudoFSMountPoints...)
		}
	}
	return copyTree(srcMount, dstDir, copyOpts{hardlinks: true, oneFS: true, tarExcludes: tarExcludes, excludes: excludes})
}

// copyTree copies the contents of srcDir into dstDir, preserving
// ownership, modes, ACLs, xattrs (incl. SELinux labels) and,
// if requested, hard links.
func copyTree(srcDir, dstDir string, opts copyOpts) error {
	if _, err := exec.LookPath("rsync"); err == nil {
		args := []string{"-aAX", "--delete"}
		if opts.hardlinks {
			args = append(args, "-H")
		}
		if opts.oneFS {
			args = append(args, "-x")
		}
		for _, e := range opts.excludes {
			args = append(args, "--exclude="+e)
		}
		mode := xattrFull
		if opts.incremental {
			mode = incrementalXattrMode()
			args = governRsyncArgs(args, mode)
			if mode != xattrFull {
				run.Info("SELinux 强制模式：增量同步不逐字复制 security.selinux 标签，同步后按策略重贴")
			}
		}
		args = append(args, srcDir+"/", dstDir+"/")
		if err := run.Live("rsync", args...); err != nil {
			return err
		}
		if mode != xattrFull {
			relabelTree(dstDir)
		}
		return nil
	}
	extra, label, err := diskbackup.TarAttrFlags()
	if err != nil {
		return err
	}
	run.Info("rsync 不可用，改用 tar 拷贝（属性保留: %s）: %s -> %s", label, srcDir, dstDir)
	createArgs := append([]string{}, extra...)
	createArgs = append(createArgs, "--numeric-owner", "--sparse")
	for _, e := range opts.tarExcludes {
		createArgs = append(createArgs, "--exclude="+e)
	}
	for _, e := range opts.excludes {
		// rsync "/swapfile" (anchored at the transfer root) is
		// "./swapfile" in tar -C terms.
		createArgs = append(createArgs, "--exclude=./"+strings.TrimPrefix(e, "/"))
	}
	if opts.oneFS {
		createArgs = append(createArgs, "--one-file-system")
	}
	createArgs = append(createArgs, "-cf", "-", "-C", srcDir, ".")
	extractArgs := append([]string{}, extra...)
	extractArgs = append(extractArgs, "--numeric-owner", "-xpf", "-", "-C", dstDir)

	create := exec.Command("tar", createArgs...)
	extract := exec.Command("tar", extractArgs...)
	extract.Stderr = os.Stderr
	create.Stderr = os.Stderr
	pipe, err := create.StdoutPipe()
	if err != nil {
		return err
	}
	extract.Stdin = pipe
	if err := create.Start(); err != nil {
		return fmt.Errorf("tar 打包启动失败: %w", err)
	}
	if err := extract.Start(); err != nil {
		create.Process.Kill()
		create.Wait()
		return fmt.Errorf("tar 解包启动失败: %w", err)
	}
	cerr := create.Wait()
	xerr := extract.Wait()
	if ee, ok := cerr.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		// GNU tar exit 1 = "some files differ": files changed while
		// being read on a live source. The stream itself is complete;
		// downgrade to a warning, same as the network-backup path
		// (v0.9.0, uploadTarGz). Applies only to the tar fallback;
		// the rsync path is unaffected.
		run.Info("tar: 拷贝 %s 时有文件发生变化（热克隆可接受）", srcDir)
		cerr = nil
	}
	if cerr != nil {
		return fmt.Errorf("tar 打包失败: %w", cerr)
	}
	if xerr != nil {
		return fmt.Errorf("tar 解包失败: %w", xerr)
	}
	return nil
}
