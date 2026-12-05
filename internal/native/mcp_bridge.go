package native

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	mcpBridgeBodyLimit   = 4 << 20
	mcpBridgeConcurrency = 16
)

// mcpBridge exposes a per-worker loopback Streamable HTTP MCP endpoint that
// delegates JSON-RPC tool calls to the gateway's existing worker.mcp handler.
// The random bearer token is passed only over private stdio RPC parameters and
// never enters the child process environment.
type mcpBridge struct {
	url, token string
	server     *http.Server
	cancel     context.CancelFunc
}

func startMCPBridge(ctx context.Context, handle func(context.Context, args) args) (*mcpBridge, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	rawToken := make([]byte, 32)
	if _, err = rand.Read(rawToken); err != nil {
		_ = listener.Close()
		return nil, err
	}
	bridgeCtx, cancel := context.WithCancel(ctx)
	bridge := &mcpBridge{
		url:    "http://" + listener.Addr().String() + "/mcp",
		token:  hex.EncodeToString(rawToken),
		cancel: cancel,
	}
	var active atomic.Int32
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return bridgeCtx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/mcp" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			supplied := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(supplied), []byte(bridge.token)) != 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.Method {
			case http.MethodDelete:
				w.WriteHeader(http.StatusNoContent)
				return
			case http.MethodGet:
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			case http.MethodPost:
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if active.Add(1) > mcpBridgeConcurrency {
				active.Add(-1)
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			defer active.Add(-1)
			r.Body = http.MaxBytesReader(w, r.Body, mcpBridgeBodyLimit)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				var limit *http.MaxBytesError
				if errors.As(err, &limit) {
					w.WriteHeader(http.StatusRequestEntityTooLarge)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
				return
			}
			var msg args
			if err := json.Unmarshal(body, &msg); err != nil || msg == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// JSON-RPC notifications (such as notifications/initialized) carry no id.
			if _, hasID := msg["id"]; !hasID || msg["id"] == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			reply := handle(r.Context(), msg)
			if reply == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			if _, ok := reply["jsonrpc"]; !ok {
				reply["jsonrpc"] = "2.0"
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(reply)
		}),
	}
	bridge.server = server
	go func() { _ = server.Serve(listener) }()
	return bridge, nil
}

func (b *mcpBridge) close() {
	if b == nil {
		return
	}
	b.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.server.Shutdown(ctx)
}

// isGatewayMCPTool matches the exact built-in tools served by the gateway's
// own loopback MCP server. Just like Claude Code's --allowedTools mcp__gateway__*,
// these tools enforce their own chat/author/workspace scope and maintainer
// approval cards inside the gateway, so native CLIs do not need a redundant
// outer permission prompt for them.
func isGatewayMCPTool(name string, hasActions bool) bool {
	switch name {
	case "read_chat_history", "fetch_attachment", "send_file", "mention_bot":
		return true
	case "project_action":
		return hasActions
	default:
		return false
	}
}
