package main

import (
	"fmt"
	"strings"

	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/run"
)

// cmdMachineID implements `altroot machine-id [show]`:
//
//   - show (default, and the only subcommand) prints this host's
//     hardware anchor set, the host id reported to altserver, and
//     the binding state of the installed license against those
//     anchors. The anchor values are what the operator hands to
//     the issuing authority to bind a license to this machine.
//
// There is no rotate: identity is the hardware itself, not a file
// on the system disk, so there is nothing to regenerate — and
// regenerating an identity on clone is exactly what used to
// misjudge the same host booting from its clone disk as a new
// machine. A clone keeps the license file and the anchors keep
// matching; a move to another machine is handled by unbinding on
// the sales website and having the license reissued, not by
// minting a local identity.
//
// Show is read-only and works for anyone; it never writes.
func cmdMachineID(args []string) {
	for _, a := range args {
		switch a {
		case "show":
			// Default action; accepted explicitly.
		case "-h", "--help":
			fmt.Printf(`用法: altroot machine-id [show]

  show    显示本机硬件锚点、主机标识与许可证绑定状态（默认）
`)
			return
		default:
			run.Die("未知参数 %s（用法：altroot machine-id [show]）", a)
		}
	}
	showMachineID()
}

func showMachineID() {
	anchors := license.CollectAnchors("")
	if anchors.Count() == 0 {
		fmt.Println("硬件锚点：无可读硬件锚点（SMBIOS UUID、主板序列号、硬盘序列号、网卡 MAC 均不可读）")
	} else {
		if anchors.UUID != "" {
			fmt.Printf("SMBIOS UUID：%s\n", anchors.UUID)
		}
		if anchors.Board != "" {
			fmt.Printf("主板序列号：%s\n", anchors.Board)
		}
		if len(anchors.Disks) > 0 {
			fmt.Printf("硬盘序列号：%s\n", strings.Join(anchors.Disks, "、"))
		}
		if len(anchors.MACs) > 0 {
			fmt.Printf("网卡 MAC：%s\n", strings.Join(anchors.MACs, "、"))
		}
	}
	if id, err := license.HostID(); err == nil {
		fmt.Printf("主机标识（上报服务端用）：%s\n", id)
	} else {
		fmt.Printf("主机标识：无法计算（%v）\n", err)
	}
	st := license.ResolveReadOnly("altroot", license.MajorOf(version))
	switch {
	case st.Mode == license.ModeLicensed && st.VersionMismatch:
		fmt.Printf("许可证绑定：不包含当前大版本（所购大版本 %s，当前大版本 %s）\n", st.Lic.Versions, license.MajorOf(version))
	case st.Mode == license.ModeLicensed && st.Binding.Bound && st.Binding.Match && st.Binding.Degraded():
		fmt.Printf("许可证绑定：已绑定（UUID 未对上，%d 个锚点仍匹配，建议续期时重新绑定）\n", st.Binding.MatchedCount)
	case st.Mode == license.ModeLicensed && st.Binding.Bound && st.Binding.Match:
		fmt.Println("许可证绑定：已绑定（锚点一致）")
	case st.Mode == license.ModeLicensed && st.Binding.Bound:
		if st.Binding.NoLiveAnchors {
			fmt.Println("许可证绑定：不符（本机无可读硬件锚点）")
		} else {
			fmt.Printf("许可证绑定：不符（仅 %d 个锚点对上，需 UUID 对上、至少 2 个锚点对上、或证上唯一锚点对上）\n", st.Binding.MatchedCount)
		}
	case st.Mode == license.ModeLicensed:
		fmt.Println("许可证绑定：已授权")
	case st.Mode == license.ModeOpen:
		fmt.Println("许可证绑定：开源版（Apache-2.0），无需许可证")
	default:
		fmt.Println("许可证绑定：无许可证（评估版）")
	}
}
