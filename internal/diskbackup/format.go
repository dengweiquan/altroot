package diskbackup

import "fmt"

// Human renders a byte count the way cmd/altroot's backup reports
// always did: GiB with one decimal above 1 GiB, whole MiB below.
// It differs from internal/run's HumanBytes (IEC KiB/MiB/GiB
// suffixes); the backup output format is preserved verbatim.
func Human(b uint64) string {
	const g = 1 << 30
	if b >= g {
		return fmt.Sprintf("%.1fG", float64(b)/float64(g))
	}
	return fmt.Sprintf("%dM", b>>20)
}
