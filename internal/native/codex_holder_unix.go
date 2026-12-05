//go:build !windows

package native

import (
	"context"
	"errors"
	"os"
	"syscall"

	"github.com/sean2077/feishu-bot/internal/core"
)

func isSocketUnavailableErr(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist)
}

func checkCodexPlatformDaemon(context.Context, core.Config, string, string) error {
	return nil
}
