//go:build linux

package cli

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// findAncestorPID walks parent PIDs via /proc to locate the closest ancestor
// whose comm matches one of names. Used as a best-effort fallback on Linux
// when an agy tool call does not export a PID env var or Pane Registry entry.
func findAncestorPID(names ...string) int {
	want := map[string]bool{}
	for _, n := range names {
		want[strings.ToLower(strings.TrimSpace(n))] = true
	}
	pid := os.Getppid()
	for depth := 0; depth < 10 && pid > 1; depth++ {
		comm, ppid, ok := readProcStat(pid)
		if !ok {
			return 0
		}
		if want[strings.ToLower(comm)] {
			return pid
		}
		if ppid == pid {
			return 0
		}
		pid = ppid
	}
	return 0
}

func readProcStat(pid int) (comm string, ppid int, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	text := string(data)
	start := strings.IndexByte(text, '(')
	end := strings.LastIndexByte(text, ')')
	if start < 0 || end <= start {
		return "", 0, false
	}
	comm = text[start+1 : end]
	fields := strings.Fields(text[end+1:])
	if len(fields) < 2 {
		return "", 0, false
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil || parent < 0 {
		return "", 0, false
	}
	return comm, parent, true
}
