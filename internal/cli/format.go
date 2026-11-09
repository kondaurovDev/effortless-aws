package cli

import "fmt"

// formatBytes prints a size the way the deploy output always has: 512B,
// 1.5KB, 2.00MB.
func formatBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	kb := float64(n) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.1fKB", kb)
	}
	return fmt.Sprintf("%.2fMB", kb/1024)
}
