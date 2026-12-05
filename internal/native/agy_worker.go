package native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

const agyMaxInlineImageBytes = 10 << 20

type agyTurn struct {
	input           string
	textSeg         int
	thinkSeg        int
	segments        []string
	currentSeg      strings.Builder
	outputBytes     int
	compact         bool
	usage           args
	contextWindow   int64
	contextUsed     int64
	haveContextUsed bool
}

func (t *agyTurn) flushSegment() {
	if t.currentSeg.Len() > 0 {
		t.segments = append(t.segments, t.currentSeg.String())
		t.currentSeg.Reset()
		t.textSeg++
	}
}

func (t *agyTurn) finalText() string {
	parts := make([]string, 0, len(t.segments)+1)
	parts = append(parts, t.segments...)
	if t.currentSeg.Len() > 0 {
		parts = append(parts, t.currentSeg.String())
	}
	return strings.Join(parts, "\n\n")
}

type agyPermission struct {
	rpcID       json.RawMessage
	allow, deny args
}

type agyWorker struct {
	*jsonrpcHost
	mu                   sync.Mutex
	nativeID             string
	loadingID            string
	turn                 *agyTurn
	permissions          map[string]agyPermission
	stopping             bool
	modelMu              sync.Mutex
	models               core.NativeModelOptions
	modelOverride        string
	agyModelOption       string
	selectingModel       bool
	desiredMode          string
	observedMode         string
	effectiveMode        string
	supportsImage        bool
	systemPromptAppended bool
	sentInstructions     bool
	availableCommands    map[string]bool
}

