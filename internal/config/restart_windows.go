//go:build windows

package config

// execReplace reports unsupported on Windows (no native execve), letting
// ReexecMuse use the flat single-layer supervisor loop instead of chaining.
func execReplace(_ string, _ []string) (int, bool) {
	return 0, false
}
