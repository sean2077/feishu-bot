package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

// fakeFullHarness exercises the complete Codex app-server and Antigravity ACP
// feature surface over real pipes and loopback HTTP MCP.
func fakeFullHarness(mode, scenario string) int {
	agy := mode == "acp"
	out := json.NewEncoder(os.Stdout)
	send := func(f args) {
		if agy {
			f["jsonrpc"] = "2.0"
		}
		_ = out.Encode(f)
	}
	var mcpURL, mcpAuth string
	callMCP := func(payload args) (int, args) {
		b, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, mcpURL, bytes.NewReader(b))
		if err != nil {
			return 0, nil
		}
		req.Header.Set("Content-Type", "application/json")
		if mcpAuth != "" {
			req.Header.Set("Authorization", mcpAuth)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		var decoded args
		body, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(body, &decoded)
		return resp.StatusCode, decoded
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 4096), 16<<20)
	var promptID any
	turnNo := 0
	var renamedTo string
	model := "base"
	if scenario == "codex-custom-provider" {
		model = "custom-base"
	}
	modelConfig := func() args {
		return args{"id": "model", "category": "model", "currentValue": model, "options": []args{{"value": "base"}, {"value": "alternate"}}}
	}

	for sc.Scan() {
		var f args
		if json.Unmarshal(sc.Bytes(), &f) != nil {
			return 2
		}
		id, p := f["id"], object(f["params"])
		ok := func(result args) { send(args{"id": id, "result": result}) }
		switch f["method"] {
		case "initialize":
			if agy {
				ok(args{
					"protocolVersion": 1,
					"agentCapabilities": args{
						"loadSession":        true,
						"promptCapabilities": args{"image": true, "embeddedContext": true},
						"_meta":              args{"antigravity": args{"systemPrompt": args{"append": true}}},
					},
				})
			} else {
				ok(args{"protocolVersion": 1})
			}
		case "initialized":
		case "model/list":
			provider := text(p["modelProvider"])
			if scenario == "codex-custom-provider" && provider == "custom" {
				ok(args{"data": []args{{"id": "p1", "model": "custom-base"}, {"id": "p2", "model": "custom-alt"}}})
				continue
			}
			ok(args{"data": []args{{"id": "p1", "model": "base"}, {"id": "p2", "model": "alternate"}}})
		case "thread/start", "thread/resume":
			if cfg := object(p["config"]); cfg != nil {
				if gw := object(object(cfg["mcp_servers"])["gateway"]); gw != nil {
					mcpURL = text(gw["url"])
					mcpAuth = text(object(gw["http_headers"])["Authorization"])
				}
			}
			provider := "default"
			if scenario == "codex-custom-provider" {
				provider = "custom"
			}
			if m := text(p["model"]); m != "" {
				model = m
			}
			ok(args{
				"thread":            args{"id": fixtureSessionID},
				"model":             model,
				"modelProvider":     provider,
				"approvalPolicy":    "on-request",
				"approvalsReviewer": "user",
				"sandbox":           args{"type": "workspaceWrite", "writableRoots": []any{}, "networkAccess": false},
			})
		case "thread/name/set":
			renamedTo = text(p["name"])
			ok(args{})
		case "thread/compact/start":
			ok(args{})
			send(args{"method": "thread/compacted", "params": args{"threadId": fixtureSessionID, "turnId": "compact-1"}})
		case "turn/start":
			turnNo++
			turnID := "turn-" + string(rune('0'+turnNo))
			items := array(p["input"])
			prompt := text(object(items[0])["text"])
			if scenario == "codex-custom-provider" {
				if text(p["model"]) != "custom-alt" {
					return 41
				}
				ok(args{"turn": args{"id": turnID}})
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "m1", "type": "agentMessage", "text": "used:" + text(p["model"])}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": turnID, "status": "completed"}}})
				continue
			}
			ok(args{"turn": args{"id": turnID}})
			switch {
			case strings.Contains(prompt, "trigger-mcp"):
				// First simulate Codex's mcpServer/elicitation/request for built-in gateway tool:
				// it must be auto-accepted before tools/call runs.
				send(args{
					"id":     52,
					"method": "mcpServer/elicitation/request",
					"params": args{
						"threadId":   fixtureSessionID,
						"turnId":     turnID,
						"serverName": "gateway",
						"mode":       "form",
						"_meta":      args{"codex_approval_kind": "mcp_tool_call", "tool_name": "read_chat_history"},
						"message":    "Allow gateway read_chat_history?",
					},
				})
			case strings.Contains(prompt, "trigger-third-party-mcp"):
				send(args{
					"id":     53,
					"method": "mcpServer/elicitation/request",
					"params": args{
						"threadId":   fixtureSessionID,
						"turnId":     turnID,
						"serverName": "github",
						"mode":       "form",
						"_meta":      args{"codex_approval_kind": "mcp_tool_call", "tool_name": "create_issue"},
						"message":    "Allow github create_issue?",
					},
				})
			case strings.Contains(prompt, "trigger-attachments"):
				kinds := make([]string, 0, len(items))
				for _, raw := range items {
					kinds = append(kinds, text(object(raw)["type"]))
				}
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "m1", "type": "agentMessage", "text": strings.Join(kinds, ",")}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": turnID, "status": "completed"}}})
			case strings.Contains(prompt, "trigger-large-files"):
				changes := make([]args, 40)
				for i := range changes {
					changes[i] = args{"path": "/workspace/file-" + string(rune('a'+(i%26))) + ".go"}
				}
				send(args{"method": "item/started", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "fc1", "type": "fileChange", "changes": changes}}})
				send(args{"id": 50, "method": "item/fileChange/requestApproval", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "itemId": "fc1"}})
			case strings.Contains(prompt, "trigger-question"):
				send(args{"id": 51, "method": "item/tool/requestUserInput", "params": args{
					"threadId": fixtureSessionID, "turnId": turnID, "itemId": "q1", "isBlocking": true,
					"questions": []args{{"id": "env", "header": "Target", "question": "Which env?", "options": []args{{"label": "staging", "description": "Staging"}, {"label": "prod", "description": "Prod"}}}},
				}})
			case strings.Contains(prompt, "trigger-steer"):
				send(args{"method": "item/reasoning/summaryTextDelta", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "itemId": "r1", "delta": "thinking step"}})
				send(args{"method": "item/agentMessage/delta", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "itemId": "m1", "delta": "first part"}})
				// Wait for turn/steer before completing.
			default:
				send(args{"method": "item/reasoning/summaryTextDelta", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "itemId": "r1", "delta": "plan"}})
				send(args{"method": "item/agentMessage/delta", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "itemId": "m1", "delta": "seg1"}})
				send(args{"method": "item/started", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "t1", "type": "commandExecution", "command": "ls"}}})
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "t1", "type": "commandExecution"}}})
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "m2", "type": "agentMessage", "text": "seg2 " + renamedTo}}})
				send(args{"method": "thread/tokenUsage/updated", "params": args{
					"threadId": fixtureSessionID, "turnId": turnID,
					"tokenUsage": args{
						"modelContextWindow": 256000,
						"last":               args{"inputTokens": 120, "cachedInputTokens": 30, "cacheWriteInputTokens": 5, "outputTokens": 40, "reasoningOutputTokens": 12, "totalTokens": 160},
						"total":              args{"inputTokens": 120, "cachedInputTokens": 30, "outputTokens": 40, "reasoningOutputTokens": 12, "totalTokens": 160},
					},
				}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": turnID, "status": "completed"}}})
			}
		case "turn/steer":
			turnID := text(p["expectedTurnId"])
			steerText := text(object(array(p["input"])[0])["text"])
			ok(args{"turnId": turnID})
			send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": turnID, "item": args{"id": "m2", "type": "agentMessage", "text": "steered:" + steerText}}})
			send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": turnID, "status": "completed"}}})
		case "session/new", "session/load":
			for _, raw := range array(p["mcpServers"]) {
				srv := object(raw)
				if text(srv["name"]) == "gateway" {
					mcpURL = text(srv["url"])
					for _, rawH := range array(srv["headers"]) {
						h := object(rawH)
						if strings.EqualFold(text(h["name"]), "Authorization") {
							mcpAuth = text(h["value"])
						}
					}
				}
			}
			// Verify systemPrompt.append was provided via _meta.
			if text(object(object(object(p["_meta"])["antigravity"])["systemPrompt"])["append"]) == "" {
				return 42
			}
			if f["method"] == "session/load" {
				// Simulate ACP load sending config_option_update notification + empty result {}.
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{
					"sessionUpdate": "config_option_update",
					"configOptions": []args{modelConfig(), {"id": "mode", "currentValue": "default"}},
				}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{
					"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "replayed-must-be-ignored"},
				}}})
				ok(args{})
			} else {
				ok(args{"sessionId": fixtureSessionID, "configOptions": []args{modelConfig(), {"id": "mode", "currentValue": "default"}}, "modes": args{"currentModeId": "default"}})
			}
		case "session/set_config_option":
			if p["configId"] == "model" {
				model = text(p["value"])
			}
			ok(args{"configOptions": []args{modelConfig(), {"id": "mode", "currentValue": "default"}}})
		case "session/prompt":
			promptID = id
			blocks := array(p["prompt"])
			firstText := text(object(blocks[0])["text"])
			// System instructions must NOT be duplicated in user prompt when systemPrompt.append was advertised.
			if strings.Contains(firstText, "You participate in one authorized Feishu conversation") {
				return 43
			}
			switch {
			case strings.HasPrefix(firstText, "/compact"):
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "compacted ok"}}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn"}})
			case strings.Contains(firstText, "trigger-mcp"):
				// Simulate agy requesting permission for built-in gateway MCP tool;
				// it must be auto-allowed before tools/call runs.
				send(args{"id": 61, "method": "session/request_permission", "params": args{
					"sessionId": fixtureSessionID,
					"toolCall":  args{"toolCallId": "tc-gw", "name": "mcp_gateway_read_chat_history", "title": "Run mcp_gateway_read_chat_history"},
					"options":   []args{{"kind": "allow_once", "optionId": "allow"}, {"kind": "reject_once", "optionId": "deny"}},
				}})
			case strings.Contains(firstText, "trigger-empty-title"):
				send(args{"id": 60, "method": "session/request_permission", "params": args{
					"sessionId": fixtureSessionID,
					"toolCall":  args{"toolCallId": "tc-empty", "kind": "edit"},
					"options":   []args{{"kind": "allow_once", "optionId": "yes"}, {"kind": "reject_once", "optionId": "no"}},
				}})
			case strings.Contains(firstText, "trigger-image"):
				hasImg := false
				for _, raw := range blocks {
					b := object(raw)
					if b["type"] == "image" && b["mimeType"] == "image/png" && text(b["data"]) != "" {
						hasImg = true
					}
				}
				if !hasImg {
					return 45
				}
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "got-image"}}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn"}})
			default:
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_thought_chunk", "content": args{"type": "text", "text": "deep thought"}}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "before tool"}}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "tool_call", "toolCallId": "tc1", "title": "Read file"}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "tool_call_update", "toolCallId": "tc1", "status": "completed"}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "after tool"}}}})
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "usage_update", "used": 2048, "size": 1048576}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn", "usage": args{"inputTokens": 50, "outputTokens": 25}}})
			}
		case nil:
			if id == float64(50) {
				decision := text(object(f["result"])["decision"])
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": "turn-" + string(rune('0'+turnNo)), "item": args{"id": "m1", "type": "agentMessage", "text": "large:" + decision}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": "turn-" + string(rune('0'+turnNo)), "status": "completed"}}})
			} else if id == float64(51) {
				ans := object(object(object(f["result"])["answers"])["env"])
				vals := array(ans["answers"])
				val := ""
				if len(vals) > 0 {
					val = text(vals[0])
				}
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": "turn-" + string(rune('0'+turnNo)), "item": args{"id": "m1", "type": "agentMessage", "text": "answered:" + val}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": "turn-" + string(rune('0'+turnNo)), "status": "completed"}}})
			} else if id == float64(52) {
				if text(object(f["result"])["action"]) != "accept" {
					return 34
				}
				if code, _ := callMCP(args{"jsonrpc": "2.0", "method": "notifications/initialized"}); code != http.StatusAccepted {
					return 31
				}
				code, listResp := callMCP(args{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": args{}})
				if code != http.StatusOK || len(array(object(listResp["result"])["tools"])) == 0 {
					return 32
				}
				code, callResp := callMCP(args{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": args{"name": "read_chat_history", "arguments": args{"limit": 5}}})
				if code != http.StatusOK {
					return 33
				}
				content := text(object(array(object(callResp["result"])["content"])[0])["text"])
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": "turn-" + string(rune('0'+turnNo)), "item": args{"id": "m1", "type": "agentMessage", "text": "mcp:" + content}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": "turn-" + string(rune('0'+turnNo)), "status": "completed"}}})
			} else if id == float64(53) {
				action := text(object(f["result"])["action"])
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": "turn-" + string(rune('0'+turnNo)), "item": args{"id": "m1", "type": "agentMessage", "text": "third-party-mcp:" + action}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": "turn-" + string(rune('0'+turnNo)), "status": "completed"}}})
			} else if id == float64(60) {
				opt := text(object(object(f["result"])["outcome"])["optionId"])
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "empty-title:" + opt}}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn"}})
			} else if id == float64(61) {
				if text(object(object(f["result"])["outcome"])["optionId"]) != "allow" {
					return 46
				}
				code, callResp := callMCP(args{"jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": args{"name": "read_chat_history", "arguments": args{"limit": 3}}})
				if code != http.StatusOK {
					return 44
				}
				content := text(object(array(object(callResp["result"])["content"])[0])["text"])
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "agy-mcp:" + content}}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn"}})
			}
		case "turn/interrupt", "session/cancel":
			return 0
		}
	}
	return 0
}

