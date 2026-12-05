package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

// serverRequest exposes only single-action decisions. Responding to an
// unsupported server request is important: ignoring it can stall the agent.
func (w *harnessWorker) serverRequest(f rpcFrame) {
	id := bytes.TrimSpace(f.ID)
	if len(id) == 0 || (id[0] != '"' && (id[0] < '0' || id[0] > '9') && id[0] != '-') {
		w.host.fail(w.harness+" supplied an invalid RPC request ID", nil)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	p := f.Params
	valid := w.turn != nil && !w.stopping
	permission := harnessPermission{rpcID: id}
	name := ""
	var input args
	switch {
	case w.harness == "agy" && f.Method == "session/request_permission":
		valid = valid && p["sessionId"] == w.nativeID
		permission.deny = args{"outcome": args{"outcome": "cancelled"}}
		for _, raw := range array(p["options"]) {
			opt := object(raw)
			optionID := text(opt["optionId"])
			if optionID == "" {
				continue
			}
			switch opt["kind"] {
			case "allow_once":
				permission.allow = args{"outcome": args{"outcome": "selected", "optionId": optionID}}
			case "reject_once":
				permission.deny = args{"outcome": args{"outcome": "selected", "optionId": optionID}}
			}
		}
		input = object(p["toolCall"])
		name = "Antigravity · " + text(input["title"])
		valid = valid && strings.TrimSpace(text(input["title"])) != ""
	case w.harness == "codex" && (f.Method == "item/commandExecution/requestApproval" || f.Method == "item/fileChange/requestApproval"):
		valid = valid && p["threadId"] == w.nativeID && w.turn.id != "" && p["turnId"] == w.turn.id && text(p["itemId"]) != ""
		name = "Codex · " + f.Method
		input = p
		if valid {
			detail := w.turn.approvalItems[text(p["itemId"])]
			if detail != nil {
				input = args{"request": p, "operation": detail}
			}
			if f.Method == "item/fileChange/requestApproval" {
				valid = detail != nil
			} else {
				valid = text(p["command"]) != "" || text(detail["command"]) != "" || object(p["networkApprovalContext"]) != nil
			}
		}
		permission.deny = args{"decision": "decline"}
		if decisions, ok := p["availableDecisions"].([]any); ok {
			for _, d := range decisions {
				if d == "accept" {
					permission.allow = args{"decision": "accept"}
					break
				}
			}
		} else if p["availableDecisions"] == nil {
			permission.allow = args{"decision": "accept"}
		}
	case w.harness == "codex" && f.Method == "item/permissions/requestApproval":
		// This request can grant a persistent filesystem or network permission,
		// beyond the command/file decisions supported by our approval card.
		w.reply(f.ID, args{"permissions": args{}, "scope": "turn"}, false)
		return
	default:
		w.reply(f.ID, args{"code": -32601, "message": "unsupported client method"}, true)
		return
	}
	if !valid || permission.allow == nil || len(w.permissions) >= 128 {
		w.reply(id, permission.deny, false)
		return
	}
	for _, request := range w.permissions {
		if bytes.Equal(request.rpcID, id) {
			return
		}
	}
	w.observedTool()
	key := core.NewID()
	w.permissions[key] = permission
	w.host.emit(core.WorkerEvent{Type: "request", Kind: "permission", ID: key, Name: name, Input: input})
}

func (w *harnessWorker) reply(id json.RawMessage, data args, isError bool) {
	field := "result"
	if isError {
		field = "error"
	}
	ctx, cancel := context.WithTimeout(w.host.ctx, 3*time.Second)
	defer cancel()
	if err := w.write(ctx, args{"id": id, field: data}); err != nil && w.host.ctx.Err() == nil {
		w.host.fail(w.harness+" could not send an RPC decision", nil)
	}
}

func (w *harnessWorker) Respond(ctx context.Context, id string, value core.Args) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	request, ok := w.permissions[id]
	if !ok || w.stopping || w.turn == nil {
		return errors.New("native approval has expired")
	}
	delete(w.permissions, id)
	result := request.deny
	if value["approved"] == true {
		result = request.allow
	}
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := w.write(short, args{"id": request.rpcID, "result": result})
	if err != nil && w.host.ctx.Err() == nil {
		w.host.fail(w.harness+" approval delivery is unconfirmed", nil)
	}
	return err
}
