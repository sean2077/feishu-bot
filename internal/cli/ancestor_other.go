//go:build !linux && !darwin && !windows

package cli

func findAncestorPID(...string) int { return 0 }
