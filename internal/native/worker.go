// Package native implements Claude Code's persistent, bidirectional stream-json
// host protocol. Production does not load the TypeScript Agent SDK or Node.
// Protocol behavior is contract-tested against native Claude Code 2.1.321 (the
// version shipped by the pinned Agent SDK 0.3.321).
package native

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sean2077/feishu-bot/internal/config"
	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

const maxFrameBytes = 2 * 1024 * 1024

var modelName = regexp.MustCompile(`^[a-zA-Z0-9_.:/-]{1,200}$`)

type compactState struct {
	uuid string
	ran  bool
}
type worker struct {
	config                 core.Config
	project                core.Project
	room                   core.Room
	session                core.Session
	workspace              core.Workspace
	projectPrompt          string
	scopeOnce              sync.Once
	scope                  nativeFileScope
	scopeErr               error
	log                    core.Logger
	secrets                []string
	contextMu              sync.RWMutex
	contextFn              func() *core.RequestContext
	taintFn                func() bool
	ctx                    context.Context
	cancel                 context.CancelFunc
	cmd                    *exec.Cmd
	tree                   *processTree
	stdin                  io.WriteCloser
	stdout, stderr         *os.File
	writer                 *frameWriter
	hostMu                 sync.Mutex
	hostRequests           map[string]chan string
	mu                     sync.Mutex
	known                  map[string]bool
	compact                *compactState
	output                 *nativeOutput
	snapshot               contextSnapshot
	models                 []string
	modelSet               map[string]bool
	requests               map[string]chan args
	controls               map[string]context.CancelFunc
	controlSeen            map[string]bool
	controlOrder           []string
	pending                chan args
	initialized            chan struct{}
	initOnce               sync.Once
	initID                 string
	events                 chan core.WorkerEvent
	eventsDone             chan struct{}
	exited, done           chan struct{}
	stdoutDone, stderrDone chan struct{}
	cleanupOnce            sync.Once
	cleanupDone            chan struct{}
	cleanupErr             error
	stopOnce               sync.Once
	errorOnce              sync.Once
	settings               string
	relay                  *actionRelay
	started                time.Time
	exiting                bool
	readyReported          bool
	diagMu                 sync.Mutex
	stopReason             string
	turnActive             bool
	autoMu                 sync.Mutex
	autoCandidates         []autoCandidate
}

type autoCandidate struct {
	toolUseID, phase, reason string
}

// SetStopReason records the host's stop intent before Stop is called so the
// exit log can distinguish idle reclamation from an unexpected crash.
func (w *worker) SetStopReason(reason string) {
	w.diagMu.Lock()
	w.stopReason = reason
	w.diagMu.Unlock()
}

// SetTurnActive lets the host mark whether a turn is still in progress when
// the native process exits.
func (w *worker) SetTurnActive(active bool) {
	w.diagMu.Lock()
	w.turnActive = active
	w.diagMu.Unlock()
}

func (w *worker) exitDiagnostics() (string, bool) {
	w.diagMu.Lock()
	defer w.diagMu.Unlock()
	reason := w.stopReason
	if reason == "" {
		reason = "crash"
	}
	return reason, w.turnActive
}

// exitLogArgs identifies the exited native process when several workers run at
// once. Room keys are included only when the host supplied one.
func (w *worker) exitLogArgs(code int, reason string, inTurn bool) args {
	detail := args{"code": code, "reason": reason, "inTurn": inTurn, "session": w.session.ID}
	if w.room.Key != "" {
		detail["room"] = w.room.Key
	}
	return detail
}

// workerConfig resolves the model profile for a launch. The deployment owns the
// model unless the launch must inherit the terminal's native configuration (see
// nativeModelLaunch); that flag is resolved by the gateway for adopted topics.
func workerConfig(c core.Config, project core.Project, session core.Session) (core.Config, error) {
	selected, _, err := config.ResolveProjectModel(c, project, session.Profile)
	if err != nil {
		return core.Config{}, err
	}
	return selected, nil
}

// nativeModelLaunch reports whether this process must start from the Claude
// Code configuration the user's terminal owns: its model, effort setting and
// credential. The gateway never injects its own model environment in that case,
// so a resumed adopted session behaves exactly like the local one.
func nativeModelLaunch(project core.Project, session core.Session) bool {
	return session.NativeModel && project.NativeConfig == "inherit"
}

