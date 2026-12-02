//go:build darwin

package altmount

// Darwin has no MS_* mount flags; altmount is a Linux tool and Mount
// is not expected to run here. This value exists only so the package
// compiles on darwin (dev verification); it is never a valid mount.
const mountFlags = uintptr(0)
