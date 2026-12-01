package run

import "fmt"

// HumanBytes renders a byte count in IEC form (B/KiB/MiB/GiB/
// TiB), matching the admin console's fmtBytes so the tools and
// the web UI agree.
func HumanBytes(n int64) string {
	if n < 0 {
		return "-"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
