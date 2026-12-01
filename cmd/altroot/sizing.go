package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/run"
)

// LV target sizing rules (v0.8.0):
//
//   - swap keeps its source size;
//   - when the target VG can hold the source data LVs, every data LV
//     keeps its source size exactly — LVs are never scaled up: the
//     surplus stays unallocated in the new VG (growing an LV later is
//     easy and online; shrinking one is hard, for xfs impossible);
//   - only when the target is smaller do data LVs shrink, in
//     proportion to their share of the source data space, with a
//     floor of used*1.2 (min 1 GiB) so the data always fits.
//
// On top of the defaults the user may override individual LV sizes
// (--lv-size or the interactive editor). Overrides are validated
// against the same floors; swap may not go below 1 GiB.

const (
	miB = 1 << 20
	giB = 1 << 30
)

// lvSwapFloor is the smallest size a swap LV may be assigned.
const lvSwapFloor = giB

func alignMiB(b uint64) uint64 { return (b + miB - 1) / miB * miB }

// lvDataFloor is the smallest size a data LV may be assigned:
// ceil(used*1.2) rounded up to whole MiB, at least 1 GiB.
func lvDataFloor(used uint64) uint64 {
	f := alignMiB(used * 12 / 10)
	if f < giB {
		f = giB
	}
	return f
}

// parseLVSize parses a user size: "100G", "51200M", "2T", "1.5T",
// "1024B" or a bare number (GiB). Suffixes are binary (K/M/G/T),
// case-insensitive; a trailing "B" is ignored ("100GB" == "100G").
func parseLVSize(s string) (uint64, error) {
	orig := s
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf(run.Tr("大小为空"))
	}
	mult := float64(giB)
	if c := s[len(s)-1]; c == 'B' || c == 'b' {
		mult = 1
		s = s[:len(s)-1]
	}
	if s != "" {
		switch c := s[len(s)-1]; {
		case c == 'K' || c == 'k':
			mult = 1 << 10
			s = s[:len(s)-1]
		case c == 'M' || c == 'm':
			mult = 1 << 20
			s = s[:len(s)-1]
		case c == 'G' || c == 'g':
			mult = 1 << 30
			s = s[:len(s)-1]
		case c == 'T' || c == 't':
			mult = 1 << 40
			s = s[:len(s)-1]
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf(run.Tr("无法解析大小 %q（示例: 100G / 51200M / 2T）"), orig)
	}
	return uint64(v * mult), nil
}

// parseLVSizeFlags turns repeated --lv-size "name=size" flags into an
// override map (LV name -> bytes). LV name validation happens in
// planLVSizes.
func parseLVSizeFlags(flags []string) (map[string]uint64, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	out := map[string]uint64{}
	for _, f := range flags {
		name, val, ok := strings.Cut(f, "=")
		if !ok || name == "" {
			return nil, fmt.Errorf(run.Tr("--lv-size 格式应为 LV名=大小（收到 %q）"), f)
		}
		v, err := parseLVSize(val)
		if err != nil {
			return nil, fmt.Errorf("--lv-size %s: %v", f, err)
		}
		out[name] = v
	}
	return out, nil
}

