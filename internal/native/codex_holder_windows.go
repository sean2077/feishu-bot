//go:build windows

package native

import (
	"context"
	"errors"
	"os"
	"syscall"

	"github.com/sean2077/feishu-bot/internal/core"
)

const wsaeConnRefused syscall.Errno = 10061

func isSocketUnavailableErr(err error) bool {
	return errors.Is(err, wsaeConnRefused) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist)
}

func checkCodexPlatformDaemon(ctx context.Context, c core.Config, profile, thread string) error {
	status, socketPath, err := probeCodexDaemonStatus(ctx, c, profile)
	if err != nil {
		return err
	}
	if status != "running" {
		return nil
	}
	if socketPath != "" {
		if _, statErr := os.Lstat(socketPath); statErr == nil {
			return checkCodexControlSocket(ctx, socketPath, thread)
		}
	}
	return errors.New("本机 Codex daemon 仍在运行且无法核实线程卸载状态；请先停止原线程或本机 daemon 后再交接")
}
