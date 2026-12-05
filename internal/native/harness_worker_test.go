package native

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

const fixtureSessionID = "31415926-5358-4793-8238-000000000001"

// This subprocess speaks the two public protocols independently of the
// adapter. Its request IDs are numeric, unlike the client's string IDs.
func fakeManagedHarness(mode string) int {
	if scenario := os.Getenv("FAKE_HARNESS_SCENARIO"); scenario != "" {
		return fakeFullHarness(mode, scenario)
	}
	agy := mode == "acp"
	out := json.NewEncoder(os.Stdout)
	send := func(f args) {
		if agy {
			f["jsonrpc"] = "2.0"
		}
		_ = out.Encode(f)
	}
	sc := bufio.NewScanner(os.Stdin)
	var promptID any
	var defaultMode bool
	native := "native-turn"
	model := "base"
	modelConfig := func() args {
		return args{"id": "engine", "category": "model", "currentValue": model, "options": []args{{"value": "base"}, {"group": "More models", "options": []args{{"value": "alternate"}}}}}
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
			ok(args{"protocolVersion": 1, "agentCapabilities": args{"loadSession": true}})
		case "initialized":
		case "model/list":
			if p["includeHidden"] != false {
				return 19
			}
			switch p["cursor"] {
			case nil:
				ok(args{"data": []args{{"id": "preset-base", "model": "base"}, {"id": "hidden", "hidden": true}}, "nextCursor": "more"})
			case "more":
				ok(args{"data": []args{{"id": "preset-alternate", "model": "alternate"}, {"id": "again", "model": "base"}}})
			default:
				return 19
			}
		case "thread/start", "thread/resume":
			if p["cwd"] == "" || p["sandbox"] != "workspace-write" || p["approvalPolicy"] != "on-request" || p["approvalsReviewer"] != "user" {
				return 4
			}
			if value := text(p["model"]); value != "" {
				model = value
			}
			ok(args{"thread": args{"id": fixtureSessionID}, "model": model, "modelProvider": "fixture", "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandbox": args{"type": "workspaceWrite", "writableRoots": []any{}, "networkAccess": false}})
		case "session/new":
			defaultMode = true
			ok(args{"sessionId": fixtureSessionID, "configOptions": []args{modelConfig()}, "modes": args{"currentModeId": "default"}})
		case "session/set_config_option":
			if p["sessionId"] == fixtureSessionID && p["configId"] == "engine" {
				if p["value"] != "base" && p["value"] != "alternate" {
					return 17
				}
				model = text(p["value"])
				ok(args{"configOptions": []args{modelConfig(), {"id": "mode", "currentValue": "default"}}})
				continue
			}
			if p["sessionId"] != fixtureSessionID || p["configId"] != "mode" || p["value"] != "default" {
				return 11
			}
			defaultMode = true
			ok(args{"configOptions": []args{modelConfig(), {"id": "mode", "currentValue": "default"}}})
		case "session/load":
			defaultMode = false
			if p["sessionId"] != fixtureSessionID {
				send(args{"id": id, "error": args{"code": -32001}})
				continue
			}
			send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "wrong replay"}}}})
			ok(args{"modes": args{"currentModeId": "accept-edits"}, "configOptions": []args{modelConfig()}})
		case "turn/start":
			prompt := text(object(array(p["input"])[0])["text"])
			if p["threadId"] != fixtureSessionID || !strings.Contains(prompt, "fixture request") {
				return 5
			}
			// Stale same-thread completion before the exact start acknowledgement
			// must never terminate this input or publish another turn's text.
			send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": "other", "status": "completed"}}})
			send(args{"method": "item/agentMessage/delta", "params": args{"threadId": fixtureSessionID, "turnId": native, "itemId": "answer", "delta": "par"}})
			ok(args{"turn": args{"id": native}})
			send(args{"id": 18, "method": "item/commandExecution/requestApproval", "params": args{"threadId": fixtureSessionID, "turnId": native, "itemId": "shell", "command": "git status", "availableDecisions": []string{"acceptForSession", "decline"}}})
			send(args{"id": 17, "method": "item/commandExecution/requestApproval", "params": args{"threadId": fixtureSessionID, "turnId": native, "itemId": "shell", "command": "git status", "availableDecisions": []string{"acceptForSession", "accept", "decline"}}})
		case "session/prompt":
			prompt := text(object(array(p["prompt"])[0])["text"])
			if !defaultMode || p["sessionId"] != fixtureSessionID || !strings.Contains(prompt, "fixture request") {
				return 6
			}
			promptID = id
			send(args{"method": "session/update", "params": args{"sessionId": "other", "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "wrong session"}}}})
			send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "par"}}}})
			send(args{"id": 18, "method": "session/request_permission", "params": args{"sessionId": fixtureSessionID, "toolCall": args{"toolCallId": "shell", "title": "git status"}, "options": []args{{"kind": "allow_always", "optionId": "persistent"}}}})
			send(args{"id": 17, "method": "session/request_permission", "params": args{"sessionId": fixtureSessionID, "toolCall": args{"toolCallId": "shell", "title": "git status"}, "options": []args{{"kind": "allow_always", "optionId": "persistent"}, {"kind": "allow_once", "optionId": "once"}, {"kind": "reject_once", "optionId": "no"}}}})
		case nil:
			if id == float64(18) {
				result := object(f["result"])
				if agy && object(result["outcome"])["outcome"] != "cancelled" || !agy && result["decision"] != "decline" {
					return 10
				}
				continue
			}
			if id != float64(17) {
				return 7
			}
			r := object(f["result"])
			if agy {
				decision := text(object(r["outcome"])["optionId"])
				if decision != "once" && decision != "no" {
					return 8
				}
				send(args{"method": "session/update", "params": args{"sessionId": fixtureSessionID, "update": args{"sessionUpdate": "agent_message_chunk", "content": args{"type": "text", "text": "t " + decision}}}})
				send(args{"id": promptID, "result": args{"stopReason": "end_turn"}})
			} else {
				decision := text(r["decision"])
				if decision != "accept" && decision != "decline" {
					return 9
				}
				send(args{"method": "item/completed", "params": args{"threadId": fixtureSessionID, "turnId": native, "item": args{"id": "answer", "type": "agentMessage", "text": "part " + decision}}})
				send(args{"method": "turn/completed", "params": args{"threadId": fixtureSessionID, "turn": args{"id": native, "status": "completed"}}})
			}
		case "turn/interrupt", "session/cancel":
			return 0
		default:
			return 3
		}
	}
	return 0
}

