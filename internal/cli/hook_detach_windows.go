//go:build windows

package cli

import (
	"os/exec"
	"syscall"
)

const (
	winCreateNewProcessGroup = 0x00000200
	winDetachedProcess       = 0x00000008
)

func detachHookCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNewProcessGroup | winDetachedProcess,
	}
}
