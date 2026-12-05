//go:build windows

package cli

import (
	"os"
	"strings"
	"syscall"
	"unsafe"
)

var (
	cliKernel32 = syscall.NewLazyDLL("kernel32.dll")
	procSnap    = cliKernel32.NewProc("CreateToolhelp32Snapshot")
	procFirstW  = cliKernel32.NewProc("Process32FirstW")
	procNextW   = cliKernel32.NewProc("Process32NextW")
	procCloseH  = cliKernel32.NewProc("CloseHandle")
)

const th32csSnapProcess = 0x00000002

type winProcessEntry32 struct {
	Size            uint32
	Usage           uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	Threads         uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

// findAncestorPID walks parent PIDs via Toolhelp32 on Windows to locate the
// closest ancestor whose executable name (with or without .exe) matches one of
// names.
func findAncestorPID(names ...string) int {
	want := map[string]bool{}
	for _, n := range names {
		low := strings.ToLower(strings.TrimSpace(n))
		if low != "" {
			want[low] = true
			want[strings.TrimSuffix(low, ".exe")] = true
		}
	}
	snap, _, _ := procSnap.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return 0
	}
	defer procCloseH.Call(snap)
	type procInfo struct {
		ppid int
		name string
	}
	procs := make(map[int]procInfo, 256)
	var entry winProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	r, _, _ := procFirstW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	for r != 0 {
		exe := strings.ToLower(syscall.UTF16ToString(entry.ExeFile[:]))
		procs[int(entry.ProcessID)] = procInfo{
			ppid: int(entry.ParentProcessID),
			name: exe,
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		r, _, _ = procNextW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	}
	pid := os.Getppid()
	for depth := 0; depth < 10 && pid > 0; depth++ {
		info, ok := procs[pid]
		if !ok {
			return 0
		}
		if want[info.name] || want[strings.TrimSuffix(info.name, ".exe")] {
			return pid
		}
		if info.ppid <= 0 || info.ppid == pid {
			return 0
		}
		pid = info.ppid
	}
	return 0
}