// NewFactory selects the native protocol bound to each admitted
// conversation. Workspace policy and lifecycle admission remain in the host.
func NewFactory(c core.Config, log core.Logger) core.WorkerFactory {
	if log == nil {
		log = func(string, core.Args) {}
	}
	return func(ctx context.Context, room core.Room, session core.Session, workspace core.Workspace, onEvent func(core.WorkerEvent)) (core.Worker, error) {
		project, ok := c.Project(room.ProjectID)
		if !ok {
			return nil, fmt.Errorf("unknown conversation project")
		}
		harness := session.Harness
		if harness == "" {
			harness = "claude"
		}
		if !project.AllowsHarness(harness) {
			return nil, fmt.Errorf("后端 %s 未在项目中启用", harness)
		}
		if harness != "claude" {
			return NewHarnessWorker(ctx, c, room, session, workspace, onEvent)
		}
		c, err := workerConfig(c, project, session)
		if err != nil {
			return nil, err
		}
		nativeModel := nativeModelLaunch(project, session)
		var token string
		var headers map[string]string
		if !nativeModel {
			token = os.Getenv(c.Model.TokenEnv)
			if token == "" {
				return nil, fmt.Errorf("missing model credential %s", c.Model.TokenEnv)
			}
			if c.Model.BaseURL == "" {
				return nil, fmt.Errorf("missing model endpoint")
			}
			headers, err = config.ModelHeaders(c)
			if err != nil {
				return nil, err
			}
		}
		workerCtx, cancel := context.WithCancel(ctx)
		queueLimit := c.Limits.InboxPerRoom
		if queueLimit <= 0 {
			queueLimit = 128
		}
		if queueLimit > 128 {
			queueLimit = 128
		}
		w := &worker{config: c, project: project, room: room, session: session, workspace: workspace, log: log, secrets: config.Secrets(c), ctx: workerCtx, cancel: cancel, known: map[string]bool{}, modelSet: map[string]bool{}, requests: map[string]chan args{}, controls: map[string]context.CancelFunc{}, controlSeen: map[string]bool{}, pending: make(chan args, queueLimit), initialized: make(chan struct{}), events: make(chan core.WorkerEvent, 256), eventsDone: make(chan struct{}), exited: make(chan struct{}), done: make(chan struct{}), stdoutDone: make(chan struct{}), stderrDone: make(chan struct{}), cleanupDone: make(chan struct{}), started: time.Now(), initID: core.NewID()}
		prompt, promptReason := loadProjectPrompt(project, workspace)
		w.projectPrompt = prompt
		if promptReason != "" {
			w.emit(core.WorkerEvent{Type: "project_prompt_unavailable", Reason: promptReason})
		}
		w.output = newOutput(func(id string) bool { return w.known[id] })
		if _, err := w.fileScope(); err != nil {
			cancel()
			return nil, err
		}
		var modelEnv map[string]string
		if !nativeModel {
			modelEnv = modelEnvironment(c, token, headers, project.PermissionMode == "auto")
		}
		var projectSettings *config.ProjectSettings
		if project.SettingsFile != "" {
			loaded, loadErr := config.LoadProjectSettings(c, project)
			if loadErr != nil {
				cancel()
				return nil, loadErr
			}
			projectSettings = &loaded
		}
		settingsArg := ""
		if nativeModel && strings.TrimSpace(session.NativeSettings) != "" {
			// Use the terminal's own settings file directly. It stays the
			// user's file, so the worker never treats it as a temporary one.
			settingsArg = session.NativeSettings
		} else {
			w.settings, err = privateSettings(workspace, project, modelEnv, projectSettings)
			if err != nil {
				cancel()
				return nil, err
			}
			settingsArg = w.settings
		}
		rollback := func() {
			cancel()
			if w.relay != nil {
				w.relay.close()
			}
			if w.settings != "" {
				_ = os.Remove(w.settings)
			}
		}
		env := Environment(workspace, project, c.AppSecretEnv)
		if nativeModel {
			// The inherited user configuration owns model, effort and credential;
			// shell variables must not override them on this launch.
			for key := range env {
				upper := strings.ToUpper(key)
				if strings.HasPrefix(upper, "ANTHROPIC_") || upper == "CLAUDE_CODE_EFFORT_LEVEL" || upper == "CLAUDE_CODE_SUBAGENT_MODEL" {
					delete(env, key)
				}
			}
		}
		for key, value := range modelEnv {
			env[key] = value
		}
		delete(env, "ANTHROPIC_API_KEY")
		if nativeModel && session.NativeEffort != "" {
			env["CLAUDE_CODE_EFFORT_LEVEL"] = session.NativeEffort
		}
		// The native CLI selects its programmatic entrypoint from this marker.
		env["CLAUDE_CODE_ENTRYPOINT"] = "sdk-go"
		w.relay, err = startActionRelay(workerCtx, project.Actions, func(ctx context.Context, name string, input args) args { return w.ask(ctx, "action", name, input) }, w.requestContext)
		if err != nil {
			rollback()
			return nil, err
		}
		client, err := os.Executable()
		if err != nil {
			rollback()
			return nil, err
		}
		env["FEISHU_ACTION_URL"] = w.relay.url
		env["FEISHU_ACTION_TOKEN"] = w.relay.token
		env["FEISHU_ACTION_CLIENT"] = client
		w.secrets = append(w.secrets, w.relay.token)
		executable := c.Runtime.ClaudeExecutable
		if executable == "" {
			executable = "claude"
		}
		w.cmd = exec.Command(executable, launchArgs(c, project, session, workspace, settingsArg)...)
		w.cmd.Dir = workspace.Work
		w.cmd.Env = environmentList(env)
		w.hostRequests = make(map[string]chan string)
		if err = w.startTransport("Claude", onEvent, w.readFrames); err != nil {
			rollback()
			return nil, err
		}
		go w.pumpInputs()
		go func() {
			timer := time.NewTimer(30 * time.Second)
			defer timer.Stop()
			select {
			case <-w.initialized:
			case <-w.ctx.Done():
			case <-timer.C:
				w.fail("Claude native initialization timed out", nil)
			}
		}()
		if err = w.write(args{"type": "control_request", "request_id": w.initID, "request": initialization(project, c.Limits.ApprovalMS, w.projectPrompt, w.historyChatNames())}); err != nil {
			w.fail("Claude initialization write failed", err)
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer stopCancel()
			stopErr := w.Stop(stopCtx)
			drainErr := w.WaitEvents(stopCtx)
			if stopErr != nil || drainErr != nil {
				return nil, errors.Join(err, process.ErrUnconfirmed, stopErr, drainErr)
			}
			return nil, err
		}
		return w, nil
	}
}