// planLVSizes computes the target size (bytes) of every LV in lvs for
// a VG with vgSpace usable bytes, applying user overrides (LV name ->
// bytes). It returns an error for unknown LV names and for overrides
// below the floors. The returned total may exceed vgSpace (floors
// binding or oversized overrides); negotiating that is the caller's
// job.
func planLVSizes(lvs []lvClone, vgSpace uint64, overrides map[string]uint64) ([]uint64, error) {
	byName := map[string]int{}
	for i := range lvs {
		byName[lvs[i].name] = i
	}
	for name := range overrides {
		if _, ok := byName[name]; !ok {
			names := make([]string, 0, len(lvs))
			for i := range lvs {
				names = append(names, lvs[i].name)
			}
			return nil, fmt.Errorf(run.Tr("--lv-size 指定的 LV %q 不存在，可用的 LV: %s"), name, strings.Join(names, ", "))
		}
	}

	var swapTotal, srcDataTotal uint64
	for i := range lvs {
		if lvs[i].isSwap() {
			swapTotal += lvs[i].srcSize
		} else {
			srcDataTotal += lvs[i].srcSize
		}
	}
	dataSpace := uint64(0)
	if vgSpace > swapTotal {
		dataSpace = vgSpace - swapTotal
	}

	sizes := make([]uint64, len(lvs))
	overridden := make([]bool, len(lvs))
	for i := range lvs {
		lc := &lvs[i]
		if lc.isSwap() {
			sizes[i] = lc.srcSize
			continue
		}
		if srcDataTotal == 0 || dataSpace >= srcDataTotal {
			sizes[i] = lc.srcSize // fits: 1:1, never scale up
			continue
		}
		// Target smaller: proportional share of the data space
		// (computed in MiB to avoid uint64 overflow), floored.
		var prop uint64
		if denom := srcDataTotal / miB; denom > 0 {
			prop = (lc.srcSize / miB) * (dataSpace / miB) / denom * miB
		}
		if f := lvDataFloor(lc.used); prop < f {
			prop = f
		}
		sizes[i] = prop
	}

	// Apply user overrides.
	for name, v := range overrides {
		i := byName[name]
		v = alignMiB(v)
		if lvs[i].isSwap() {
			if v < lvSwapFloor {
				return nil, fmt.Errorf(run.Tr("LV %s 的目标大小 %s 小于 swap 下限 %s"), name, diskbackup.Human(v), diskbackup.Human(lvSwapFloor))
			}
		} else if f := lvDataFloor(lvs[i].used); v < f {
			return nil, fmt.Errorf(run.Tr("LV %s 的目标大小 %s 小于下限 %s（已用 %s 的 1.2 倍）"), name, diskbackup.Human(v), diskbackup.Human(f), diskbackup.Human(lvs[i].used))
		}
		sizes[i] = v
		overridden[i] = true
	}

	// If floors pushed the data total past the data space, take the
	// excess back out of the largest non-overridden LV (down to its
	// floor). Anything still over is left for the caller to negotiate.
	var dataTotal uint64
	for i := range lvs {
		if !lvs[i].isSwap() {
			dataTotal += sizes[i]
		}
	}
	if dataTotal > dataSpace {
		excess := dataTotal - dataSpace
		li := -1
		for i := range lvs {
			if lvs[i].isSwap() || overridden[i] {
				continue
			}
			if li < 0 || sizes[i] > sizes[li] {
				li = i
			}
		}
		if li >= 0 {
			if floor := lvDataFloor(lvs[li].used); sizes[li] > floor && sizes[li]-floor >= excess {
				sizes[li] -= excess
			}
		}
	}
	return sizes, nil
}

// editLVSizes interactively adjusts planned LV sizes (sizes is
// modified in place). Each LV is prompted with its floor; empty input
// keeps the current value. The loop repeats until the total fits
// vgSpace; EOF on stdin cancels the clone.
func editLVSizes(lvs []lvClone, sizes []uint64, vgSpace uint64) {
	for {
		for i := range lvs {
			lc := &lvs[i]
			floor := lvDataFloor(lc.used)
			if lc.isSwap() {
				floor = lvSwapFloor
			}
			for {
				var prompt string
				if lc.isSwap() {
					prompt = fmt.Sprintf(run.Tr("  %s [swap] 源 %s，最小 %s，当前计划 %s，新大小（回车保持）: "),
						lc.name, diskbackup.Human(lc.srcSize), diskbackup.Human(floor), diskbackup.Human(sizes[i]))
				} else {
					prompt = fmt.Sprintf(run.Tr("  %s [%s] 源 %s，已用 %s，最小 %s，当前计划 %s，新大小（回车保持）: "),
						lc.name, lc.fstype, diskbackup.Human(lc.srcSize), diskbackup.Human(lc.used), diskbackup.Human(floor), diskbackup.Human(sizes[i]))
				}
				line, ok := run.PromptLine(prompt)
				if !ok {
					run.Die("已取消")
				}
				if line == "" {
					break
				}
				v, err := parseLVSize(line)
				if err != nil {
					fmt.Printf(run.Tr("    %v，请重新输入\n"), err)
					continue
				}
				v = alignMiB(v)
				if v < floor {
					fmt.Printf(run.Tr("    %s 小于最小值 %s，请重新输入\n"), diskbackup.Human(v), diskbackup.Human(floor))
					continue
				}
				sizes[i] = v
				break
			}
		}
		var total uint64
		for _, s := range sizes {
			total += s
		}
		if total <= vgSpace {
			fmt.Printf(run.Tr("  合计 %s，可用 %s，未分配 %s\n"), diskbackup.Human(total), diskbackup.Human(vgSpace), diskbackup.Human(vgSpace-total))
			return
		}
		fmt.Printf(run.Tr("  合计 %s 超出可用空间 %s（多 %s），请再缩小某个 LV（Ctrl+C 取消）\n"),
			diskbackup.Human(total), diskbackup.Human(vgSpace), diskbackup.Human(total-vgSpace))
	}
}
