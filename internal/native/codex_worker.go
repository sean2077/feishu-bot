package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

type codexTurn struct {
	input           string
	uuids           []string
	id              string
	ackReady        chan struct{}
	ackOnce         sync.Once
	textOrder       []string
	textItems       map[string]string
	thinkStreamed   map[string]bool
	outputBytes     int
	preAck          []rpcFrame
	preAckBytes     int
	approvalItems   map[string]args
	activeTools     map[string]string
	lastUsage       map[string]int64
	totalUsage      map[string]int64
	lastInputTokens int64
	haveLastInput   bool
	contextWindow   int64
}

func (t *codexTurn) closeAck() {
	t.ackOnce.Do(func() { close(t.ackReady) })
}

func (t *codexTurn) finalText() string {
	parts := make([]string, 0, len(t.textOrder))
	for _, id := range t.textOrder {
		if s := strings.TrimSpace(t.textItems[id]); s != "" {
			parts = append(parts, t.textItems[id])
		}
	}
	return strings.Join(parts, "\n\n")
}

type codexPermission struct {
	rpcID       json.RawMessage
	allow, deny args
}

type codexQuestion struct {
	rpcID json.RawMessage
	ids   map[string]string // question text -> codex question id
}

type codexWorker struct {
	*jsonrpcHost
	mu             sync.Mutex
	nativeID       string
	turn           *codexTurn
	compacting     string
	permissions    map[string]codexPermission
	questions      map[string]codexQuestion
	stopping       bool
	modelMu        sync.Mutex
	models         core.NativeModelOptions
	modelOverride  string
	modelProvider  string
	effectiveMode  string
	prevTotalUsage map[string]int64
}

// NewCodexWorker starts a private stdio Codex app-server process owning one
// thread, wired to the gateway's loopback MCP bridge for Feishu tools.
func NewCodexWorker(ctx context.Context, c core.Config, room core.Room, session core.Session, ws core.Workspace, emit func(core.WorkerEvent)) (core.Worker, error) {
	if session.Harness != "codex" {
		return nil, fmt.Errorf("unsupported codex harness %q", session.Harness)
	}
	if session.CCID != "" && !managedNativeID.MatchString(session.CCID) {
		return nil, errors.New("invalid native session ID")
	}
	if session.CCID != "" {
		profile := ws.ConfigDir
		if profile == "" && ws.Home != "" {
			profile = filepath.Join(ws.Home, ".codex")
		}
		if err := CheckCodexReleaseForConfig(ctx, c, profile, session.CCID); err != nil {
			return nil, err
		}
	}
	w := &codexWorker{
		permissions: make(map[string]codexPermission),
		questions:   make(map[string]codexQuestion),
	}
	rpc, readyHandled, err := startJSONRPCHost(ctx, c, room, session, ws, "codex", []string{"app-server"}, "", emit, w.inbound)
	if err != nil {
		return nil, err
	}
	w.jsonrpcHost = rpc
	initCtx, finish := context.WithTimeout(rpc.host.ctx, 30*time.Second)
	defer finish()
	id, err := w.initialize(initCtx, ws.Work, session.CCID)
	if err == nil {
		w.mu.Lock()
		w.nativeID = id
		model := w.models.Current
		mode := w.effectiveMode
		w.reportIdleLocked()
		w.mu.Unlock()
		rpc.host.emit(core.WorkerEvent{
			Type:           "ready",
			CCID:           id,
			Model:          model,
			PermissionMode: mode,
			StartupMS:      time.Since(rpc.host.started).Milliseconds(),
		})
	}
	if err := rpc.waitReadyOrCleanup(initCtx, readyHandled, err); err != nil {
		return nil, err
	}
	return w, nil
}

func codexRequestedPolicy(permissionMode string) (approvalPolicy, reviewer string) {
	switch permissionMode {
	case "bypassPermissions":
		return "never", "user"
	case "auto":
		return "on-request", "auto_review"
	default:
		return "on-request", "user"
	}
}