// startTransport connects the native child to bounded, serialized I/O and owns
// its process tree until final events have drained. Each wire protocol supplies
// its own stdout reader.
func (w *worker) startTransport(name string, onEvent func(core.WorkerEvent), readFrames func()) error {
	var err error
	prepareProcess(w.cmd)
	w.stdin, err = w.cmd.StdinPipe()
	if err != nil {
		return err
	}
	var stdoutWrite, stderrWrite *os.File
	w.stdout, stdoutWrite, err = os.Pipe()
	if err != nil {
		_ = w.stdin.Close()
		return err
	}
	w.stderr, stderrWrite, err = os.Pipe()
	if err != nil {
		_ = stdoutWrite.Close()
		_ = w.stdout.Close()
		_ = w.stdin.Close()
		return err
	}
	w.cmd.Stdout = stdoutWrite
	w.cmd.Stderr = stderrWrite
	if err = w.cmd.Start(); err != nil {
		_ = stdoutWrite.Close()
		_ = stderrWrite.Close()
		_ = w.stdout.Close()
		_ = w.stderr.Close()
		_ = w.stdin.Close()
		return fmt.Errorf("start %s native executable: %w", name, err)
	}
	_ = stdoutWrite.Close()
	_ = stderrWrite.Close()
	w.tree, err = attachProcess(w.cmd)
	if err != nil {
		_ = w.cmd.Process.Kill()
		_ = w.cmd.Wait()
		_ = w.stdout.Close()
		_ = w.stderr.Close()
		_ = w.stdin.Close()
		// The root is reaped, but registration failed before descendant ownership
		// could be verified. Do not free the conversation/deployment lock.
		if onEvent != nil {
			confirmed := false
			onEvent(core.WorkerEvent{Type: "exit", CleanupConfirmed: &confirmed})
		}
		return err
	}
	go func() {
		defer close(w.eventsDone)
		for event := range w.events {
			if onEvent != nil {
				onEvent(event)
			}
			if event.Type == "exit" {
				return
			}
		}
	}()
	w.writer = newFrameWriter(w.ctx, w.stdin)
	go readFrames()
	go w.readStderr()
	go w.waitProcess()
	go func() { <-w.ctx.Done(); w.beginStop() }()
	return nil
}

func (w *worker) emit(event core.WorkerEvent) {
	select {
	case w.events <- event:
	case <-w.eventsDone:
	}
}

// SetRequestContext binds the gateway's live slot context to this worker's
// read-only loopback endpoint. The gateway sets it immediately after creation.
func (w *worker) SetRequestContext(fn func() *core.RequestContext) {
	w.contextMu.Lock()
	w.contextFn = fn
	w.contextMu.Unlock()
}

// SetTaintCheck installs the gateway's live turn-taint query. The callback is
// read for every PreToolUse, including tools started by background work after
// the turn that read another conversation has ended.
func (w *worker) SetTaintCheck(fn func() bool) {
	w.contextMu.Lock()
	w.taintFn = fn
	w.contextMu.Unlock()
}