// NewAgyWorker starts a private stdio Antigravity ACP process owning one
// session, wired to the gateway's loopback MCP bridge for Feishu tools.
func NewAgyWorker(ctx context.Context, c core.Config, room core.Room, session core.Session, ws core.Workspace, emit func(core.WorkerEvent)) (core.Worker, error) {
	if session.Harness != "agy" {
		return nil, fmt.Errorf("unsupported agy harness %q", session.Harness)
	}
	if session.CCID != "" && !managedNativeID.MatchString(session.CCID) {
		return nil, errors.New("invalid native session ID")
	}
	w := &agyWorker{
		permissions:       make(map[string]agyPermission),
		availableCommands: make(map[string]bool),
	}
	argv := []string{"acp", "--sandbox", "--disable-telemetry"}
	if p, ok := c.Project(room.ProjectID); ok && p.PermissionMode == "bypassPermissions" {
		argv = append(argv, "--dangerously-skip-permissions")
	}
	rpc, readyHandled, err := startJSONRPCHost(ctx, c, room, session, ws, "agy", argv, "2.0", emit, w.inbound)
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
		w.loadingID = ""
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

func agyTargetMode(projectPermissionMode string) string {
	switch projectPermissionMode {
	case "acceptEdits":
		return "accept-edits"
	case "auto":
		return "auto"
	default:
		return "default"
	}
}

func agyGatewayModeName(acpMode string) string {
	switch acpMode {
	case "accept-edits":
		return "acceptEdits"
	case "auto":
		return "auto"
	default:
		return "default"
	}
}

func (w *agyWorker) initialize(ctx context.Context, cwd, saved string) (string, error) {
	initResult, err := w.call(ctx, "initialize", args{
		"protocolVersion":    1,
		"clientCapabilities": args{},
		"clientInfo":         args{"name": "feishu-bot", "version": "1"},
	})
	if err != nil {
		return "", err
	}
	if initResult["protocolVersion"] != float64(1) {
		return "", errors.New("unsupported ACP protocol version")
	}
	caps := object(initResult["agentCapabilities"])
	promptCaps := object(caps["promptCapabilities"])
	supportsImage := truth(promptCaps["image"])
	agMeta := object(object(caps["_meta"])["antigravity"])
	supportsSystemAppend := truth(object(agMeta["systemPrompt"])["append"])

	desiredACPMode := agyTargetMode(w.host.project.PermissionMode)
	w.mu.Lock()
	w.desiredMode = desiredACPMode
	w.supportsImage = supportsImage
	w.mu.Unlock()

	mcpServers := []args{
		{
			"type": "http",
			"name": "gateway",
			"url":  w.bridge.url,
			"headers": []args{
				{"name": "Authorization", "value": "Bearer " + w.bridge.token},
			},
		},
	}
	params := args{"cwd": cwd, "mcpServers": mcpServers}
	if supportsSystemAppend && w.instructions != "" {
		params["_meta"] = args{
			"antigravity": args{
				"systemPrompt": args{"append": w.instructions},
			},
		}
		w.mu.Lock()
		w.systemPromptAppended = true
		w.mu.Unlock()
	}
	method := "session/new"
	if saved != "" {
		if !truth(caps["loadSession"]) && !truth(caps["load_session"]) {
			return "", errors.New("agy does not advertise session/load; cannot restore the saved session")
		}
		method = "session/load"
		params["sessionId"] = saved
		// Capture config_option_update / available_commands_update during
		// session/load while ignoring replayed conversation messages.
		w.mu.Lock()
		w.loadingID = saved
		w.mu.Unlock()
	}
	result, err := w.call(ctx, method, params)
	if err != nil {
		return "", err
	}
	id := text(result["sessionId"])
	// ACP load may acknowledge the requested ID with an empty result object.
	if saved != "" && id == "" {
		id = saved
	}
	if !managedNativeID.MatchString(id) || (saved != "" && id != saved) {
		return "", errors.New("native harness returned an invalid or different session ID; original mapping retained")
	}
	if options, key, ok := agyModelOptions(result); ok {
		w.mu.Lock()
		w.models = options
		w.agyModelOption = key
		w.mu.Unlock()
	}
	if err := w.ensureAgyMode(ctx, id, result, desiredACPMode); err != nil {
		return "", err
	}
	if saved != "" {
		// Resumed sessions already had instructions on their initial turn when
		// systemPrompt.append is unavailable; avoid re-injecting on resume.
		w.mu.Lock()
		w.sentInstructions = true
		w.mu.Unlock()
	}
	if w.host.session.HarnessModel != "" {
		if err := w.setAgyModel(ctx, id, w.host.session.HarnessModel); err != nil {
			return "", err
		}
		w.mu.Lock()
		w.modelOverride = w.host.session.HarnessModel
		w.mu.Unlock()
	}
	w.mu.Lock()
	if w.host.project.PermissionMode == "bypassPermissions" {
		w.effectiveMode = "bypassPermissions"
	} else {
		w.effectiveMode = agyGatewayModeName(desiredACPMode)
	}
	w.mu.Unlock()
	return id, nil
}

func agyConfigMode(result args) string {
	for _, raw := range array(result["configOptions"]) {
		opt := object(raw)
		if opt["id"] == "mode" {
			return text(opt["currentValue"])
		}
	}
	return ""
}

func (w *agyWorker) ensureAgyMode(ctx context.Context, id string, result args, desired string) error {
	mode := text(object(result["modes"])["currentModeId"])
	option := agyConfigMode(result)
	if mode == "" && option == "" {
		w.mu.Lock()
		mode = w.observedMode
		w.mu.Unlock()
	}
	if (mode == desired || option == desired) && (mode == "" || mode == desired) && (option == "" || option == desired) {
		return nil
	}
	updated, err := w.call(ctx, "session/set_config_option", args{
		"sessionId": id,
		"configId":  "mode",
		"value":     desired,
	})
	if err != nil {
		return err
	}
	if options, key, ok := agyModelOptions(updated); ok {
		w.mu.Lock()
		w.models = options
		w.agyModelOption = key
		w.mu.Unlock()
	}
	if got := agyConfigMode(updated); got != desired {
		return fmt.Errorf("agy did not confirm %s permission mode (got %q)", desired, got)
	}
	return nil
}

// ACP configOptions exposes model choice separately from thinking level.
// Older implementations only return models.availableModels.
func agyModelOptions(result args) (core.NativeModelOptions, string, bool) {
	for _, raw := range array(result["configOptions"]) {
		option := object(raw)
		key := text(option["id"])
		if key == "" || (key != "model" && option["category"] != "model") {
			continue
		}
		list := core.NativeModelOptions{Current: text(option["currentValue"])}
		seen := map[string]bool{}
		add := func(row args) {
			id := text(row["value"])
			if core.ValidModelIdentifier(id) && !seen[id] {
				seen[id] = true
				list.IDs = append(list.IDs, id)
			}
		}
		for _, entry := range array(option["options"]) {
			row := object(entry)
			add(row)
			for _, member := range array(row["options"]) {
				add(object(member))
			}
		}
		return list, key, true
	}
	models := object(result["models"])
	if models == nil {
		return core.NativeModelOptions{}, "", false
	}
	list := core.NativeModelOptions{Current: text(models["currentModelId"])}
	seen := map[string]bool{}
	for _, raw := range array(models["availableModels"]) {
		id := text(object(raw)["modelId"])
		if core.ValidModelIdentifier(id) && !seen[id] {
			seen[id] = true
			list.IDs = append(list.IDs, id)
		}
	}
	return list, "", true
}

func (w *agyWorker) NativeModels(ctx context.Context) (core.NativeModelOptions, error) {
	if err := ctx.Err(); err != nil {
		return core.NativeModelOptions{}, err
	}
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return core.NativeModelOptions{}, errWorkerUnavailable
	}
	options := w.models
	options.IDs = slices.Clone(options.IDs)
	w.mu.Unlock()
	if !core.ValidModelIdentifier(options.Current) || len(options.IDs) == 0 {
		return core.NativeModelOptions{}, errors.New("native CLI did not provide a current model and a selectable model list")
	}
	return options, nil
}

