package run

import (
	"fmt"
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/license"
)

// English reports whether user-facing messages should be in
// English. Resolution follows the libc locale convention with an
// explicit override on top: ALTROOT_LANG, then LC_ALL,
// LC_MESSAGES, LANG. A value starting with "zh" selects Chinese
// (the tools' native language); anything else — en_*, C, POSIX,
// and even a completely unset locale — selects English, so
// terminals that cannot render CJK (serial consoles, iLO/KVM
// viewers with bitmap fonts) stay readable by default while a
// Chinese desktop/SSH session (which forwards a zh locale) keeps
// Chinese.
var English = detectEnglish()

func detectEnglish() bool {
	for _, k := range []string{"ALTROOT_LANG", "LC_ALL", "LC_MESSAGES", "LANG"} {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			continue
		}
		return !strings.HasPrefix(strings.ToLower(v), "zh")
	}
	return true
}

// Tr translates a Chinese UI string through the catalog when
// English is active. Strings missing from the catalog pass
// through unchanged, so translation coverage can grow
// incrementally without breaking untranslated call sites.
func Tr(format string) string {
	if !English {
		return format
	}
	if en, ok := catalog[format]; ok {
		return en
	}
	return format
}

// PrintVersion prints "<prog> <version>" as the first line — a
// stable, script-friendly format — followed by the copyright holder,
// the project attribution, the commercial licensing contact, and
// the authorization mode. The open-source client always reports
// the open edition (Apache-2.0); there is no license file and no
// evaluation period. This is a read-only path.
func PrintVersion(prog, version string) {
	fmt.Println(prog, version)
	fmt.Println("Copyright (c) 2026 厦门维讯信息科技有限公司 (Xiamen Weixun Information Technology Co., Ltd.)")
	fmt.Println(Tr("项目规划：邓伟权"))
	fmt.Println(Tr("商业授权联系：sales@xmweixun.com"))
	fmt.Println(Tr("商务合作：dengweiquan@gmail.com"))
	st := license.ResolveReadOnly(prog, license.MajorOf(version))
	switch {
	case st.Mode == license.ModeOpen:
		fmt.Println(Tr("版本类型：开源版（Apache-2.0）"))
	case st.EvalErr != nil:
		fmt.Println(Tr("版本类型：评估版（评估期无法确定）"))
	case st.Mode == license.ModeLicensed && st.VersionMismatch:
		fmt.Println(Tr("版本类型：授权版（不包含当前大版本）"))
		if st.Lic != nil {
			fmt.Println(fmt.Sprintf(Tr("所购大版本：%s，当前大版本：%s"), st.Lic.Versions, license.MajorOf(version)))
		}
		fmt.Println(Tr("请联系 sales@xmweixun.com 获取授权"))
	case st.Mode == license.ModeLicensed && !st.Expired:
		fmt.Println(Tr("版本类型：授权版"))
		if st.Lic != nil {
			if st.Perpetual {
				fmt.Println(fmt.Sprintf(Tr("授权给：%s（永久授权，所购大版本 %s）"), st.Lic.Licensee, st.Lic.Versions))
			} else {
				fmt.Println(fmt.Sprintf(Tr("授权给：%s（有效期至 %s）"), st.Lic.Licensee, st.Expires))
			}
		}
		// Bound licenses report their binding state.
		if st.Binding.Bound {
			switch {
			case st.Binding.Degraded():
				fmt.Println(Tr("主机绑定：已绑定（UUID 未对上，锚点仍匹配，建议续期时重新绑定）"))
			case !st.Binding.Match && st.Binding.NoLiveAnchors:
				fmt.Println(Tr("主机绑定：本机无可读硬件锚点"))
			case !st.Binding.Match:
				fmt.Println(Tr("主机绑定：不符（本机锚点与许可证不符）"))
			default:
				fmt.Println(Tr("主机绑定：已绑定（锚点一致）"))
			}
		}
	case st.Mode == license.ModeLicensed:
		fmt.Println(Tr("版本类型：授权版已过期"))
		fmt.Println(Tr("请联系 sales@xmweixun.com 获取授权"))
	case st.Expired:
		fmt.Println(Tr("版本类型：评估版已过期"))
		fmt.Println(Tr("请联系 sales@xmweixun.com 获取授权"))
	case st.NotStarted:
		fmt.Println(Tr("版本类型：评估版（评估期未开始，首次 producing 操作起计）"))
	default:
		fmt.Println(fmt.Sprintf(Tr("版本类型：评估版（有效期至 %s，剩余 %d 天）"), st.Expires, st.DaysLeft))
	}
}