func (w *worker) tainted() bool {
	w.contextMu.RLock()
	fn := w.taintFn
	w.contextMu.RUnlock()
	return fn != nil && fn()
}

// historyChatNames lists only the configured DM names. Chat IDs stay in tool
// results and are never added to the system prompt.
func (w *worker) historyChatNames() []string {
	if w.room.DMUser == "" {
		return nil
	}
	chats := w.config.HistoryChats(w.room.DMUser)
	names := make([]string, 0, len(chats))
	for _, h := range chats {
		names = append(names, h.Name)
	}
	return names
}

func (w *worker) requestContext() *core.RequestContext {
	w.contextMu.RLock()
	fn := w.contextFn
	w.contextMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}
func (w *worker) write(value args) error {
	_, err := w.writeContext(w.ctx, value)
	return err
}
func (w *worker) writeContext(ctx context.Context, value args) (bool, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	if len(data) > maxFrameBytes {
		return false, fmt.Errorf("native protocol frame too large")
	}
	data = append(data, '\n')
	if w.writer == nil {
		return false, errWorkerUnavailable
	}
	return w.writer.write(ctx, data)
}
func (w *worker) Send(ctx context.Context, d core.Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.UUID == "" {
		return fmt.Errorf("native input UUID required")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ctx.Err() != nil || w.exiting {
		return fmt.Errorf("native worker unavailable")
	}
	if d.SupplementTo != "" && !w.known[d.SupplementTo] {
		w.emit(core.WorkerEvent{Type: "input_rejected", UUID: d.UUID, Reason: "foreground_ended"})
		return nil
	}
	if w.known[d.UUID] {
		return fmt.Errorf("duplicate native input UUID")
	}
	if len(w.pending) == cap(w.pending) {
		return fmt.Errorf("native input queue full")
	}
	var content string
	command := d.Command != nil && d.Command.Name == "compact"
	if command {
		if w.compact != nil {
			return fmt.Errorf("compaction already pending")
		}
		content = "/compact"
		if d.Command.Instructions != "" {
			content += " " + d.Command.Instructions
		}
	} else {
		envelope := args{"timezone": core.TimezoneName()}
		if d.PreContext != nil {
			envelope["preContext"] = d.PreContext
		}
		if d.BatchInputs != nil {
			batch := make([]args, 0, len(d.BatchInputs))
			for _, input := range d.BatchInputs {
				item := inputMessageContent(input)
				item["uuid"] = input.UUID
				batch = append(batch, item)
			}
			envelope["imageBatch"] = batch
		} else {
			for key, value := range inputMessageContent(d) {
				envelope[key] = value
			}
		}
		encoded, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		content = string(encoded)
	}
	frame := args{"type": "user", "uuid": d.UUID, "message": args{"role": "user", "content": content}, "parent_tool_use_id": nil, "priority": "next", "origin": args{"kind": "human"}, "client_composed": true}
	if command {
		frame["priority"] = "later"
		delete(frame, "client_composed")
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(encoded) > maxFrameBytes {
		return fmt.Errorf("native input frame too large")
	}
	w.known[d.UUID] = true
	if command {
		w.compact = &compactState{uuid: d.UUID}
	}
	// Acknowledgement precedes the write, so even a very fast local command cannot
	// produce a terminal result before the host observes acceptance.
	w.emit(core.WorkerEvent{Type: "accepted", UUID: d.UUID})
	w.pending <- frame
	return nil
}

func messageLocalTime(m core.Message) core.Message {
	loc, _ := core.LocalZoneInfo()
	return messageLocalTimeIn(loc, m)
}

func messageLocalTimeIn(loc *time.Location, m core.Message) core.Message {
	m.LocalTime = core.LocalTimeIn(loc, m.Time)
	return m
}

func inputMessageContent(d core.Delivery) args {
	loc, _ := core.LocalZoneInfo()
	quote := (*core.Message)(nil)
	if d.Quote != nil {
		q := messageLocalTimeIn(loc, *d.Quote)
		quote = &q
	}
	return args{"trigger": messageLocalTimeIn(loc, d.Message), "background": messagesLocalTimeIn(loc, d.Background), "quote": quote, "attachments": d.Attachments}
}

func messagesLocalTime(messages []core.Message) []core.Message {
	loc, _ := core.LocalZoneInfo()
	return messagesLocalTimeIn(loc, messages)
}

func messagesLocalTimeIn(loc *time.Location, messages []core.Message) []core.Message {
	if messages == nil {
		return nil
	}
	out := make([]core.Message, len(messages))
	for i, m := range messages {
		out[i] = messageLocalTimeIn(loc, m)
	}
	return out
}

func (w *worker) pumpInputs() {
	select {
	case <-w.initialized:
	case <-w.ctx.Done():
		return
	}
	for {
		select {
		case <-w.ctx.Done():
			return
		case input := <-w.pending:
			if err := w.write(input); err != nil {
				w.fail("Claude input write failed", err)
				return
			}
		}
	}
}
func (w *worker) Respond(ctx context.Context, id string, value core.Args) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.mu.Lock()
	ch := w.requests[id]
	if ch != nil {
		delete(w.requests, id)
	}
	w.mu.Unlock()
	if ch != nil {
		if value == nil {
			value = args{}
		}
		ch <- value
	}
	return nil
}
func (w *worker) ask(ctx context.Context, kind, name string, input args) args {
	return w.askEvent(ctx, kind, name, input, false)
}

// askEvent also marks requests that exist only because the current turn read
// another conversation. The gateway uses the flag to show an explicit owner
// approval card instead of the ordinary tool policy.
func (w *worker) askEvent(ctx context.Context, kind, name string, input args, tainted bool) args {
	if ctx.Err() != nil || w.ctx.Err() != nil {
		return args{"approved": false, "error": "cancelled"}
	}
	id := core.NewID()
	ch := make(chan args, 1)
	w.mu.Lock()
	if len(w.requests) >= 128 {
		w.mu.Unlock()
		return args{"approved": false, "error": "too many pending host requests"}
	}
	w.requests[id] = ch
	w.mu.Unlock()
	defer func() { w.mu.Lock(); delete(w.requests, id); w.mu.Unlock() }()
	var expiry <-chan time.Time
	if tainted {
		// The CLI treats a hook timeout as non-blocking. Deny from the worker
		// before that deadline even if the gateway's approval timer is delayed.
		timer := time.NewTimer(time.Duration(w.config.Limits.ApprovalMS+10000) * time.Millisecond)
		defer timer.Stop()
		expiry = timer.C
	}
	w.emit(core.WorkerEvent{Type: "request", ID: id, Kind: kind, Name: name, Input: input, Tainted: tainted})
	select {
	case answer := <-ch:
		return answer
	case <-ctx.Done():
		return args{"approved": false, "error": "cancelled"}
	case <-w.ctx.Done():
		return args{"approved": false, "error": "stopped"}
	case <-expiry:
		return args{"approved": false, "error": "expired"}
	}
}
func (w *worker) readFrames() {
	defer close(w.stdoutDone)
	defer w.stdout.Close()
	scanner := bufio.NewScanner(w.stdout)
	scanner.Buffer(make([]byte, 4096), maxFrameBytes+1)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		if len(line) > maxFrameBytes {
			w.fail("Claude protocol frame too large", nil)
			return
		}
		var event args
		if json.Unmarshal(line, &event) != nil || event == nil {
			w.fail("Claude protocol violation", nil)
			return
		}
		w.handleFrame(event)
	}
	if err := scanner.Err(); err != nil && w.ctx.Err() == nil {
		w.fail("Claude protocol read failed", err)
	}
}
func (w *worker) readStderr() {
	defer close(w.stderrDone)
	defer w.stderr.Close()
	reader := bufio.NewReaderSize(w.stderr, 8192)
	var line []byte
	oversized := false
	for {
		part, err := reader.ReadSlice('\n')
		if !oversized {
			if len(line)+len(part) > 65536 {
				oversized = true
				line = nil
			} else {
				line = append(line, part...)
			}
		}
		if err != bufio.ErrBufferFull {
			if oversized {
				w.log("worker_stderr", args{"text": "[oversized diagnostic line omitted]"})
			} else if len(line) > 0 {
				safe := core.Redact(string(line), w.secrets)
				if len(safe) > 4000 {
					safe = safe[:4000]
				}
				w.log("worker_stderr", args{"text": safe})
			}
			line = nil
			oversized = false
		}
		if err != nil && err != bufio.ErrBufferFull {
			return
		}
	}
}
func (w *worker) handleFrame(event args) {
	switch event["type"] {
	case "control_request":
		w.handleControl(event)
		return
	case "control_cancel_request":
		w.mu.Lock()
		cancel := w.controls[text(event["request_id"])]
		w.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	case "control_response":
		response := object(event["response"])
		if response["request_id"] != w.initID {
			w.resolveHostControl(response)
			return
		}
		if response["subtype"] != "success" {
			w.fail("Claude native initialization rejected", fmt.Errorf("%s", text(response["error"])))
			return
		}
		w.initOnce.Do(func() { close(w.initialized) })
		for _, pending := range array(response["pending_permission_requests"]) {
			frame := object(pending)
			if object(frame["request"])["subtype"] == "can_use_tool" {
				w.handleControl(frame)
			}
		}
		return
	}
	if w.ctx.Err() != nil {
		// After a stop, results and activity no longer matter, but the native
		// session report still does: the context exists and its ID must reach
		// the gateway so the next launch resumes instead of starting afresh.
		if event["type"] == "system" && event["subtype"] == "init" {
			if id := text(event["session_id"]); id != "" && (w.session.CCID == "" || id == w.session.CCID) {
				w.emit(core.WorkerEvent{Type: "ready", CCID: id})
			}
		}
		return
	}
	w.mu.Lock()
	events, err := w.observe(event)
	w.mu.Unlock()
	if err != nil {
		w.fail(err.Error(), nil)
		return
	}
	for _, out := range events {
		w.emit(out)
	}
}
func (w *worker) handleControl(frame args) {
	id := text(frame["request_id"])
	request := object(frame["request"])
	if id == "" || request == nil {
		w.fail("invalid Claude control request", nil)
		return
	}
	w.mu.Lock()
	if w.controlSeen[id] {
		w.mu.Unlock()
		return
	}
	if len(w.controls) >= 128 {
		w.mu.Unlock()
		_ = w.write(args{"type": "control_response", "response": args{"subtype": "error", "request_id": id, "error": "too many pending control requests"}})
		return
	}
	ctx, cancel := context.WithCancel(w.ctx)
	w.controls[id] = cancel
	w.controlSeen[id] = true
	w.controlOrder = append(w.controlOrder, id)
	for len(w.controlOrder) > 10000 {
		delete(w.controlSeen, w.controlOrder[0])
		w.controlOrder = w.controlOrder[1:]
	}
	w.mu.Unlock()
	go func() {
		defer cancel()
		defer func() { w.mu.Lock(); delete(w.controls, id); w.mu.Unlock() }()
		result, err := w.control(ctx, request)
		response := args{"subtype": "success", "request_id": id, "response": result}
		if err != nil {
			response = args{"subtype": "error", "request_id": id, "error": err.Error()}
		}
		if w.ctx.Err() == nil {
			if err := w.write(args{"type": "control_response", "response": response}); err != nil {
				w.fail("Claude control response write failed", err)
			}
		}
	}()
}