func TestManagedHarnessRequestsAndScope(t *testing.T) {
	for _, h := range []string{"codex", "agy"} {
		t.Run(h, func(t *testing.T) {
			f := newFixture(t)
			f.session.Harness = h
			f.session.CCID = fixtureSessionID
			f.config.Runtime.CodexExecutable = f.config.Runtime.ClaudeExecutable
			f.config.Runtime.AgyExecutable = f.config.Runtime.ClaudeExecutable
			start := func() (core.Worker, error) {
				return NewHarnessWorker(context.Background(), f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(ev core.WorkerEvent) { f.events <- ev })
			}
			var err error
			if f.worker, err = start(); err != nil {
				t.Fatal(err)
			}
			if ev := f.event("ready"); ev.CCID != fixtureSessionID {
				t.Fatalf("ready %s", ev.CCID)
			}
			for _, allow := range []bool{true, false} {
				d := f.send("fixture request")
				ev := f.event("text")
				if ev.TurnID != d.UUID || ev.Text != "par" || !ev.Partial {
					t.Fatalf("unscoped text %+v", ev)
				}
				req := f.event("request")
				if req.Kind != "permission" || req.ID == "" {
					t.Fatalf("approval %+v", req)
				}
				if err = f.worker.Respond(context.Background(), req.ID, args{"approved": allow}); err != nil {
					t.Fatal(err)
				}
				idle := f.wait(func(e core.WorkerEvent) bool { return e.Type == "activity" && e.State == "idle" })
				if idle.Background == nil || *idle.Background != 0 {
					t.Fatal("completed turn after tool approval did not return to reclaimable idle")
				}
				ev = f.event("result")
				want := "part decline"
				if allow {
					want = "part accept"
				}
				if h == "agy" && allow {
					want = "part once"
				} else if h == "agy" {
					want = "part no"
				}
				if !ev.Success || ev.UUID != d.UUID || ev.Text != want {
					t.Fatalf("result %+v", ev)
				}
				if err = f.worker.Respond(context.Background(), req.ID, args{"approved": true}); err == nil {
					t.Fatal("expired approval accepted")
				}
			}
			f.send("fixture request before stop")
			pending := f.event("request")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err = f.worker.Stop(ctx); err != nil {
				t.Fatal(err)
			}
			if err = f.worker.(core.WorkerEvents).WaitEvents(ctx); err != nil {
				t.Fatal(err)
			}
			if err = f.worker.Respond(ctx, pending.ID, args{"approved": true}); err == nil {
				t.Fatal("stopped process accepted an outstanding card")
			}
			f.worker = nil
			f.session.CCID = "31415926-5358-4793-8238-000000000002"
			if w, err := start(); err == nil {
				_ = w.Stop(ctx)
				t.Fatal("rejected or mismatched resume succeeded")
			}
		})
	}
}