func (w *codexWorker) initialize(ctx context.Context, cwd, saved string) (string, error) {
	if _, err := w.call(ctx, "initialize", args{
		"clientInfo": args{"name": "feishu_bot", "title": "Feishu Bot", "version": "1"},
	}); err != nil {
		return "", err
	}
	if err := w.write(ctx, args{"method": "initialized"}); err != nil {
		return "", err
	}
	wantPolicy, wantReviewer := codexRequestedPolicy(w.host.project.PermissionMode)
	method := "thread/start"
	params := args{
		"cwd":                   cwd,
		"approvalPolicy":        wantPolicy,
		"approvalsReviewer":     wantReviewer,
		"sandbox":               "workspace-write",
		"developerInstructions": w.instructions,
		"config": args{
			"mcp_servers": args{
				"gateway": args{
					"url": w.bridge.url,
					"http_headers": args{
						"Authorization": "Bearer " + w.bridge.token,
					},
				},
			},
		},
	}
	if saved != "" {
		method = "thread/resume"
		params["threadId"] = saved
	}
	chosen := w.host.session.HarnessModel
	passedModel := false
	if chosen != "" {
		ids, err := w.codexModels(ctx, "")
		if err != nil {
			return "", err
		}
		if slices.Contains(ids, chosen) {
			params["model"] = chosen
			passedModel = true
		} else if saved == "" {
			return "", errors.New("saved model is not in this Codex provider's available options")
		}
	}
	result, err := w.call(ctx, method, params)
	if err != nil {
		return "", err
	}
	strictSandbox := w.host.workspace.NativeConfig != "inherit"
	if !codexWorkspacePolicy(result, cwd, strictSandbox, wantPolicy, wantReviewer) {
		return "", errors.New("codex did not confirm the requested workspace sandbox and interactive approval policy")
	}
	thread := object(result["thread"])
	id := text(thread["id"])
	if !managedNativeID.MatchString(id) || (saved != "" && id != saved) {
		return "", errors.New("native harness returned an invalid or different session ID; original mapping retained")
	}
	current := text(result["model"])
	if current == "" {
		current = text(thread["model"])
	}
	provider := text(result["modelProvider"])
	if provider == "" {
		provider = text(thread["modelProvider"])
	}
	if chosen != "" {
		if passedModel {
			if current != chosen {
				return "", errors.New("Codex did not restore the selected model")
			}
		} else {
			// Resumed thread belongs to a non-default provider: validate against
			// that provider's catalog and apply the model override on turn/start.
			ids, err := w.codexModels(ctx, provider)
			if err != nil {
				return "", err
			}
			if !slices.Contains(ids, chosen) {
				return "", errors.New("saved model is not in this Codex provider's available options")
			}
			current = chosen
		}
	}
	effectiveMode := w.host.project.PermissionMode
	if effectiveMode == "" {
		effectiveMode = "default"
	}
	w.mu.Lock()
	w.models.Current = current
	w.modelOverride = chosen
	w.modelProvider = provider
	w.effectiveMode = effectiveMode
	w.mu.Unlock()
	return id, nil
}