const (
	autoDeniedPrefix        = "Permission for this action was denied by the Claude Code auto mode classifier."
	autoUnavailable         = "Auto mode is unavailable:"
	autoUnavailable322      = "so auto mode cannot determine the safety of "
	autoUnevaluable         = "Auto mode could not evaluate this action"
	autoDeniedDefault       = "Blocked by classifier"
	autoUnavailableCause    = "safety check does not run for this session"
	autoUnavailable322Cause = "auto mode safety check temporarily unavailable"
	autoUnevaluableCause    = "could not evaluate this action"
	autoStage2Prefix        = "Stage 2 classifier error"
)

// autoSafetyResult recognizes the native CLI's auto-mode safety messages. The
// texts are version-coupled protocol observations; unknown variants are
// ignored rather than guessed.
func autoSafetyResult(content any) (phase, reason string, ok bool) {
	value := strings.TrimSpace(toolResultText(content))
	switch {
	case strings.HasPrefix(value, autoDeniedPrefix):
		reason = autoDeniedDefault
		if i := strings.Index(value, "Reason: "); i >= 0 {
			if end := strings.Index(value[i+len("Reason: "):], "."); end >= 0 {
				if candidate := strings.TrimSpace(value[i+len("Reason: ") : i+len("Reason: ")+end]); candidate != "" {
					reason = candidate
				}
			}
		}
		return "classifier", reason, true
	case strings.HasPrefix(value, autoUnavailable):
		return "unavailable", autoUnavailableCause, true
	case strings.Contains(value, autoUnavailable322):
		return "unavailable", autoUnavailable322Cause, true
	case strings.HasPrefix(value, autoUnevaluable):
		return "unevaluable", autoUnevaluableCause, true
	}
	return "", "", false
}

