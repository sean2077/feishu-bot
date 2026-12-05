package native

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

// CheckCodexRelease inspects the local Codex daemon without starting one,
// subscribing to a thread, or mutating any queue.
func CheckCodexRelease(ctx context.Context, profile, thread string) error {
	return CheckCodexReleaseForConfig(ctx, core.Config{}, profile, thread)
}

// CheckCodexReleaseForConfig checks both the control socket path and, on
// platforms where the daemon may not use the Unix socket path (such as Windows),
// queries the read-only `codex app-server daemon version` status.
func CheckCodexReleaseForConfig(ctx context.Context, c core.Config, profile, thread string) error {
	path := filepath.Join(profile, "app-server-control", "app-server-control.sock")
	if _, err := os.Lstat(path); err == nil {
		return checkCodexControlSocket(ctx, path, thread)
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot inspect the Codex control socket")
	}
	return checkCodexPlatformDaemon(ctx, c, profile, thread)
}

func checkCodexControlSocket(ctx context.Context, path, thread string) error {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	conn, _, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if isSocketUnavailableErr(err) {
		return nil
	}
	if err != nil {
		return errors.New("cannot confirm local Codex daemon ownership")
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetReadLimit(2 << 20)
	_ = conn.SetReadDeadline(deadline)
	_ = conn.SetWriteDeadline(deadline)
	return checkCodexLoaded(thread, conn.WriteJSON, conn.ReadJSON)
}

func probeCodexDaemonStatus(ctx context.Context, c core.Config, profile string) (status, socketPath string, err error) {
	binary, err := HarnessExecutable(c, "codex")
	if err != nil {
		return "", "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", nil
	}
	env := HarnessEnvironment(c, core.Workspace{Home: home, NativeConfig: "inherit", ConfigDir: profile}, core.Project{}, "codex")
	out, err := process.CheckCommand(ctx, env, binary, "app-server", "daemon", "version")
	if err != nil || strings.TrimSpace(out) == "" {
		return "", "", nil
	}
	var info struct {
		Status     string `json:"status"`
		SocketPath string `json:"socketPath"`
	}
	if json.Unmarshal([]byte(out), &info) != nil {
		return "", "", nil
	}
	return strings.ToLower(strings.TrimSpace(info.Status)), strings.TrimSpace(info.SocketPath), nil
}

func checkCodexLoaded(thread string, write func(any) error, read func(any) error) error {
	id := 0
	request := func(method string, params any) (json.RawMessage, error) {
		id++
		if err := write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			return nil, err
		}
		for {
			var reply struct {
				ID     int
				Result json.RawMessage
				Error  json.RawMessage
			}
			if err := read(&reply); err != nil {
				return nil, err
			}
			if reply.ID != id {
				continue
			}
			if len(reply.Error) != 0 || len(reply.Result) == 0 {
				return nil, errors.New("local Codex daemon could not confirm the loaded thread list")
			}
			return reply.Result, nil
		}
	}
	if _, err := request("initialize", map[string]any{"clientInfo": map[string]string{"name": "feishu_bot", "version": "1"}}); err != nil {
		return err
	}
	if err := write(map[string]string{"method": "initialized"}); err != nil {
		return err
	}
	cursor := ""
	for {
		params := map[string]any{"limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		result, err := request("thread/loaded/list", params)
		if err != nil {
			return err
		}
		var page struct {
			Data       []string
			NextCursor string
		}
		if json.Unmarshal(result, &page) != nil || page.Data == nil {
			return errors.New("unrecognized Codex loaded thread response")
		}
		if slices.Contains(page.Data, thread) {
			return errors.New("本机 Codex daemon 仍持有该线程。请结束原任务并等线程卸载后再交接")
		}
		if page.NextCursor == "" {
			return nil
		}
		if page.NextCursor == cursor {
			return errors.New("Codex daemon did not advance its thread list")
		}
		cursor = page.NextCursor
	}
}