func (w *agyWorker) SelectNativeModel(ctx context.Context, id string) error {
	if !core.ValidModelIdentifier(id) {
		return errors.New("invalid native model ID")
	}
	ctx, cancel := context.WithTimeout(ctx, modelControlTimeout)
	defer cancel()
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	w.mu.Lock()
	if w.stopping || w.turn != nil || w.host.ctx.Err() != nil {
		w.mu.Unlock()
		return errors.New("model selection requires an idle native session")
	}
	nativeID := w.nativeID
	w.mu.Unlock()
	options, err := w.NativeModels(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(options.IDs, id) {
		return errors.New("model is not in the CLI's available options")
	}
	if options.Current != id {
		w.mu.Lock()
		w.selectingModel = true
		w.mu.Unlock()
		defer func() {
			w.mu.Lock()
			w.selectingModel = false
			w.mu.Unlock()
		}()
		if err = w.setAgyModel(ctx, nativeID, id); err != nil {
			// A written control with a lost reply may already have changed the
			// native model. Only a fresh worker can restore the recorded choice.
			w.host.beginStop()
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || w.host.ctx.Err() != nil {
		return errWorkerUnavailable
	}
	w.models.Current = id
	w.modelOverride = id
	return nil
}

func (w *agyWorker) setAgyModel(ctx context.Context, session, id string) error {
	w.mu.Lock()
	options := w.models
	key := w.agyModelOption
	w.mu.Unlock()
	if !slices.Contains(options.IDs, id) {
		return errors.New("saved model is unavailable for this Antigravity session")
	}
	if options.Current == id {
		return nil
	}
	if key == "" {
		if _, err := w.call(ctx, "session/set_model", args{"sessionId": session, "modelId": id}); err != nil {
			return err
		}
		w.mu.Lock()
		w.models.Current = id
		w.mu.Unlock()
		return nil
	}
	reply, err := w.call(ctx, "session/set_config_option", args{"sessionId": session, "configId": key, "value": id})
	if err != nil {
		return err
	}
	next, selectedKey, ok := agyModelOptions(reply)
	if !ok || selectedKey != key || next.Current != id || !slices.Contains(next.IDs, id) {
		return errors.New("Antigravity did not confirm the selected model")
	}
	w.mu.Lock()
	w.models = next
	w.mu.Unlock()
	return nil
}

func (w *agyWorker) buildPromptBlocks(d core.Delivery, includeInstructions, supportsImage bool) ([]args, error) {
	if d.Command != nil && d.Command.Name == "compact" {
		cmd := "/compact"
		if strings.TrimSpace(d.Command.Instructions) != "" {
			cmd += " " + strings.TrimSpace(d.Command.Instructions)
		}
		return []args{{"type": "text", "text": cmd}}, nil
	}
	prompt, err := buildTurnEnvelope(d)
	if err != nil {
		return nil, err
	}
	if includeInstructions && w.instructions != "" {
		prompt = w.instructions + "\n\n" + prompt
	}
	blocks := []args{{"type": "text", "text": prompt}}
	if !supportsImage {
		return blocks, nil
	}
	seen := map[string]bool{}
	for _, att := range collectDeliveryAttachments(d) {
		if att.Path == "" || seen[att.Path] {
			continue
		}
		seen[att.Path] = true
		kind, mime := attachmentMediaType(att.Path, att.Name)
		if kind != "image" || mime == "" {
			continue
		}
		info, err := os.Stat(att.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > agyMaxInlineImageBytes {
			continue
		}
		data, err := os.ReadFile(att.Path)
		if err != nil {
			continue
		}
		blocks = append(blocks, args{
			"type":     "image",
			"mimeType": mime,
			"data":     base64.StdEncoding.EncodeToString(data),
		})
	}
	return blocks, nil
}

func (w *agyWorker) Send(ctx context.Context, d core.Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.UUID == "" {
		return errors.New("native input UUID required")
	}
	if d.Command != nil && d.Command.Name != "compact" {
		return fmt.Errorf("unsupported agy command %q", d.Command.Name)
	}
	if d.SupplementTo != "" {
		w.host.emit(core.WorkerEvent{Type: "input_rejected", UUID: d.UUID, Reason: "foreground_ended"})
		return nil
	}
	w.modelMu.Lock()
	defer w.modelMu.Unlock()
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil || w.turn != nil {
		w.mu.Unlock()
		return errors.New("native harness is unavailable or already running a turn")
	}
	includeInstructions := !w.systemPromptAppended && !w.sentInstructions
	supportsImage := w.supportsImage
	id := w.nativeID
	w.mu.Unlock()

	blocks, err := w.buildPromptBlocks(d, includeInstructions, supportsImage)
	if err != nil {
		return err
	}
	isCompact := d.Command != nil && d.Command.Name == "compact"
	turn := &agyTurn{input: d.UUID, compact: isCompact}
	w.mu.Lock()
	if w.stopping || w.host.ctx.Err() != nil || w.turn != nil {
		w.mu.Unlock()
		return errors.New("native harness is unavailable or already running a turn")
	}
	w.turn = turn
	if includeInstructions && !isCompact {
		w.sentInstructions = true
	}
	w.mu.Unlock()

	w.host.emit(core.WorkerEvent{Type: "accepted", UUID: d.UUID})
	if isCompact {
		w.host.emit(core.WorkerEvent{Type: "compaction", Phase: "start", Trigger: "manual"})
	}
	err = w.request(ctx, "session/prompt", args{"sessionId": id, "prompt": blocks}, func(f rpcFrame) {
		w.promptReply(turn, f)
	})
	if err != nil {
		w.mu.Lock()
		if w.turn == turn {
			w.turn = nil
			w.reportIdleLocked()
		}
		w.mu.Unlock()
	}
	return err
}

func (w *agyWorker) Rename(context.Context, string) error {
	return &core.ControlFailure{State: core.ControlNotSent, Err: errors.New("native title changes are not supported by ACP")}
}

func (w *agyWorker) Stop(ctx context.Context) error {
	w.mu.Lock()
	first := !w.stopping
	w.stopping = true
	id := w.nativeID
	active := w.turn != nil
	w.mu.Unlock()
	if first && active && w.host.ctx.Err() == nil {
		short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_ = w.write(short, args{"method": "session/cancel", "params": args{"sessionId": id}})
		cancel()
	}
	return w.closeAndStop(ctx)
}

func (w *agyWorker) Respond(ctx context.Context, id string, value core.Args) error {
	w.mu.Lock()
	perm, ok := w.permissions[id]
	if ok {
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
		short, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		err := w.write(short, args{"id": perm.rpcID, "result": result})
		if err != nil && w.host.ctx.Err() == nil {
			w.host.fail("agy approval delivery is unconfirmed", nil)
		}
		return err
	}
	w.mu.Unlock()
	// Delegate MCP tool requests (history, attachment, send_file, action, mention_bot).
	if handled, err := w.respondHostRequest(ctx, id, value); handled {
		return err
	}
	return errors.New("native approval has expired")
}

func (w *agyWorker) inbound(f rpcFrame) {
	if len(f.ID) != 0 {
		w.serverRequest(f)
	} else {
		w.notification(f)
	}
}

func (w *agyWorker) promptReply(turn *agyTurn, frame rpcFrame) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.turn != turn || w.stopping {
		return
	}
	if frame.Error != nil {
		w.finishLocked(false, fmt.Sprintf("agy rejected this request (RPC %d).", frame.Error.Code))
		return
	}
	var result args
	if json.Unmarshal(frame.Result, &result) != nil || result == nil {
		w.host.fail("agy returned an invalid turn response", nil)
		return
	}
	w.extractPromptUsageLocked(result)
	reason := text(result["stopReason"])
	if reason == "end_turn" {
		w.host.emit(core.WorkerEvent{Type: "consumed", UUID: turn.input})
		answer := turn.finalText()
		if turn.compact && strings.TrimSpace(answer) == "" {
			answer = "上下文已整理。"
		}
		w.finishLocked(true, answer)
		return
	}
	w.finishLocked(false, "Antigravity did not complete the turn ("+safeStopReason(reason)+").")
}

func (w *agyWorker) extractPromptUsageLocked(result args) {
	if w.turn == nil || result == nil {
		return
	}
	raw := object(result["usage"])
	if raw == nil {
		raw = object(object(result["_meta"])["usage"])
	}
	if raw == nil {
		return
	}
	usage := args{}
	copyCount := func(dst string, keys ...string) {
		for _, k := range keys {
			if n, ok := count(raw[k]); ok && n >= 0 {
				usage[dst] = n
				return
			}
		}
	}
	copyCount("input_tokens", "inputTokens", "input_tokens", "promptTokens", "prompt_tokens")
	copyCount("output_tokens", "outputTokens", "output_tokens", "completionTokens", "completion_tokens")
	copyCount("cache_read_input_tokens", "cachedReadTokens", "cache_read_input_tokens", "cachedInputTokens")
	copyCount("cache_creation_input_tokens", "cachedWriteTokens", "cache_creation_input_tokens")
	copyCount("reasoning_output_tokens", "thoughtTokens", "reasoning_output_tokens")
	if len(usage) > 0 {
		w.turn.usage = usage
	}
}

func safeStopReason(reason string) string {
	switch reason {
	case "max_tokens", "max_turn_requests", "refusal", "cancelled":
		return reason
	}
	return "unknown stop reason"
}

func (w *agyWorker) reportIdleLocked() {
	zero := 0
	w.host.emit(core.WorkerEvent{Type: "activity", State: "idle", Background: &zero})
}

func (w *agyWorker) finishLocked(ok bool, message string) {
	t := w.turn
	w.turn = nil
	clear(w.permissions)
	model := w.models.Current
	w.reportIdleLocked()
	if t.compact {
		w.host.emit(core.WorkerEvent{Type: "compaction", Phase: "end", Trigger: "manual"})
	}
	ev := core.WorkerEvent{
		Type:        "result",
		UUID:        t.input,
		UUIDs:       []string{t.input},
		ReplyToUUID: t.input,
		Source:      "foreground",
		Success:     ok,
		Text:        message,
		ResultID:    t.input,
	}
	if t.compact {
		ev.Compact = "manual"
	}
	if model != "" {
		ev.Models = []string{model}
	}
	if len(t.usage) > 0 {
		ev.Usage = t.usage
	}
	ctxInfo := args{}
	if t.haveContextUsed {
		ctxInfo["inputTokens"] = t.contextUsed
	}
	if t.contextWindow > 0 {
		ctxInfo["windowTokens"] = t.contextWindow
	}
	if len(ctxInfo) > 0 {
		ev.Context = ctxInfo
	}
	w.host.emit(ev)
}

func (w *agyWorker) notification(f rpcFrame) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping || f.Method != "session/update" {
		return
	}
	p := f.Params
	sessionID := text(p["sessionId"])
	loading := w.nativeID == "" && w.loadingID != "" && sessionID == w.loadingID
	if !loading && (w.nativeID == "" || sessionID != w.nativeID) {
		return
	}
	update := object(p["update"])
	if update == nil {
		return
	}
	kind := text(update["sessionUpdate"])
	switch kind {
	case "current_mode_update":
		cur := text(update["currentModeId"])
		if cur != "" {
			w.observedMode = cur
		}
		if !loading && w.desiredMode != "" && cur != w.desiredMode {
			w.host.fail("agy changed the required permission mode", nil)
			return
		}
		return
	case "config_option_update":
		if options, key, ok := agyModelOptions(update); ok {
			w.models = options
			w.agyModelOption = key
			if !loading && w.modelOverride != "" && !w.selectingModel && options.Current != w.modelOverride {
				w.host.fail("agy changed the selected model", nil)
				return
			}
		}
		if mode := agyConfigMode(update); mode != "" {
			w.observedMode = mode
			if !loading && w.desiredMode != "" && mode != w.desiredMode {
				w.host.fail("agy changed the required permission mode", nil)
				return
			}
		}
		return
	case "available_commands_update":
		cmds := make(map[string]bool)
		for _, raw := range array(update["availableCommands"]) {
			if name := strings.TrimSpace(text(object(raw)["name"])); name != "" {
				cmds[name] = true
			}
		}
		w.availableCommands = cmds
		return
	case "usage_update":
		if w.turn != nil {
			if size, ok := count(update["size"]); ok && size > 0 {
				w.turn.contextWindow = size
			}
			if used, ok := count(update["used"]); ok && used > 0 {
				w.turn.contextUsed = used
				w.turn.haveContextUsed = true
			}
		}
		return
	}
	// Ignore replayed history chunks during session/load or when no turn is active.
	t := w.turn
	if loading || t == nil {
		return
	}
	switch kind {
	case "agent_message_chunk":
		content := object(update["content"])
		if content["type"] == "text" {
			delta := text(content["text"])
			if delta == "" {
				return
			}
			t.outputBytes += len(delta)
			if t.outputBytes > maxTurnOutputBytes {
				w.host.fail("agy turn output exceeded the adapter budget", nil)
				return
			}
			t.currentSeg.WriteString(delta)
			blockID := fmt.Sprintf("%s:%d", t.input, t.textSeg)
			w.host.emit(core.WorkerEvent{
				Type:    "text",
				Source:  "foreground",
				TurnID:  t.input,
				BlockID: blockID,
				Text:    delta,
				Partial: true,
			})
		}
	case "agent_thought_chunk":
		content := object(update["content"])
		if content["type"] == "text" {
			delta := text(content["text"])
			if delta == "" {
				return
			}
			t.outputBytes += len(delta)
			if t.outputBytes > maxTurnOutputBytes {
				w.host.fail("agy turn output exceeded the adapter budget", nil)
				return
			}
			blockID := fmt.Sprintf("%s:think:%d", t.input, t.thinkSeg)
			w.host.emit(core.WorkerEvent{
				Type:    "thinking",
				Source:  "foreground",
				TurnID:  t.input,
				BlockID: blockID,
				Text:    delta,
				Partial: true,
			})
		}
	case "tool_call":
		// Separate assistant text spoken before vs after a tool execution.
		t.flushSegment()
		t.thinkSeg++
		toolID := text(update["toolCallId"])
		toolName := strings.TrimSpace(text(update["title"]))
		if toolName == "" {
			toolName = text(update["kind"])
		}
		if toolID != "" {
			w.host.emit(core.WorkerEvent{Type: "activity", Phase: "tool_start", Tool: toolName, ToolUseID: toolID})
		}
	case "tool_call_update":
		status := text(update["status"])
		toolID := text(update["toolCallId"])
		if toolID != "" && (status == "completed" || status == "failed") {
			w.host.emit(core.WorkerEvent{Type: "activity", Phase: "tool_end", ToolUseID: toolID})
		}
	}
}

func (w *agyWorker) serverRequest(f rpcFrame) {
	id, ok := validateRPCRequestID(f.ID)
	if !ok {
		w.host.fail("agy supplied an invalid RPC request ID", nil)
		return
	}
	if f.Method != "session/request_permission" {
		w.replyAsync(id, args{"code": -32601, "message": "unsupported client method"}, true)
		return
	}
	p := f.Params
	w.mu.Lock()
	valid := w.turn != nil && !w.stopping && p["sessionId"] == w.nativeID
	perm := agyPermission{
		rpcID: id,
		deny:  args{"outcome": args{"outcome": "cancelled"}},
	}
	for _, raw := range array(p["options"]) {
		opt := object(raw)
		optionID := text(opt["optionId"])
		if optionID == "" {
			continue
		}
		switch opt["kind"] {
		case "allow_once":
			perm.allow = args{"outcome": args{"outcome": "selected", "optionId": optionID}}
		case "reject_once":
			perm.deny = args{"outcome": args{"outcome": "selected", "optionId": optionID}}
		}
	}
	toolCall := object(p["toolCall"])
	title := strings.TrimSpace(text(toolCall["title"]))
	if title == "" {
		title = strings.TrimSpace(text(toolCall["kind"]))
	}
	if title == "" {
		title = strings.TrimSpace(text(toolCall["toolCallId"]))
	}
	if title == "" {
		title = "工具调用"
	}
	if !valid || perm.allow == nil || len(w.permissions) >= 128 {
		w.mu.Unlock()
		w.replyAsync(id, perm.deny, false)
		return
	}
	if w.bridge != nil {
		if toolName := strings.TrimSpace(text(toolCall["name"])); strings.HasPrefix(toolName, "mcp_gateway_") && isGatewayMCPTool(strings.TrimPrefix(toolName, "mcp_gateway_"), len(w.host.project.Actions) > 0) {
			w.mu.Unlock()
			w.replyAsync(id, perm.allow, false)
			return
		}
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
		Name:  "Antigravity · " + title,
		Input: toolCall,
	})
}
