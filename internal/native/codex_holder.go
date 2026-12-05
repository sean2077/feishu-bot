package native

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

// CheckCodexRelease reads the existing local control socket. It never starts
// a daemon, subscribes to a thread, or changes its queue. A missing default
// daemon is accepted only as part of the operator's explicit local handoff.
func CheckCodexRelease(ctx context.Context, profile, thread string) error {
	path := filepath.Join(profile, "app-server-control", "app-server-control.sock")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return errors.New("cannot inspect the Codex control socket")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	conn, _, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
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
