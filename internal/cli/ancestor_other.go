//go:build !linux

package cli

func findAncestorPID(...string) int { return 0 }