func TestManagedCodexRejectsBroaderNativePolicy(t *testing.T) {
	cwd := t.TempDir()
	for _, tt := range []struct {
		reviewer, policy, sandbox, root string
		network                         bool
		want                            bool
	}{
		{"user", "on-request", "workspaceWrite", "", false, true},
		{"user", "untrusted", "readOnly", "", false, true},
		{"auto_review", "on-request", "workspaceWrite", "", false, false},
		{"", "on-request", "workspaceWrite", "", false, false},
		{"user", "never", "workspaceWrite", "", false, false},
		{"user", "on-request", "dangerFullAccess", "", false, false},
		{"user", "on-request", "externalSandbox", "", false, false},
		{"user", "on-request", "workspaceWrite", "", true, false},
		{"user", "on-request", "workspaceWrite", t.TempDir(), false, false},
	} {
		roots := []any{}
		if tt.root != "" {
			roots = append(roots, tt.root)
		}
		result := args{"approvalPolicy": tt.policy, "approvalsReviewer": tt.reviewer, "sandbox": args{"type": tt.sandbox, "networkAccess": tt.network, "writableRoots": roots}}
		if got := codexWorkspacePolicy(result, cwd, true, "on-request", "user"); got != tt.want {
			t.Errorf("isolated handshake %+v allowed=%v", tt, got)
		}
	}
}

func TestManagedHarnessModelCatalogAndRestore(t *testing.T) {
	for _, h := range []string{"codex", "agy"} {
		t.Run(h, func(t *testing.T) {
			f := newFixture(t)
			f.session.Harness = h
			f.config.Runtime.AgyExecutable = f.config.Runtime.ClaudeExecutable
			f.config.Runtime.CodexExecutable = f.config.Runtime.ClaudeExecutable
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := func() (core.Worker, error) {
				return NewHarnessWorker(ctx, f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(e core.WorkerEvent) { f.events <- e })
			}
			stop := func() {
				if err := f.worker.Stop(ctx); err != nil {
					t.Fatal(err)
				}
				if err := f.worker.(core.WorkerEvents).WaitEvents(ctx); err != nil {
					t.Fatal(err)
				}
				f.worker = nil
			}
			var err error
			if f.worker, err = start(); err != nil {
				t.Fatal(err)
			}
			sel := f.worker.(core.NativeModelSelector)
			opts, err := sel.NativeModels(ctx)
			if err != nil || opts.Current != "base" || !slices.Equal(opts.IDs, []string{"base", "alternate"}) {
				t.Fatalf("catalog %+v, %v", opts, err)
			}
			if err = sel.SelectNativeModel(ctx, "preset-not-a-model"); err == nil {
				t.Fatal("accepted an unavailable model")
			}
			if err = sel.SelectNativeModel(ctx, "alternate"); err != nil {
				t.Fatal(err)
			}
			opts, err = sel.NativeModels(ctx)
			if err != nil || opts.Current != "alternate" {
				t.Fatalf("selected %+v %v", opts, err)
			}
			f.send("fixture request")
			f.event("request")
			if err = sel.SelectNativeModel(ctx, "base"); err == nil {
				t.Fatal("changed model on a running turn")
			}
			stop()
			f.session.CCID = fixtureSessionID
			f.session.HarnessModel = "alternate"
			if f.worker, err = start(); err != nil {
				t.Fatal(err)
			}
			opts, err = f.worker.(core.NativeModelSelector).NativeModels(ctx)
			if err != nil || opts.Current != "alternate" {
				t.Fatalf("restored %+v %v", opts, err)
			}
			stop()
			f.session.HarnessModel = "removed-model"
			if w, err := start(); err == nil {
				_ = w.Stop(ctx)
				t.Fatal("restored with an unavailable model")
			}
		})
	}
}