func toolResultText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		var b strings.Builder
		for _, item := range value {
			block := object(item)
			if text(block["type"]) == "text" {
				b.WriteString(text(block["text"]))
			}
		}
		return b.String()
	default:
		return ""
	}
}

// rememberAutoCandidate holds a tool_result that looks like an auto-mode
// safety message. It becomes an event only when the same tool_use_id appears in
// this turn's result permission_denials, so ordinary tool output cannot forge
// an audit or card notice.
func (w *worker) rememberAutoCandidate(block args) {
	if w.project.PermissionMode != "auto" || !truth(block["is_error"]) {
		return
	}
	phase, reason, ok := autoSafetyResult(block["content"])
	if !ok {
		return
	}
	toolUseID := text(block["tool_use_id"])
	if toolUseID == "" {
		return
	}
	w.autoMu.Lock()
	defer w.autoMu.Unlock()
	for _, existing := range w.autoCandidates {
		if existing.toolUseID == toolUseID {
			return
		}
	}
	w.autoCandidates = append(w.autoCandidates, autoCandidate{toolUseID: toolUseID, phase: phase, reason: reason})
}

func (w *worker) confirmedAutoEvents(denials any) []core.WorkerEvent {
	confirmed := map[string]bool{}
	for _, raw := range array(denials) {
		if id := text(object(raw)["tool_use_id"]); id != "" {
			confirmed[id] = true
		}
	}
	w.autoMu.Lock()
	candidates := w.autoCandidates
	w.autoCandidates = nil
	w.autoMu.Unlock()
	var events []core.WorkerEvent
	for _, candidate := range candidates {
		if confirmed[candidate.toolUseID] {
			events = append(events, core.WorkerEvent{Type: "auto_denied", Phase: candidate.phase, ToolUseID: candidate.toolUseID, Text: candidate.reason, Stage2Error: candidate.phase == "classifier" && strings.HasPrefix(candidate.reason, autoStage2Prefix)})
		}
	}
	return events
}

