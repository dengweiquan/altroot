//go:build linux

package altmount

import "syscall"

// Linux mount flags for the strict direct mount (ro,nodev,nosuid,noexec).
const mountFlags = uintptr(syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC)
