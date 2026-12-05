//go:build darwin

package cli

import (
	"bytes"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// findAncestorPID walks parent PIDs via kern.proc.pid sysctl on macOS to locate
// the closest ancestor whose process name matches one of names.
func findAncestorPID(names ...string) int {
	want := map[string]bool{}
	for _, n := range names {
		want[strings.ToLower(strings.TrimSpace(n))] = true
	}
	pid := os.Getppid()
	for depth := 0; depth < 10 && pid > 1; depth++ {
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil || int(kp.Proc.P_pid) != pid {
			return 0
		}
		raw := kp.Proc.P_comm[:]
		comm := make([]byte, 0, len(raw))
		for _, ch := range raw {
			if ch == 0 {
				break
			}
			comm = append(comm, byte(ch))
		}
		name := strings.ToLower(string(bytes.TrimSpace(comm)))
		if want[name] {
			return pid
		}
		ppid := int(kp.Eproc.Ppid)
		if ppid <= 1 || ppid == pid {
			return 0
		}
		pid = ppid
	}
	return 0
}