func (w *worker) observe(event args) ([]core.WorkerEvent, error) {
	var events []core.WorkerEvent
	w.snapshot.observe(event)
	if event["type"] == "system" && event["subtype"] == "init" {
		if id := text(event["session_id"]); id != "" {
			if w.session.CCID != "" && id != w.session.CCID {
				return nil, fmt.Errorf("Native session ID changed during resume; refusing a silent reset")
			}
			startupMs := time.Since(w.started).Milliseconds()
			events = append(events, core.WorkerEvent{Type: "ready", CCID: id, StartupMS: startupMs, PermissionMode: text(event["permissionMode"])})
			if !w.readyReported {
				w.readyReported = true
				w.log("worker_ready", args{"startupMs": startupMs, "resumed": w.session.CCID != ""})
			}
		}
	}
	if event["type"] == "system" && event["subtype"] == "compact_boundary" {
		trigger := "auto"
		if object(event["compact_metadata"])["trigger"] == "manual" {
			trigger = "manual"
			if w.compact != nil {
				w.compact.ran = true
			}
		}
		events = append(events, core.WorkerEvent{Type: "compaction", Phase: "complete", Trigger: trigger})
	}
	if event["type"] == "user" {
		if message := object(event["message"]); message != nil {
			for _, raw := range array(message["content"]) {
				block := object(raw)
				if text(block["type"]) != "tool_result" {
					continue
				}
				toolUseID := text(block["tool_use_id"])
				if !has(event["parent_tool_use_id"]) {
					events = append(events, core.WorkerEvent{Type: "activity", Phase: "tool_end", ToolUseID: toolUseID})
				}
				w.rememberAutoCandidate(block)
			}
		}
	}
	if !has(event["parent_tool_use_id"]) {
		var message args
		if event["type"] == "assistant" {
			message = object(event["message"])
		} else if event["type"] == "stream_event" {
			stream := object(event["event"])
			if stream["type"] == "message_start" {
				message = object(stream["message"])
			}
		}
		model := text(message["model"])
		if modelName.MatchString(model) && len(w.models) < 32 && !w.modelSet[model] {
			w.models = append(w.models, model)
			w.modelSet[model] = true
		}
	}
	events = append(events, w.output.handle(event)...)
	consumed := stringsOf(event["user_message_uuids"])
	if _, ok := event["user_message_uuids"].([]any); !ok {
		if id := text(event["user_message_uuid"]); id != "" {
			consumed = []string{id}
		}
	}
	for _, id := range consumed {
		if w.known[id] {
			events = append(events, core.WorkerEvent{Type: "consumed", UUID: id})
		}
	}
	if event["type"] == "system" {
		switch event["subtype"] {
		case "session_state_changed":
			state := text(event["state"])
			if state == "idle" || state == "running" || state == "requires_action" {
				events = append(events, core.WorkerEvent{Type: "activity", State: state})
			}
		case "background_tasks_changed":
			tasks := event["tasks"]
			if tasks == nil {
				tasks = event["background_tasks"]
			}
			n := -1
			if a, ok := tasks.([]any); ok {
				n = len(a)
			}
			events = append(events, core.WorkerEvent{Type: "activity", Background: &n})
		case "task_started", "task_notification", "task_progress":
			events = append(events, core.WorkerEvent{Type: "activity"})
		}
	}
	if event["type"] == "result" {
		events = append(events, w.confirmedAutoEvents(event["permission_denials"])...)
		isCompact := false
		if w.compact != nil {
			isCompact = event["local_command"] == "compact" || event["local_command"] == "/compact"
			for _, id := range consumed {
				isCompact = isCompact || id == w.compact.uuid
			}
		}
		success := event["subtype"] == "success" && event["is_error"] != true
		anchor := w.output.origin(event)
		source := w.output.eventSource(event)
		uuid, uuids := resultOrigin(event, w.known, anchor, source)
		if isCompact {
			uuid = w.compact.uuid
			uuids = []string{uuid}
		}
		result := core.WorkerEvent{Type: "result", Text: text(event["result"]), Success: success, UUID: uuid, UUIDs: uuids, ResultID: text(event["uuid"]), Models: append([]string(nil), w.models...), ReplyToUUID: anchor, Source: source, BackgroundID: w.output.background(event), Usage: object(event["usage"])}
		if modelName.MatchString(w.snapshot.model) {
			result.Model = w.snapshot.model
		}
		if isCompact {
			result.Compact = "failed"
			if success {
				result.Compact = "not_needed"
				if w.compact.ran {
					result.Compact = "compacted"
				}
			}
			w.compact = nil
		} else {
			result.Context = w.snapshot.result(event, w.config.Model.Model)
		}
		events = append(events, result)
		for _, id := range uuids {
			delete(w.known, id)
		}
		if uuid != "" {
			delete(w.known, uuid)
		}
		w.models = nil
		w.modelSet = map[string]bool{}
		w.output.end()
		w.snapshot = contextSnapshot{}
	}
	return events, nil
}
func (w *worker) fail(message string, err error) {
	w.errorOnce.Do(func() {
		if err != nil {
			w.log("worker_failure", args{"error": core.Redact(err.Error(), w.secrets)})
		}
		w.emit(core.WorkerEvent{Type: "error", Message: message})
		w.beginStop()
	})
}
func (w *worker) cleanup() {
	w.cleanupOnce.Do(func() {
		defer close(w.cleanupDone)
		if w.tree != nil {
			w.cleanupErr = w.tree.terminate(w.exited)
			w.tree.close()
		}
		if w.cleanupErr != nil {
			w.log("worker_descendant_cleanup_failed", args{"error": core.Redact(w.cleanupErr.Error(), w.secrets)})
		}
	})
	<-w.cleanupDone
}
func (w *worker) beginStop() {
	w.stopOnce.Do(func() {
		w.cancel()
		if w.relay != nil {
			w.relay.close()
		}
		_ = w.stdin.Close()
		go w.cleanup()
	})
}
func (w *worker) waitProcess() {
	_ = w.cmd.Wait()
	close(w.exited)
	w.mu.Lock()
	w.exiting = true
	w.mu.Unlock()
	if w.relay != nil {
		w.relay.close()
	}
	w.cleanup()
	_ = w.stdin.Close()
	// The process tree has been terminated before the room can be reused. Readers
	// drain all remaining frames (including a final local command result).
	timer := time.NewTimer(2 * time.Second)
	select {
	case <-w.stdoutDone:
	case <-timer.C:
		_ = w.stdout.Close()
	}
	timer.Stop()
	<-w.stdoutDone
	timer = time.NewTimer(2 * time.Second)
	select {
	case <-w.stderrDone:
	case <-timer.C:
		_ = w.stderr.Close()
	}
	timer.Stop()
	<-w.stderrDone
	w.cancel()
	<-w.writer.done
	if w.settings != "" {
		if removeErr := os.Remove(w.settings); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			w.log("worker_settings_cleanup_failed", args{"error": removeErr.Error()})
		}
	}
	code := 0
	if w.cmd.ProcessState != nil {
		code = w.cmd.ProcessState.ExitCode()
	}
	event := core.WorkerEvent{Type: "exit", Code: &code}
	if w.cleanupErr != nil {
		confirmed := false
		event.CleanupConfirmed = &confirmed
	}
	reason, inTurn := w.exitDiagnostics()
	w.log("worker_exit", w.exitLogArgs(code, reason, inTurn))
	w.emit(event)
	close(w.done)
}
func (w *worker) Stop(ctx context.Context) error {
	w.beginStop()
	select {
	case <-w.done:
		return w.cleanupErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitEvents is deliberately separate from Stop: callbacks may request Stop,
// but they cannot wait for their own event consumer to return.
func (w *worker) WaitEvents(ctx context.Context) error {
	select {
	case <-w.eventsDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