func TestMCPBridgeAuthAndProtocol(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := startMCPBridge(ctx, func(_ context.Context, m args) args {
		return rpcResult(m["id"], args{"ok": true, "method": m["method"]})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.close()

	client := &http.Client{Timeout: 5 * time.Second}
	// Wrong token rejected.
	req, _ := http.NewRequest(http.MethodPost, bridge.url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer wrong")
	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token = %v %v", resp, err)
	}
	resp.Body.Close()

	// Notification (no id) -> 202 Accepted.
	req, _ = http.NewRequest(http.MethodPost, bridge.url, strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Authorization", "Bearer "+bridge.token)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification = %v %v", resp, err)
	}
	resp.Body.Close()

	// Normal JSON-RPC call -> 200 OK with jsonrpc 2.0.
	req, _ = http.NewRequest(http.MethodPost, bridge.url, strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer "+bridge.token)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("ping = %v %v", resp, err)
	}
	var out args
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out["jsonrpc"] != "2.0" || object(out["result"])["ok"] != true {
		t.Fatalf("ping body = %+v %v", out, err)
	}
	resp.Body.Close()
}

func TestCodexFullFeatures(t *testing.T) {
	f := newFixture(t)
	f.session.Harness = "codex"
	f.config.Runtime.CodexExecutable = f.config.Runtime.ClaudeExecutable
	f.config.Projects[0].Env = map[string]string{"FAKE_HARNESS_SCENARIO": "full"}

	w, err := NewHarnessWorker(context.Background(), f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(ev core.WorkerEvent) { f.events <- ev })
	if err != nil {
		t.Fatal(err)
	}
	f.worker = w
	defer func() {
		_ = w.Stop(context.Background())
		_ = w.(core.WorkerEvents).WaitEvents(context.Background())
	}()

	ready := f.event("ready")
	if ready.CCID != fixtureSessionID || ready.Model != "base" {
		t.Fatalf("ready = %+v", ready)
	}

	// 1. Native Rename via thread/name/set
	if err := w.Rename(context.Background(), "Renamed Thread"); err != nil {
		t.Fatalf("Rename failed: %v", err)
	}

	// 2. Reasoning + tool_start/tool_end + multi-segment text + usage + idle reclaimable (Background == 0)
	d1 := f.send("normal turn")
	think := f.event("thinking")
	if think.Text != "plan" || think.TurnID != d1.UUID {
		t.Fatalf("thinking = %+v", think)
	}
	res := f.event("result")
	if !res.Success || !strings.Contains(res.Text, "seg1") || !strings.Contains(res.Text, "seg2 Renamed Thread") {
		t.Fatalf("multi-segment result = %+v", res)
	}
	if res.Usage == nil || res.Usage["input_tokens"] != int64(90) || res.Usage["output_tokens"] != int64(40) || res.Usage["cache_read_input_tokens"] != int64(30) {
		t.Fatalf("usage = %+v", res.Usage)
	}
	if res.Context == nil || res.Context["windowTokens"] != int64(256000) || res.Context["inputTokens"] != int64(120) {
		t.Fatalf("context = %+v", res.Context)
	}
	// Model switch MUST succeed immediately after tool activity (regression for P0 background latch bug).
	if err := w.(core.NativeModelSelector).SelectNativeModel(context.Background(), "alternate"); err != nil {
		t.Fatalf("SelectNativeModel after tool call failed: %v", err)
	}

	// 3. Gateway MCP loopback round-trip (read_chat_history)
	f.send("trigger-mcp")
	mcpReq := f.event("request")
	if mcpReq.Kind != "history" {
		t.Fatalf("mcp request = %+v", mcpReq)
	}
	if err := w.Respond(context.Background(), mcpReq.ID, args{"messages": []string{"hello"}}); err != nil {
		t.Fatalf("mcp respond = %v", err)
	}
	res = f.event("result")
	if !res.Success || !strings.Contains(res.Text, `"hello"`) {
		t.Fatalf("mcp result = %+v", res)
	}

	// 3b. Third-party Codex MCP elicitation still requires maintainer approval card.
	f.send("trigger-third-party-mcp")
	thirdReq := f.event("request")
	if thirdReq.Kind != "permission" || thirdReq.Name != "Codex MCP · github/create_issue" {
		t.Fatalf("third-party mcp request = %+v", thirdReq)
	}
	if err := w.Respond(context.Background(), thirdReq.ID, args{"approved": true}); err != nil {
		t.Fatalf("third-party mcp respond = %v", err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "third-party-mcp:accept" {
		t.Fatalf("third-party mcp result = %+v", res)
	}

	// 4. Multimodal attachments (localImage + localAudio)
	imgPath := filepath.Join(t.TempDir(), "photo.png")
	audPath := filepath.Join(t.TempDir(), "clip.mp3")
	_ = os.WriteFile(imgPath, []byte("png"), 0600)
	_ = os.WriteFile(audPath, []byte("mp3"), 0600)
	attDelivery := core.Delivery{
		UUID: core.NewID(),
		Message: core.Message{
			ID: "att1", Text: "trigger-attachments", SenderID: "owner",
		},
		Attachments: []core.Attachment{{Path: imgPath, Name: "photo.png"}, {Path: audPath, Name: "clip.mp3"}},
	}
	if err := w.Send(context.Background(), attDelivery); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "text,localImage,localAudio" {
		t.Fatalf("attachments result = %+v", res)
	}

	// 5. Large (>32 files) approval is truncated cleanly instead of silently declined
	f.send("trigger-large-files")
	permReq := f.event("request")
	if permReq.Kind != "permission" {
		t.Fatalf("large file approval not shown: %+v", permReq)
	}
	op := object(permReq.Input["operation"])
	if op["truncated"] != true || op["totalFiles"] != 40 {
		t.Fatalf("large file truncation detail = %+v", op)
	}
	if err := w.Respond(context.Background(), permReq.ID, args{"approved": true}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "large:accept" {
		t.Fatalf("large file result = %+v", res)
	}

	// 6. Interactive question (item/tool/requestUserInput -> Kind: question)
	f.send("trigger-question")
	qReq := f.event("request")
	if qReq.Kind != "question" || qReq.Name != "AskUserQuestion" {
		t.Fatalf("question request = %+v", qReq)
	}
	if err := w.Respond(context.Background(), qReq.ID, args{"approved": true, "answers": map[string]string{"Which env?": "staging"}}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "answered:staging" {
		t.Fatalf("question result = %+v", res)
	}

	// 7. Mid-turn steering via turn/steer
	dBase := f.send("trigger-steer")
	_ = f.event("text")
	steerUUID := core.NewID()
	if err := w.Send(context.Background(), core.Delivery{
		UUID:         steerUUID,
		SupplementTo: dBase.UUID,
		Message:      core.Message{ID: "steer-msg", Text: "extra guidance", SenderID: "owner"},
	}); err != nil {
		t.Fatalf("steer Send failed: %v", err)
	}
	res = f.event("result")
	if !res.Success || !slices.Contains(res.UUIDs, dBase.UUID) || !slices.Contains(res.UUIDs, steerUUID) || !strings.Contains(res.Text, "extra guidance") {
		t.Fatalf("steer result = %+v", res)
	}

	// 8. Manual compact via thread/compact/start
	compactUUID := core.NewID()
	if err := w.Send(context.Background(), core.Delivery{
		UUID:    compactUUID,
		Command: &core.Command{Name: "compact"},
		Message: core.Message{ID: "cmp1", Text: "/compact", SenderID: "owner"},
	}); err != nil {
		t.Fatalf("compact Send failed: %v", err)
	}
	res = f.event("result")
	if !res.Success || res.Compact != "manual" || res.UUID != compactUUID {
		t.Fatalf("compact result = %+v", res)
	}
}

func TestCodexNonDefaultProviderResumeAndInheritPolicy(t *testing.T) {
	// Inherit mode allows user's ~/.codex/config.toml networkAccess & extra writableRoots,
	// while still blocking dangerFullAccess / externalSandbox.
	cwd := t.TempDir()
	otherDir := t.TempDir()
	if !codexWorkspacePolicy(args{"approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": args{"type": "workspaceWrite", "networkAccess": true, "writableRoots": []any{otherDir}}}, cwd, false, "on-request", "user") {
		t.Fatal("inherit mode rejected user's workspaceWrite networkAccess/writableRoots")
	}
	if codexWorkspacePolicy(args{"approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": args{"type": "dangerFullAccess"}}, cwd, false, "on-request", "user") {
		t.Fatal("inherit mode accepted dangerFullAccess")
	}
	if !codexWorkspacePolicy(args{"approvalPolicy": "on-request", "approvalsReviewer": "auto_review", "sandbox": args{"type": "workspaceWrite", "writableRoots": []any{}}}, cwd, true, "on-request", "auto_review") {
		t.Fatal("auto permissionMode rejected auto_review")
	}
	if !codexWorkspacePolicy(args{"approvalPolicy": "never", "approvalsReviewer": "user", "sandbox": args{"type": "workspaceWrite", "writableRoots": []any{}}}, cwd, false, "never", "user") {
		t.Fatal("bypassPermissions rejected approvalPolicy=never")
	}

	// Non-default provider model restore on thread/resume.
	f := newFixture(t)
	f.session.Harness = "codex"
	f.session.CCID = fixtureSessionID
	f.session.HarnessModel = "custom-alt"
	f.config.Runtime.CodexExecutable = f.config.Runtime.ClaudeExecutable
	f.config.Projects[0].Env = map[string]string{"FAKE_HARNESS_SCENARIO": "codex-custom-provider"}
	w, err := NewHarnessWorker(context.Background(), f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(ev core.WorkerEvent) { f.events <- ev })
	if err != nil {
		t.Fatalf("custom provider resume failed: %v", err)
	}
	f.worker = w
	defer func() {
		_ = w.Stop(context.Background())
		_ = w.(core.WorkerEvents).WaitEvents(context.Background())
	}()
	ready := f.event("ready")
	if ready.Model != "custom-alt" {
		t.Fatalf("ready model = %q", ready.Model)
	}
	f.send("hello custom")
	res := f.event("result")
	if !res.Success || res.Text != "used:custom-alt" {
		t.Fatalf("custom provider turn = %+v", res)
	}
}

func TestAgyFullFeatures(t *testing.T) {
	f := newFixture(t)
	f.session.Harness = "agy"
	f.session.CCID = fixtureSessionID // exercises session/load empty result + config_option_update notification!
	f.config.Runtime.AgyExecutable = f.config.Runtime.ClaudeExecutable
	f.config.Projects[0].Env = map[string]string{"FAKE_HARNESS_SCENARIO": "full"}

	w, err := NewHarnessWorker(context.Background(), f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(ev core.WorkerEvent) { f.events <- ev })
	if err != nil {
		t.Fatalf("agy empty session/load failed: %v", err)
	}
	f.worker = w
	defer func() {
		_ = w.Stop(context.Background())
		_ = w.(core.WorkerEvents).WaitEvents(context.Background())
	}()

	ready := f.event("ready")
	if ready.CCID != fixtureSessionID || ready.Model != "base" {
		t.Fatalf("ready = %+v", ready)
	}

	// 1. Thought chunk + tool-separated text segments (not glued) + usage + context + idle Background==0
	d1 := f.send("ordinary agy")
	think := f.event("thinking")
	if think.Text != "deep thought" || think.TurnID != d1.UUID {
		t.Fatalf("agy thinking = %+v", think)
	}
	res := f.event("result")
	if !res.Success || res.Text != "before tool\n\nafter tool" {
		t.Fatalf("agy segmented text = %+v", res)
	}
	if res.Usage == nil || res.Usage["input_tokens"] != int64(50) || res.Usage["output_tokens"] != int64(25) {
		t.Fatalf("agy usage = %+v", res.Usage)
	}
	if res.Context == nil || res.Context["windowTokens"] != int64(1048576) || res.Context["inputTokens"] != int64(2048) {
		t.Fatalf("agy context = %+v", res.Context)
	}
	// Verify /model works after tool call.
	if err := w.(core.NativeModelSelector).SelectNativeModel(context.Background(), "alternate"); err != nil {
		t.Fatalf("agy SelectNativeModel after tool call failed: %v", err)
	}

	// 2. Gateway MCP loopback round-trip
	f.send("trigger-mcp")
	mcpReq := f.event("request")
	if mcpReq.Kind != "history" {
		t.Fatalf("agy mcp request = %+v", mcpReq)
	}
	if err := w.Respond(context.Background(), mcpReq.ID, args{"messages": []string{"from-agy"}}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || !strings.Contains(res.Text, "from-agy") {
		t.Fatalf("agy mcp result = %+v", res)
	}

	// 3. Empty toolCall.title permission falls back instead of silently cancelling
	f.send("trigger-empty-title")
	permReq := f.event("request")
	if permReq.Kind != "permission" || !strings.Contains(permReq.Name, "Antigravity") {
		t.Fatalf("empty title permission = %+v", permReq)
	}
	if err := w.Respond(context.Background(), permReq.ID, args{"approved": true}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "empty-title:yes" {
		t.Fatalf("empty title result = %+v", res)
	}

	// 4. Image attachment sent as ACP image block
	imgPath := filepath.Join(t.TempDir(), "shot.png")
	_ = os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G'}, 0600)
	if err := w.Send(context.Background(), core.Delivery{
		UUID:        core.NewID(),
		Message:     core.Message{ID: "img1", Text: "trigger-image", SenderID: "owner"},
		Attachments: []core.Attachment{{Path: imgPath, Name: "shot.png"}},
	}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Text != "got-image" {
		t.Fatalf("agy image result = %+v", res)
	}

	// 5. Manual /compact via ACP
	cmpUUID := core.NewID()
	if err := w.Send(context.Background(), core.Delivery{
		UUID:    cmpUUID,
		Command: &core.Command{Name: "compact", Instructions: "keep decisions"},
		Message: core.Message{ID: "cmp2", Text: "/compact keep decisions", SenderID: "owner"},
	}); err != nil {
		t.Fatal(err)
	}
	res = f.event("result")
	if !res.Success || res.Compact != "manual" || res.Text != "compacted ok" {
		t.Fatalf("agy compact result = %+v", res)
	}
}
