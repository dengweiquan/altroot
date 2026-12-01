package main

import (
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/run"
)

// isWriteMode reports whether an altboot mode mutates boot state
// (NVRAM entries, BootOrder, or the GRUB default): those verbs are
// producing operations and are gated. Choosing which disk boots
// next — primary (-p) and next (--next) — produces no new data
// and must stay available to rescue a machine, so those two are
// NOT gated, even without a usable authorization; alternate (-a)
// still sets a persistent target and stays gated, as do delete,
// cleanup, and import. The list verb, export, -V, and help never
// reach the gate.
func isWriteMode(mode string) bool {
	switch mode {
	case "alternate", "delete", "cleanup", "import":
		return true
	default: // "primary", "next", "show", "export"
		return false
	}
}

// enforceLicense applies the commercial gate to one altboot write
// verb — the same decision table and messages as altroot's gate
// (see internal/license). The mode is decided by the license
// state, not by the build: no usable license means the
// evaluation edition, timed from the first producing operation
// (altboot gets 1 year). Resolving here ensures the stamp: the
// first write verb starts the period and is allowed. Read-only
// verbs never call this.
func enforceLicense() {
	st := license.Resolve("altboot", license.MajorOf(version))
	switch license.Gate(st, license.OpProducing) {
	case license.DecideAllow:
		// Silent, except for a degraded-binding note below.
	case license.DecideAllowExpiringSoon:
		if st.Mode == license.ModeLicensed {
			run.Info("提醒：商业许可证将于 %s 到期（剩余 %d 天），请尽早联系 sales@xmweixun.com 续期", st.Expires, st.DaysLeft)
		} else {
			run.Info("提醒：评估期将于 %s 到期（剩余 %d 天），请尽早联系 sales@xmweixun.com 获取授权", st.Expires, st.DaysLeft)
		}
	case license.DecideBlock:
		switch st.RefusalKind() {
		case "eval-unknown":
			run.Die("评估起始时间无法记录（%v），无法确定评估期；请检查 /etc/altroot 或 ~/.config/altroot 的写入权限", st.EvalErr)
		case "eval-not-started":
			// Defensive only: the ensuring resolver above
			// stamps first and never returns this.
			run.Die("评估期尚未开始且无法建立评估戳记；请检查 /etc/altroot 或 ~/.config/altroot 的写入权限")
		case "version-mismatch":
			run.Die("商业许可证不包含当前大版本（所购大版本 %s，当前大版本 %s），无法继续执行；请购买新大版本授权或联系 sales@xmweixun.com", st.Lic.Versions, license.MajorOf(version))
		case "binding-mismatch":
			run.Die("许可证主机绑定不符，无法继续执行；请在销售网站自助解绑后重新签发，或联系 sales@xmweixun.com")
		case "licensed-expired":
			run.Die("商业许可证已于 %s 到期，无法继续执行；请联系 sales@xmweixun.com 续期", st.Expires)
		default: // "eval-expired"
			run.Die("评估期已于 %s 到期，无法继续执行；请联系 sales@xmweixun.com 获取授权", st.Expires)
		}
	}
	// A license accepted on the two-anchor rule alone (UUID did
	// not match) still authorizes, but the operator should hear
	// about it: the binding is degraded and should be rebound at
	// the next renewal.
	if st.Binding.Degraded() {
		run.Info("提示：硬件锚点部分变化（UUID 未对上），授权仍有效；建议下次续期时重新绑定")
	}
}
