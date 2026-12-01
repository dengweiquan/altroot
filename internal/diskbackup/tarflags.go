package diskbackup

import (
	"fmt"
	"os/exec"
	"sync"
)

var (
	tarFlagsOnce  sync.Once
	tarFlagsExtra []string
	tarFlagsLabel string
	tarFlagsErr   error
)

// TarAttrFlags probes the local tar once for ACL/xattr/SELinux flag
// support, degrading gracefully: full (acls+xattrs+selinux) ->
// xattrs+selinux -> selinux -> none.
func TarAttrFlags() ([]string, string, error) {
	tarFlagsOnce.Do(func() {
		if _, err := exec.LookPath("tar"); err != nil {
			tarFlagsErr = fmt.Errorf("rsync 和 tar 都不可用，无法拷贝文件")
			return
		}
		candidates := []struct {
			label string
			flags []string
		}{
			{"acls+xattrs+selinux", []string{"--acls", "--xattrs", "--selinux"}},
			{"xattrs+selinux", []string{"--xattrs", "--selinux"}},
			{"selinux", []string{"--selinux"}},
			{"无（仅权限/属主/时间）", nil},
		}
		for _, c := range candidates {
			args := append([]string{}, c.flags...)
			args = append(args, "-cf", "/dev/null", "-T", "/dev/null")
			if err := exec.Command("tar", args...).Run(); err == nil {
				tarFlagsExtra, tarFlagsLabel = c.flags, c.label
				return
			}
		}
		tarFlagsErr = fmt.Errorf("tar 无法创建空归档，环境异常")
	})
	return tarFlagsExtra, tarFlagsLabel, tarFlagsErr
}