func codexWorkspacePolicy(result args, cwd string, strictSandbox bool, wantPolicy, wantReviewer string) bool {
	policy := text(result["approvalPolicy"])
	sandbox := object(result["sandbox"])
	reviewer := text(result["approvalsReviewer"])
	reviewerOK := reviewer == "user" || (wantReviewer == "auto_review" && reviewer == "auto_review")
	policyOK := policy == "on-request" || policy == "untrusted" || (wantPolicy == "never" && policy == "never")
	if !reviewerOK || !policyOK || sandbox == nil {
		return false
	}
	if strictSandbox {
		if raw, exists := sandbox["networkAccess"]; exists {
			enabled, ok := raw.(bool)
			if !ok || enabled {
				return false
			}
		}
	}
	switch sandbox["type"] {
	case "readOnly":
		return true
	case "workspaceWrite":
		if !strictSandbox {
			return true
		}
		roots, ok := sandbox["writableRoots"].([]any)
		if !ok && sandbox["writableRoots"] != nil {
			return false
		}
		cwdPhys := cwd
		if p, err := physicalPath(cwd); err == nil {
			cwdPhys = stripWindowsExtendedPath(p)
		}
		for _, value := range roots {
			root := text(value)
			if !filepath.IsAbs(root) {
				return false
			}
			rootPhys := root
			if p, err := physicalPath(root); err == nil {
				rootPhys = stripWindowsExtendedPath(p)
			}
			if !core.Inside(cwd, root) && !core.Inside(cwdPhys, rootPhys) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// Codex exposes the selectable provider-model slug separately from the
// preset's display name and ID. Scope the list to the thread's provider.
func (w *codexWorker) codexModels(ctx context.Context, provider string) ([]string, error) {
	var ids []string
	seen := make(map[string]bool)
	cursors := make(map[string]bool)
	cursor := ""
	for {
		params := args{"includeHidden": false, "limit": 100}
		if provider != "" {
			params["modelProvider"] = provider
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		page, err := w.call(ctx, "model/list", params)
		if err != nil {
			return nil, err
		}
		rows, ok := page["data"].([]any)
		if !ok {
			return nil, errors.New("invalid Codex model list")
		}
		for _, raw := range rows {
			row := object(raw)
			slug := text(row["model"])
			if slug == "" {
				slug = text(row["id"])
			}
			if core.ValidModelIdentifier(slug) && !truth(row["hidden"]) && !seen[slug] {
				ids = append(ids, slug)
				seen[slug] = true
			}
		}
		cursor = text(page["nextCursor"])
		if cursor == "" {
			return ids, nil
		}
		if cursors[cursor] || len(cursors) >= 64 || len(ids) > 4096 {
			return nil, errors.New("Codex model directory did not finish within the pagination limit")
		}
		cursors[cursor] = true
	}
}

func (w *codexWorker) NativeModels(ctx context.Context) (core.NativeModelOptions, error) {
	ctx, cancel := context.WithTimeout(ctx, modelControlTimeout)
	defer cancel()
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return core.NativeModelOptions{}, errWorkerUnavailable
	}
	options := w.models
	provider := w.modelProvider
	w.mu.Unlock()
	ids, err := w.codexModels(ctx, provider)
	if err != nil {
		return core.NativeModelOptions{}, err
	}
	options.IDs = ids
	if !core.ValidModelIdentifier(options.Current) || len(options.IDs) == 0 {
		return core.NativeModelOptions{}, errors.New("native CLI did not provide a current model and a selectable model list")
	}
	return options, nil
}

func (w *codexWorker) SelectNativeModel(ctx context.Context, id string) error {
	if !core.ValidModelIdentifier(id) {
		return errors.New("invalid native model ID")
	}
	ctx, cancel := context.WithTimeout(ctx, modelControlTimeout)
	defer cancel()
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	w.mu.Lock()
	if w.stopping || w.turn != nil || w.compacting != "" || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("model selection requires an idle native session")
	}
	w.mu.Unlock()
	options, err := w.NativeModels(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(options.IDs, id) {
		return errors.New("model is not in the CLI's available options")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || w.turn != nil || w.compacting != "" || w.host.ctx.Err() != nil {
		return errWorkerUnavailable
	}
	w.models.Current = id
	w.modelOverride = id
	return nil
}

func buildCodexInputs(d core.Delivery) ([]args, error) {
	prompt, err := buildTurnEnvelope(d)
	if err != nil {
		return nil, err
	}
	items := []args{{"type": "text", "text": prompt}}
	seen := map[string]bool{}
	for _, att := range collectDeliveryAttachments(d) {
		if att.Path == "" || seen[att.Path] {
			continue
		}
		seen[att.Path] = true
		kind, _ := attachmentMediaType(att.Path, att.Name)
		switch kind {
		case "image":
			items = append(items, args{"type": "localImage", "path": att.Path})
		case "audio":
			items = append(items, args{"type": "localAudio", "path": att.Path})
		}
	}
	return items, nil
}

func (w *codexWorker) Send(ctx context.Context, d core.Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.UUID == "" {
		return errors.New("native input UUID required")
	}
	if d.Command != nil {
		if d.Command.Name != "compact" {
			return fmt.Errorf("unsupported Codex command %q", d.Command.Name)
		}
		return w.sendCompact(ctx, d)
	}
	inputs, err := buildCodexInputs(d)
	if err != nil {
		return err
	}
	for {
		w.modelMu.Lock()
		w.mu.Lock()
		if w.stopping || w.host.ctx.Err() != nil || w.compacting != "" {
			w.mu.Unlock()
			w.modelMu.Unlock()
			return errors.New("native harness is unavailable")
		}
		if w.turn == nil {
			if d.SupplementTo != "" {
				w.mu.Unlock()
				w.modelMu.Unlock()
				w.host.emit(core.WorkerEvent{Type: "input_rejected", UUID: d.UUID, Reason: "foreground_ended"})
				return nil
			}
			turn := &codexTurn{
				input:         d.UUID,
				uuids:         []string{d.UUID},
				ackReady:      make(chan struct{}),
				textItems:     make(map[string]string),
				thinkStreamed: make(map[string]bool),
				approvalItems: make(map[string]args),
				activeTools:   make(map[string]string),
			}
			w.turn = turn
			id := w.nativeID
			model := w.modelOverride
			w.mu.Unlock()
			params := args{"threadId": id, "input": inputs}
			if model != "" {
				params["model"] = model
			}
			w.host.emit(core.WorkerEvent{Type: "accepted", UUID: d.UUID})
			err := w.request(ctx, "turn/start", params, func(f rpcFrame) { w.turnReply(turn, f) })
			if err != nil {
				w.mu.Lock()
				if w.turn == turn {
					w.turn = nil
					turn.closeAck()
					w.reportIdleLocked()
				}
				w.mu.Unlock()
			}
			w.modelMu.Unlock()
			return err
		}
		// Active foreground turn: steer via turn/steer once turn/start has acknowledged.
		active := w.turn
		turnID := active.id
		threadID := w.nativeID
		ackReady := active.ackReady
		w.mu.Unlock()
		w.modelMu.Unlock()
		if turnID == "" {
			select {
			case <-ackReady:
				continue
			case <-ctx.Done():
				return ctx.Err()
			case <-w.host.done:
				return errWorkerUnavailable
			}
		}
		return w.steerTurn(ctx, threadID, active, turnID, d, inputs)
	}
}

func (w *codexWorker) steerTurn(ctx context.Context, threadID string, active *codexTurn, turnID string, d core.Delivery, inputs []args) error {
	done := make(chan error, 1)
	reqID := core.NewID()
	err := w.writeRequest(ctx, reqID, "turn/steer", args{
		"threadId":            threadID,
		"expectedTurnId":      turnID,
		"input":               inputs,
		"clientUserMessageId": d.UUID,
	}, func(f rpcFrame) {
		// Runs on readLoop before any subsequent turn/completed frame is parsed,
		// so appending d.UUID here preserves exact attribution.
		if f.Error != nil {
			done <- fmt.Errorf("codex rejected turn/steer (RPC %d)", f.Error.Code)
			return
		}
		w.mu.Lock()
		if w.turn == active && !w.stopping {
			active.uuids = append(active.uuids, d.UUID)
		}
		w.mu.Unlock()
		w.host.emit(core.WorkerEvent{Type: "accepted", UUID: d.UUID})
		w.host.emit(core.WorkerEvent{Type: "consumed", UUID: d.UUID})
		done <- nil
	})
	if err != nil {
		return err
	}
	select {
	case steerErr := <-done:
		if steerErr != nil {
			if d.SupplementTo != "" {
				w.host.emit(core.WorkerEvent{Type: "input_rejected", UUID: d.UUID, Reason: "foreground_ended"})
				return nil
			}
			// If the active turn ended while steering, start a fresh turn for ordinary input.
			w.mu.Lock()
			idle := w.turn == nil && !w.stopping
			w.mu.Unlock()
			if idle {
				return w.Send(ctx, d)
			}
			return steerErr
		}
		return nil
	case <-ctx.Done():
		w.pendingMu.Lock()
		delete(w.pending, reqID)
		w.pendingMu.Unlock()
		return ctx.Err()
	case <-w.host.done:
		return errWorkerUnavailable
	}
}

func (w *codexWorker) sendCompact(ctx context.Context, d core.Delivery) error {
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil || w.turn != nil || w.compacting != "" {
		w.mu.Unlock()
		return errors.New("compaction requires an idle Codex session")
	}
	w.compacting = d.UUID
	id := w.nativeID
	w.mu.Unlock()
	w.host.emit(core.WorkerEvent{Type: "accepted", UUID: d.UUID})
	w.host.emit(core.WorkerEvent{Type: "compaction", Phase: "start", Trigger: "manual"})
	err := w.request(ctx, "thread/compact/start", args{"threadId": id}, func(f rpcFrame) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.compacting != d.UUID || w.stopping {
			return
		}
		if f.Error != nil {
			w.compacting = ""
			w.reportIdleLocked()
			w.host.emit(core.WorkerEvent{
				Type:        "result",
				UUID:        d.UUID,
				UUIDs:       []string{d.UUID},
				ReplyToUUID: d.UUID,
				Source:      "foreground",
				Success:     false,
				Text:        fmt.Sprintf("Codex 拒绝了上下文整理请求（RPC %d）。", f.Error.Code),
				Compact:     "manual",
				ResultID:    d.UUID,
			})
			return
		}
		w.host.emit(core.WorkerEvent{Type: "consumed", UUID: d.UUID})
	})
	if err != nil {
		w.mu.Lock()
		if w.compacting == d.UUID {
			w.compacting = ""
			w.reportIdleLocked()
		}
		w.mu.Unlock()
	}
	return err
}

func (w *codexWorker) Rename(ctx context.Context, title string) error {
	notSent := func(err error) error { return &core.ControlFailure{State: core.ControlNotSent, Err: err} }
	if err := ctx.Err(); err != nil {
		return notSent(err)
	}
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return notSent(errors.New("native session title required"))
	}
	w.mu.Lock()
	id := w.nativeID
	unavailable := w.stopping || w.host.ctx.Err() != nil || id == ""
	w.mu.Unlock()
	if unavailable {
		return notSent(errWorkerUnavailable)
	}
	callCtx, cancel := context.WithTimeout(ctx, nativeControlTimeout)
	defer cancel()
	if _, err := w.call(callCtx, "thread/name/set", args{"threadId": id, "name": title}); err != nil {
		return &core.ControlFailure{State: core.ControlUnconfirmed, Err: err}
	}
	return nil
}

func (w *codexWorker) Stop(ctx context.Context) error {
	w.mu.Lock()
	first := !w.stopping
	w.stopping = true
	id := w.nativeID
	turnID := ""
	if w.turn != nil {
		turnID = w.turn.id
		w.turn.closeAck()
	}
	w.mu.Unlock()
	if first && turnID != "" && w.host.ctx.Err() == nil {
		short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_ = w.request(short, "turn/interrupt", args{"threadId": id, "turnId": turnID}, func(rpcFrame) {})
		cancel()
	}
	return w.closeAndStop(ctx)
}

func (w *codexWorker) Respond(ctx context.Context, id string, value core.Args) error {
	w.mu.Lock()
	if perm, ok := w.permissions[id]; ok {
		if w.stopping || w.turn == nil {
			w.mu.Unlock()
			return errors.New("native approval has expired")
		}
		delete(w.permissions, id)
		w.mu.Unlock()
		result := perm.deny
		if value["approved"] == true {
			result = perm.allow
		}
		return w.writeRPCDecision(ctx, perm.rpcID, result)
	}
	if q, ok := w.questions[id]; ok {
		if w.stopping || w.turn == nil {
			w.mu.Unlock()
			return errors.New("native question has expired")
		}
		delete(w.questions, id)
		w.mu.Unlock()
		answersOut := args{}
		if value["approved"] == true {
			rawAnswers := object(value["answers"])
			if rawAnswers == nil {
				if strMap, ok := value["answers"].(map[string]string); ok {
					rawAnswers = args{}
					for k, v := range strMap {
						rawAnswers[k] = v
					}
				}
			}
			for qText, qID := range q.ids {
				if ans := strings.TrimSpace(text(rawAnswers[qText])); ans != "" {
					answersOut[qID] = args{"answers": []string{ans}}
				}
			}
		}
		return w.writeRPCDecision(ctx, q.rpcID, args{"answers": answersOut})
	}
	w.mu.Unlock()
	// Delegate MCP tool requests (history, attachment, send_file, action, mention_bot).
	if handled, err := w.respondHostRequest(ctx, id, value); handled {
		return err
	}
	return errors.New("native approval has expired")
}

func (w *codexWorker) writeRPCDecision(ctx context.Context, rpcID json.RawMessage, result args) error {
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := w.write(short, args{"id": rpcID, "result": result})
	if err != nil && w.host.ctx.Err() == nil {
		w.host.fail("codex approval delivery is unconfirmed", nil)
	}
	return err
}

// Codex may send turn events before replying to turn/start. The reply owns
// the turn ID: never adopt an unsolicited turn on the same resumed thread.
func (w *codexWorker) inbound(f rpcFrame) {
	w.mu.Lock()
	t := w.turn
	if t != nil && t.id == "" && !w.stopping && f.Params["threadId"] == w.nativeID {
		if len(t.preAck) >= 128 || t.preAckBytes+f.size > maxFrameBytes {
			w.mu.Unlock()
			w.host.fail("codex sent too many events before acknowledging turn/start", nil)
			return
		}
		t.preAck = append(t.preAck, f)
		t.preAckBytes += f.size
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	w.handleInbound(f)
}

func (w *codexWorker) handleInbound(f rpcFrame) {
	if len(f.ID) != 0 {
		w.serverRequest(f)
	} else {
		w.notification(f)
	}
}

func (w *codexWorker) turnReply(turn *codexTurn, frame rpcFrame) {
	w.mu.Lock()
	var buffered []rpcFrame
	defer func() {
		w.mu.Unlock()
		for _, pending := range buffered {
			w.handleInbound(pending)
		}
	}()
	if w.turn != turn || w.stopping {
		turn.closeAck()
		return
	}
	if frame.Error != nil {
		turn.closeAck()
		w.finishLocked(false, fmt.Sprintf("codex rejected this request (RPC %d).", frame.Error.Code))
		return
	}
	var result args
	if json.Unmarshal(frame.Result, &result) != nil || result == nil {
		turn.closeAck()
		w.host.fail("codex returned an invalid turn response", nil)
		return
	}
	id := text(object(result["turn"])["id"])
	if id == "" || (turn.id != "" && turn.id != id) {
		turn.closeAck()
		w.host.fail("codex returned a conflicting turn ID", nil)
		return
	}
	turn.id = id
	turn.closeAck()
	buffered = turn.preAck
	turn.preAck = nil
	w.host.emit(core.WorkerEvent{Type: "consumed", UUID: turn.input})
}

func (w *codexWorker) reportIdleLocked() {
	zero := 0
	w.host.emit(core.WorkerEvent{Type: "activity", State: "idle", Background: &zero})
}

func (w *codexWorker) finishLocked(ok bool, message string) {
	t := w.turn
	w.turn = nil
	t.closeAck()
	clear(w.permissions)
	clear(w.questions)
	model := w.models.Current
	w.reportIdleLocked()
	ev := core.WorkerEvent{
		Type:        "result",
		UUID:        t.input,
		UUIDs:       slices.Clone(t.uuids),
		ReplyToUUID: t.input,
		Source:      "foreground",
		Success:     ok,
		Text:        message,
		ResultID:    t.input,
	}
	if model != "" {
		ev.Models = []string{model}
	}
	if usage := w.consumeTurnUsageLocked(t); len(usage) > 0 {
		ev.Usage = usage
	}
	ctxInfo := args{}
	if t.haveLastInput {
		ctxInfo["inputTokens"] = t.lastInputTokens
	}
	if t.contextWindow > 0 {
		ctxInfo["windowTokens"] = t.contextWindow
	}
	if len(ctxInfo) > 0 {
		ev.Context = ctxInfo
	}
	w.host.emit(ev)
}

func (w *codexWorker) finishCompactLocked() {
	uuid := w.compacting
	if uuid == "" {
		return
	}
	w.compacting = ""
	w.reportIdleLocked()
	w.host.emit(core.WorkerEvent{Type: "compaction", Phase: "end", Trigger: "manual"})
	w.host.emit(core.WorkerEvent{
		Type:        "result",
		UUID:        uuid,
		UUIDs:       []string{uuid},
		ReplyToUUID: uuid,
		Source:      "foreground",
		Success:     true,
		Text:        "上下文已整理。",
		Compact:     "manual",
		ResultID:    uuid,
	})
}

func (w *codexWorker) updateTextLocked(item, value string, delta bool) {
	t := w.turn
	if t == nil || item == "" || value == "" {
		return
	}
	t.outputBytes += len(value)
	if t.outputBytes > maxTurnOutputBytes {
		w.host.fail("codex turn output exceeded the adapter budget", nil)
		return
	}
	if _, seen := t.textItems[item]; !seen {
		t.textOrder = append(t.textOrder, item)
	}
	if delta {
		t.textItems[item] += value
	} else {
		t.textItems[item] = value
	}
	w.host.emit(core.WorkerEvent{Type: "text", Source: "foreground", TurnID: t.input, BlockID: item, Text: value, Partial: delta})
}

func (w *codexWorker) updateThinkingLocked(item, value string, delta bool) {
	t := w.turn
	if t == nil || item == "" || value == "" {
		return
	}
	t.outputBytes += len(value)
	if t.outputBytes > maxTurnOutputBytes {
		w.host.fail("codex turn output exceeded the adapter budget", nil)
		return
	}
	if delta {
		t.thinkStreamed[item] = true
	} else if t.thinkStreamed[item] {
		return
	}
	w.host.emit(core.WorkerEvent{Type: "thinking", Source: "foreground", TurnID: t.input, BlockID: "think:" + item, Text: value, Partial: delta})
}

func (w *codexWorker) notification(f rpcFrame) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := f.Params
	if w.stopping || w.nativeID == "" || p["threadId"] != w.nativeID {
		return
	}
	if f.Method == "thread/compacted" {
		if w.compacting != "" {
			w.finishCompactLocked()
		}
		return
	}
	if f.Method == "serverRequest/resolved" {
		requestID, _ := json.Marshal(p["requestId"])
		for key, approval := range w.permissions {
			if bytes.Equal(approval.rpcID, requestID) {
				delete(w.permissions, key)
			}
		}
		for key, q := range w.questions {
			if bytes.Equal(q.rpcID, requestID) {
				delete(w.questions, key)
			}
		}
		return
	}
	if f.Method == "thread/tokenUsage/updated" {
		if w.turn != nil && (w.turn.id == "" || text(p["turnId"]) == "" || text(p["turnId"]) == w.turn.id) {
			w.recordTokenUsageLocked(object(p["tokenUsage"]))
		}
		return
	}
	t := w.turn
	if t == nil {
		if w.compacting != "" && f.Method == "turn/completed" {
			w.finishCompactLocked()
		}
		return
	}
	target := text(p["turnId"])
	if f.Method == "turn/completed" {
		target = text(object(p["turn"])["id"])
	}
	if t.id == "" || target != t.id {
		return
	}
	switch f.Method {
	case "item/started":
		item := object(p["item"])
		id := text(item["id"])
		kind := text(item["type"])
		if id != "" && len(t.approvalItems) < 128 {
			if detail := codexApprovalDetail(item); detail != nil {
				t.approvalItems[id] = detail
			}
		}
		if id != "" && isCodexToolItem(kind) {
			t.activeTools[id] = kind
			w.host.emit(core.WorkerEvent{Type: "activity", Phase: "tool_start", Tool: kind, ToolUseID: id})
		}
	case "item/agentMessage/delta":
		w.updateTextLocked(text(p["itemId"]), text(p["delta"]), true)
	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		w.updateThinkingLocked(text(p["itemId"]), text(p["delta"]), true)
	case "item/completed":
		item := object(p["item"])
		id := text(item["id"])
		kind := text(item["type"])
		delete(t.approvalItems, id)
		if _, wasTool := t.activeTools[id]; wasTool {
			delete(t.activeTools, id)
			w.host.emit(core.WorkerEvent{Type: "activity", Phase: "tool_end", Tool: kind, ToolUseID: id})
		}
		switch kind {
		case "agentMessage":
			w.updateTextLocked(id, text(item["text"]), false)
		case "reasoning":
			if summary := codexReasoningText(item); summary != "" {
				w.updateThinkingLocked(id, summary, false)
			}
		}
	case "turn/completed":
		status := text(object(p["turn"])["status"])
		switch status {
		case "completed":
			w.finishLocked(true, t.finalText())
		case "failed", "interrupted":
			w.finishLocked(false, "Codex turn "+status+".")
		default:
			w.host.fail("codex returned an unknown terminal turn status", nil)
		}
	}
}

func (w *codexWorker) recordTokenUsageLocked(tu args) {
	if w.turn == nil || tu == nil {
		return
	}
	if cw, ok := count(tu["modelContextWindow"]); ok && cw > 0 {
		w.turn.contextWindow = cw
	}
	if last := extractCodexUsageBreakdown(object(tu["last"])); len(last) > 0 {
		w.turn.lastUsage = last
		if in, ok := last["inputTokens"]; ok && in >= 0 {
			w.turn.lastInputTokens = in
			w.turn.haveLastInput = true
		}
	}
	if total := extractCodexUsageBreakdown(object(tu["total"])); len(total) > 0 {
		w.turn.totalUsage = total
		if !w.turn.haveLastInput {
			if in, ok := total["inputTokens"]; ok && in >= 0 {
				w.turn.lastInputTokens = in
				w.turn.haveLastInput = true
			}
		}
	}
}

func extractCodexUsageBreakdown(raw args) map[string]int64 {
	if raw == nil {
		return nil
	}
	out := map[string]int64{}
	for _, key := range []string{"inputTokens", "cachedInputTokens", "cacheWriteInputTokens", "outputTokens", "reasoningOutputTokens"} {
		if n, ok := count(raw[key]); ok && n >= 0 {
			out[key] = n
		}
	}
	return out
}

func (w *codexWorker) consumeTurnUsageLocked(t *codexTurn) args {
	var raw map[string]int64
	if len(t.totalUsage) > 0 {
		if len(w.prevTotalUsage) == 0 {
			raw = t.totalUsage
		} else {
			delta := map[string]int64{}
			regressed := false
			for k, v := range t.totalUsage {
				prev := w.prevTotalUsage[k]
				if v < prev {
					regressed = true
					break
				}
				delta[k] = v - prev
			}
			if !regressed {
				raw = delta
			}
		}
		w.prevTotalUsage = t.totalUsage
	}
	if len(raw) == 0 {
		raw = t.lastUsage
	}
	if len(raw) == 0 {
		return nil
	}
	usage := args{}
	if in, ok := raw["inputTokens"]; ok {
		// Codex reports inputTokens inclusive of cached input tokens; convert to
		// non-cached input to match gateway /usage and reply-card conventions.
		nonCached := in - raw["cachedInputTokens"] - raw["cacheWriteInputTokens"]
		if nonCached < 0 {
			nonCached = 0
		}
		usage["input_tokens"] = nonCached
	}
	if n, ok := raw["cachedInputTokens"]; ok {
		usage["cache_read_input_tokens"] = n
	}
	if n, ok := raw["cacheWriteInputTokens"]; ok {
		usage["cache_creation_input_tokens"] = n
	}
	if n, ok := raw["outputTokens"]; ok {
		usage["output_tokens"] = n
	}
	if n, ok := raw["reasoningOutputTokens"]; ok {
		usage["reasoning_output_tokens"] = n
	}
	return usage
}

func isCodexToolItem(kind string) bool {
	switch kind {
	case "", "userMessage", "agentMessage", "reasoning", "plan", "contextCompaction":
		return false
	default:
		return true
	}
}

func codexReasoningText(item args) string {
	var parts []string
	for _, raw := range array(item["summary"]) {
		if s := strings.TrimSpace(text(raw)); s != "" {
			parts = append(parts, s)
		} else if s := strings.TrimSpace(text(object(raw)["text"])); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	for _, raw := range array(item["content"]) {
		if s := strings.TrimSpace(text(raw)); s != "" {
			parts = append(parts, s)
		} else if s := strings.TrimSpace(text(object(raw)["text"])); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

func (w *codexWorker) serverRequest(f rpcFrame) {
	id, ok := validateRPCRequestID(f.ID)
	if !ok {
		w.host.fail("codex supplied an invalid RPC request ID", nil)
		return
	}
	p := f.Params
	switch f.Method {
	case "item/permissions/requestApproval":
		// Never grant persistent filesystem or network permissions via approval card.
		w.replyAsync(id, args{"permissions": args{}, "scope": "turn"}, false)
		return
	case "item/tool/requestUserInput":
		w.handleUserInputRequest(id, p)
		return
	case "mcpServer/elicitation/request":
		w.handleMCPElicitationRequest(id, p)
		return
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		w.handleApprovalRequest(id, f.Method, p)
		return
	default:
		w.replyAsync(id, args{"code": -32601, "message": "unsupported client method"}, true)
		return
	}
}

func (w *codexWorker) handleApprovalRequest(id json.RawMessage, method string, p args) {
	w.mu.Lock()
	valid := w.turn != nil && !w.stopping && p["threadId"] == w.nativeID && w.turn.id != "" && p["turnId"] == w.turn.id && text(p["itemId"]) != ""
	var input args
	if valid {
		detail := w.turn.approvalItems[text(p["itemId"])]
		if detail != nil {
			input = args{"request": p, "operation": detail}
		} else {
			input = p
		}
		if method == "item/commandExecution/requestApproval" {
			valid = text(p["command"]) != "" || text(detail["command"]) != "" || object(p["networkApprovalContext"]) != nil || text(p["reason"]) != ""
		}
	}
	perm := codexPermission{rpcID: id, deny: args{"decision": "decline"}}
	if decisions, ok := p["availableDecisions"].([]any); ok {
		for _, d := range decisions {
			if d == "accept" {
				perm.allow = args{"decision": "accept"}
				break
			}
		}
	} else if p["availableDecisions"] == nil {
		perm.allow = args{"decision": "accept"}
	}
	if !valid || perm.allow == nil || len(w.permissions) >= 128 {
		w.mu.Unlock()
		w.replyAsync(id, perm.deny, false)
		return
	}
	for _, existing := range w.permissions {
		if bytes.Equal(existing.rpcID, id) {
			w.mu.Unlock()
			return
		}
	}
	key := core.NewID()
	w.permissions[key] = perm
	w.mu.Unlock()
	w.host.emit(core.WorkerEvent{
		Type:  "request",
		Kind:  "permission",
		ID:    key,
		Name:  "Codex · " + method,
		Input: input,
	})
}

func (w *codexWorker) handleMCPElicitationRequest(id json.RawMessage, p args) {
	w.mu.Lock()
	turnID := text(p["turnId"])
	valid := w.turn != nil && !w.stopping && p["threadId"] == w.nativeID && (turnID == "" || w.turn.id == "" || turnID == w.turn.id)
	meta := object(p["_meta"])
	serverName := strings.TrimSpace(text(p["serverName"]))
	toolName := strings.TrimSpace(text(meta["tool_name"]))
	approvalKind := text(meta["codex_approval_kind"])
	if !valid || approvalKind != "mcp_tool_call" {
		w.mu.Unlock()
		w.replyAsync(id, args{"action": "decline"}, false)
		return
	}
	if serverName == "gateway" && w.bridge != nil && isGatewayMCPTool(toolName, len(w.host.project.Actions) > 0) {
		w.mu.Unlock()
		w.replyAsync(id, args{"action": "accept"}, false)
		return
	}
	if len(w.permissions) >= 128 {
		w.mu.Unlock()
		w.replyAsync(id, args{"action": "decline"}, false)
		return
	}
	for _, existing := range w.permissions {
		if bytes.Equal(existing.rpcID, id) {
			w.mu.Unlock()
			return
		}
	}
	key := core.NewID()
	w.permissions[key] = codexPermission{
		rpcID: id,
		allow: args{"action": "accept"},
		deny:  args{"action": "decline"},
	}
	w.mu.Unlock()
	label := serverName
	if toolName != "" {
		if label != "" {
			label += "/" + toolName
		} else {
			label = toolName
		}
	}
	if label == "" {
		label = "mcp_tool_call"
	}
	w.host.emit(core.WorkerEvent{
		Type:  "request",
		Kind:  "permission",
		ID:    key,
		Name:  "Codex MCP · " + label,
		Input: p,
	})
}

func (w *codexWorker) handleUserInputRequest(id json.RawMessage, p args) {
	w.mu.Lock()
	valid := w.turn != nil && !w.stopping && p["threadId"] == w.nativeID && w.turn.id != "" && p["turnId"] == w.turn.id
	if !valid || len(w.questions) >= 32 {
		w.mu.Unlock()
		w.replyAsync(id, args{"answers": args{}}, false)
		return
	}
	rawQuestions := array(p["questions"])
	if len(rawQuestions) == 0 || len(rawQuestions) > 8 {
		w.mu.Unlock()
		w.replyAsync(id, args{"answers": args{}}, false)
		return
	}
	normalized := make([]args, 0, len(rawQuestions))
	idMap := make(map[string]string, len(rawQuestions))
	for _, raw := range rawQuestions {
		q := object(raw)
		qID := text(q["id"])
		qText := strings.TrimSpace(text(q["question"]))
		if qID == "" || qText == "" || idMap[qText] != "" {
			w.mu.Unlock()
			w.replyAsync(id, args{"answers": args{}}, false)
			return
		}
		idMap[qText] = qID
		opts := make([]args, 0)
		for _, rawOpt := range array(q["options"]) {
			opt := object(rawOpt)
			label := strings.TrimSpace(text(opt["label"]))
			if label == "" {
				continue
			}
			opts = append(opts, args{"label": label, "description": text(opt["description"])})
		}
		normalized = append(normalized, args{
			"question": qText,
			"header":   text(q["header"]),
			"options":  opts,
		})
	}
	key := core.NewID()
	w.questions[key] = codexQuestion{rpcID: id, ids: idMap}
	w.mu.Unlock()
	w.host.emit(core.WorkerEvent{
		Type:  "request",
		Kind:  "question",
		ID:    key,
		Name:  "AskUserQuestion",
		Input: args{"questions": normalized},
	})
}

// codexApprovalDetail extracts a bounded human-readable summary from
// item/started for approval cards. Oversized file lists are truncated rather
// than dropped so large edits still reach the maintainer's approval card.
func codexApprovalDetail(item args) args {
	switch item["type"] {
	case "commandExecution":
		command, cwd := text(item["command"]), text(item["cwd"])
		if command == "" {
			return nil
		}
		if len(command) > 3500 {
			command = command[:3500] + "…"
		}
		if len(cwd) > 512 {
			cwd = cwd[:512] + "…"
		}
		return args{"command": command, "cwd": cwd}
	case "fileChange":
		changes := array(item["changes"])
		if len(changes) == 0 {
			return nil
		}
		const maxPaths = 32
		const maxBytes = 4096
		paths := make([]string, 0, min(len(changes), maxPaths))
		total := 0
		truncated := false
		for i, change := range changes {
			if i >= maxPaths {
				truncated = true
				break
			}
			path := text(object(change)["path"])
			if path == "" {
				continue
			}
			if total+len(path) > maxBytes {
				truncated = true
				break
			}
			total += len(path)
			paths = append(paths, path)
		}
		if len(paths) == 0 {
			return args{"totalFiles": len(changes), "truncated": true}
		}
		detail := args{"paths": paths}
		if truncated {
			detail["truncated"] = true
			detail["totalFiles"] = len(changes)
		}
		return detail
	}
	return nil
}
