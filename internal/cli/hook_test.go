package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/config"
	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

func writeHookTestConfig(t *testing.T, work string) (string, string) {
	t.Helper()
	physical, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	cfg := map[string]any{
		"tenantId":     "tenant_example",
		"appId":        "cli_example",
		"appSecretEnv": "FEISHU_APP_SECRET",
		"dataDir":      dataDir,
		"model": map[string]any{
			"baseUrl":    "https://model.example/anthropic",
			"tokenEnv":   "MODEL_AUTH_TOKEN",
			"model":      "test-model",
			"smallModel": "test-model",
		},
		"projects": []map[string]any{{
			"id":           "proj",
			"nativeConfig": "inherit",
			"maintainers":  []string{"ou_dm"},
		}},
		"dms": []map[string]any{{
			"userId":     "ou_dm",
			"projectId":  "proj",
			"adoptRoots": []string{physical},
		}},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(cfgPath); err != nil {
		t.Fatalf("fixture config invalid: %v", err)
	}
	return cfgPath, dataDir
}

func TestParseHookAndNewFlags(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		harness string
		event   string
	}{
		{[]string{"hook", "claude", "prompt", "--config", "c.json"}, "claude", "prompt"},
		{[]string{"hook", "claude", "stop", "--config=c.json"}, "claude", "stop"},
		{[]string{"hook", "agy", "pre-invocation"}, "agy", "pre-invocation"},
		{[]string{"hook", "agy", "stop"}, "agy", "stop"},
		{[]string{"hook", "codex", "stop"}, "codex", "stop"},
		{[]string{"hook", "codex", "prompt"}, "codex", "prompt"},
	} {
		o, err := Parse(tc.args)
		if err != nil || o.Command != "hook" || o.HookHarness != tc.harness || o.HookEvent != tc.event {
			t.Fatalf("Parse(%q) = %+v %v", tc.args, o, err)
		}
	}
	for _, bad := range [][]string{
		{"hook", "unknown", "stop"},
		{"hook", "claude", "pre-invocation"},
		{"hook", "agy", "prompt"},
		{"notify", "--from-transcript", "--summary-file", "-"},
		{"notify", "--arm-next-stop", "--from-transcript"},
		{"notify", "--arm-next-stop", "--summary-file", "-"},
		{"notify", "--harness", "unknown"},
		{"attach", "--arm-next-stop"},
		{"topic", "reply", "--from-transcript", "--text-file", "-"},
		{"topic", "reply", "--harness", "invalid"},
	} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("accepted invalid args %q", bad)
		}
	}

	o, err := Parse([]string{"notify", "--arm-next-stop", "--harness", "agy", "--cwd", "/tmp/w", "--transcript-path", "/tmp/t.jsonl", "-q"})
	if err != nil || !o.ArmNextStop || o.Harness != "agy" || o.AttachCWD != "/tmp/w" || o.TranscriptPath != "/tmp/t.jsonl" || !o.Quiet {
		t.Fatalf("notify new flags = %+v %v", o, err)
	}
	o, err = Parse([]string{"topic", "reply", "--message-id", "om_1", "--from-transcript", "--harness", "agy", "--quiet"})
	if err != nil || !o.FromTranscript || o.Harness != "agy" || !o.Quiet {
		t.Fatalf("topic reply new flags = %+v %v", o, err)
	}
}

func TestHookAgyAlwaysWritesEmptyJSONFailOpen(t *testing.T) {
	missingCfg := filepath.Join(t.TempDir(), "missing.json")
	for _, event := range []string{"pre-invocation", "stop"} {
		var out bytes.Buffer
		o := Options{Command: "hook", HookHarness: "agy", HookEvent: event, ConfigPath: missingCfg}
		if err := runHook(context.Background(), o, strings.NewReader("not-json"), &out); err != nil {
			t.Fatalf("hook agy %s returned error: %v", event, err)
		}
		if out.String() != "{}\n" {
			t.Fatalf("hook agy %s stdout = %q, want \"{}\\\\n\"", event, out.String())
		}
	}
}

func TestHookClaudePromptArmsAndClearsAndStopDispatches(t *testing.T) {
	work := t.TempDir()
	cfgPath, dataDir := writeHookTestConfig(t, work)
	unlock, err := workspace.Lock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	nativeID := "cc-sess-1234"
	forwarded := "[来自飞书私聊话题，网关已校验为 owner 本人]\n消息ID: om_fwd_1\n内容:\nhello\n"
	promptPayload, _ := json.Marshal(claudePromptInput{SessionID: nativeID, Prompt: forwarded})
	var out bytes.Buffer
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "prompt", ConfigPath: cfgPath}, bytes.NewReader(promptPayload), &out); err != nil {
		t.Fatal(err)
	}
	rPath := pendingReplyPath(dataDir, nativeID)
	info, err := os.Stat(rPath)
	if err != nil {
		t.Fatalf("pending reply not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("pending reply mode = %v", info.Mode().Perm())
	}

	// Normal local user prompt removes stale pending auto-reply.
	normalPayload, _ := json.Marshal(claudePromptInput{SessionID: nativeID, Prompt: "local question"})
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "prompt", ConfigPath: cfgPath}, bytes.NewReader(normalPayload), &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(rPath); !os.IsNotExist(err) {
		t.Fatalf("normal prompt did not clear stale pending reply: %v", err)
	}

	// Re-arm forwarded reply and also arm a next-stop notify.
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "prompt", ConfigPath: cfgPath}, bytes.NewReader(promptPayload), &out); err != nil {
		t.Fatal(err)
	}
	if err := writePendingJSON(dataDir, pendingNotifyPath(dataDir, nativeID), relayPendingNotify{
		Native: nativeID, Harness: "claude", Title: "done", User: "ou_dm", ConfigPath: cfgPath, ArmedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}

	origSpawn := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = origSpawn })
	var spawned [][]string
	var payloads []string
	spawnDetachedHook = func(args []string) error {
		spawned = append(spawned, append([]string(nil), args...))
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--text-file" || args[i] == "--summary-file" {
				data, err := os.ReadFile(args[i+1])
				if err != nil {
					t.Fatalf("payload file unreadable: %v", err)
				}
				payloads = append(payloads, string(data))
				_ = os.Remove(args[i+1])
			}
		}
		return nil
	}

	// stop_hook_active=true must be skipped cleanly.
	activeStop, _ := json.Marshal(claudeStopInput{SessionID: nativeID, StopHookActive: true, LastAssistantMessage: "ignored"})
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(activeStop), &out); err != nil {
		t.Fatal(err)
	}
	if len(spawned) != 0 {
		t.Fatalf("stop_hook_active spawned %d workers", len(spawned))
	}

	// Normal stop dispatches both pending reply and pending notify with separate payload files.
	stopPayload, _ := json.Marshal(claudeStopInput{SessionID: nativeID, LastAssistantMessage: "final assistant text"})
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(stopPayload), &out); err != nil {
		t.Fatal(err)
	}
	if len(spawned) != 2 || len(payloads) != 2 {
		t.Fatalf("spawned=%v payloads=%v", spawned, payloads)
	}
	if strings.Join(spawned[0][:4], " ") != "topic reply --message-id om_fwd_1" {
		t.Fatalf("reply worker args = %v", spawned[0])
	}
	if spawned[1][0] != "notify" {
		t.Fatalf("notify worker args = %v", spawned[1])
	}
	if payloads[0] != "final assistant text" || payloads[1] != "final assistant text" {
		t.Fatalf("payloads = %v", payloads)
	}
	if pendingExists(rPath) || pendingExists(pendingNotifyPath(dataDir, nativeID)) {
		t.Fatal("pending files were not claimed/removed")
	}
}

func TestHookAgyStopGuardsAndFullTranscriptPreference(t *testing.T) {
	work := t.TempDir()
	cfgPath, dataDir := writeHookTestConfig(t, work)
	unlock, err := workspace.Lock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	convID := "agy-conv-9999"
	logsDir := t.TempDir()
	compact := filepath.Join(logsDir, "transcript.jsonl")
	full := filepath.Join(logsDir, "transcript_full.jsonl")
	_ = os.WriteFile(compact, []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"short...","truncated_fields":["content"]}`+"\n"), 0600)
	_ = os.WriteFile(full, []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"full untruncated agy answer"}`+"\n"), 0600)

	origSpawn := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = origSpawn })
	var spawned [][]string
	var payloads []string
	spawnDetachedHook = func(args []string) error {
		spawned = append(spawned, append([]string(nil), args...))
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--text-file" {
				data, _ := os.ReadFile(args[i+1])
				payloads = append(payloads, string(data))
				_ = os.Remove(args[i+1])
			}
		}
		return nil
	}

	// Arm via pre-invocation hook.
	preIn, _ := json.Marshal(agyPreInvocationInput{
		ConversationID: convID,
		LastUserInput:  "[来自飞书私聊话题，网关已校验为 owner 本人]\n消息ID: om_agy_1\n内容:\ncheck\n",
	})
	var out bytes.Buffer
	_ = runHook(context.Background(), Options{Command: "hook", HookHarness: "agy", HookEvent: "pre-invocation", ConfigPath: cfgPath}, bytes.NewReader(preIn), &out)
	if out.String() != "{}\n" {
		t.Fatalf("pre-invocation stdout = %q", out.String())
	}

	boolPtr := func(v bool) *bool { return &v }
	blocked := []agyStopInput{
		{ConversationID: convID, TranscriptPath: compact, TerminationReason: "ERROR"},
		{ConversationID: convID, TranscriptPath: compact, TerminationReason: "USER_CANCELED"},
		{ConversationID: convID, TranscriptPath: compact, TerminationReason: "NO_TOOL_CALL", ContinuationActive: boolPtr(true)},
		{ConversationID: convID, TranscriptPath: compact, TerminationReason: "NO_TOOL_CALL", FullyIdle: boolPtr(false)},
		{ConversationID: convID, TranscriptPath: compact, TerminationReason: "", Error: "boom"},
	}
	for i, tc := range blocked {
		out.Reset()
		raw, _ := json.Marshal(tc)
		_ = runHook(context.Background(), Options{Command: "hook", HookHarness: "agy", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(raw), &out)
		if out.String() != "{}\n" || len(spawned) != 0 {
			t.Fatalf("blocked case %d: stdout=%q spawned=%d", i, out.String(), len(spawned))
		}
	}

	// Valid NO_TOOL_CALL stop reads transcript_full.jsonl and spawns detached reply worker.
	out.Reset()
	validStop, _ := json.Marshal(agyStopInput{
		ConversationID: convID, TranscriptPath: compact, TerminationReason: "NO_TOOL_CALL",
		FullyIdle: boolPtr(true), ContinuationActive: boolPtr(false),
	})
	_ = runHook(context.Background(), Options{Command: "hook", HookHarness: "agy", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(validStop), &out)
	if out.String() != "{}\n" || len(spawned) != 1 || len(payloads) != 1 || payloads[0] != "full untruncated agy answer" {
		t.Fatalf("valid agy stop: stdout=%q spawned=%v payloads=%v", out.String(), spawned, payloads)
	}
}

func TestNotifyArmNextStopAndQuietAndAgyFromTranscript(t *testing.T) {
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := attachConfig(t, work)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "no-claude"))
	t.Setenv("AGENT_PANES_DIR", t.TempDir())

	convID := "agy-conv-arm-1"
	var out bytes.Buffer
	err = runNotify(context.Background(), c, Options{
		AttachUser: "ou_dm", AttachNative: convID, Harness: "agy",
		AttachCWD: work, AttachTitle: "日报", ArmNextStop: true, Quiet: true,
		ConfigPath: "/tmp/cfg.json",
	}, &out)
	if code := exitCodeOf(t, err); code != 0 {
		t.Fatalf("arm-next-stop code = %d, out=%s", code, out.String())
	}
	if strings.TrimSpace(out.String()) != "armed native="+core.ShortNative(convID) {
		t.Fatalf("quiet arm output = %q", out.String())
	}
	var armed relayPendingNotify
	if !readPendingFile(pendingNotifyPath(c.DataDir, convID), &armed) || armed.Title != "日报" || armed.Harness != "agy" || armed.CWD != work {
		t.Fatalf("armed pending file = %+v", armed)
	}

	// agy notify --from-transcript --quiet works without Claude config dir.
	tPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	_ = os.WriteFile(tPath, []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"agy transcript summary"}`+"\n"), 0600)
	unlock, err := workspace.Lock(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	t.Setenv("ANTIGRAVITY_LS_ADDRESS", "127.0.0.1:42222")
	t.Setenv("ANTIGRAVITY_CSRF_TOKEN", "csrf-tok")
	captured := make(chan core.NotifyRequest, 1)
	go func() {
		dir := filepath.Join(c.DataDir, "control", "attach")
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".result.json") {
					continue
				}
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				var req core.NotifyRequest
				if json.Unmarshal(data, &req) != nil {
					continue
				}
				captured <- req
				res, _ := json.Marshal(core.NotifyResult{OK: true, State: core.AdoptionOpen, ThreadID: "omt_1", MessageID: "om_1", Created: true})
				_ = os.WriteFile(filepath.Join(dir, req.ID+".result.json"), res, 0600)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out.Reset()
	err = runNotify(context.Background(), c, Options{
		AttachUser: "ou_dm", AttachNative: convID, Harness: "agy", AttachCWD: work,
		TranscriptPath: tPath, FromTranscript: true, Quiet: true,
	}, &out)
	if code := exitCodeOf(t, err); code != 0 {
		t.Fatalf("agy notify code = %d, out=%s", code, out.String())
	}
	if strings.TrimSpace(out.String()) != "ok thread=omt_1 msg=om_1" {
		t.Fatalf("quiet notify output = %q", out.String())
	}
	req := <-captured
	if req.Harness != "agy" || req.Summary != "agy transcript summary" || req.AgyLSAddress != "127.0.0.1:42222" || req.AgyCSRFToken != "csrf-tok" {
		t.Fatalf("captured agy notify req = %+v", req)
	}
}

func TestTopicReplyClearsMatchingPendingAndDeletesTempFile(t *testing.T) {
	c, _, _, _ := notifySuccessFixture(t)
	nativeID := "reply-sess-1"
	if err := writePendingJSON(c.DataDir, pendingReplyPath(c.DataDir, nativeID), relayPendingReply{
		MessageID: "om_target", Native: nativeID, Harness: "claude", ArmedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	tmpText := filepath.Join(t.TempDir(), "payload.txt")
	if err := os.WriteFile(tmpText, []byte("manual override answer"), 0600); err != nil {
		t.Fatal(err)
	}
	unlock, err := workspace.Lock(c.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	go func() {
		_ = answerControlRequest(c.DataDir, core.TopicReplyResult{OK: true, MessageID: "om_sent_1"})
	}()
	var out bytes.Buffer
	err = runTopicReply(context.Background(), c, Options{
		AttachNative: nativeID, TopicMessageID: "om_target", TopicTextFile: tmpText,
		DeleteTextFile: true, Quiet: true,
	}, &out)
	if code := exitCodeOf(t, err); code != 0 {
		t.Fatalf("topic reply code = %d, out=%s", code, out.String())
	}
	if strings.TrimSpace(out.String()) != "ok msg=om_sent_1" {
		t.Fatalf("quiet reply output = %q", out.String())
	}
	if pendingExists(pendingReplyPath(c.DataDir, nativeID)) {
		t.Fatal("successful topic reply did not clear matching pending reply file")
	}
	if _, err := os.Stat(tmpText); !os.IsNotExist(err) {
		t.Fatalf("--delete-text-file did not delete temp file: %v", err)
	}

	// Clearing must not delete a pending reply armed for a different message ID.
	if err := writePendingJSON(c.DataDir, pendingReplyPath(c.DataDir, nativeID), relayPendingReply{
		MessageID: "om_newer", Native: nativeID, Harness: "claude", ArmedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	clearPendingReplyIfMatches(c.DataDir, nativeID, "om_older")
	if !pendingExists(pendingReplyPath(c.DataDir, nativeID)) {
		t.Fatal("clearPendingReplyIfMatches deleted a newer message's pending reply")
	}
}

func TestHookClaudeStopTranscriptFallbackAndExpiry(t *testing.T) {
	work := t.TempDir()
	cfgPath, dataDir := writeHookTestConfig(t, work)
	unlock, err := workspace.Lock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	origSpawn := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = origSpawn })
	var payloads []string
	spawnDetachedHook = func(args []string) error {
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "--text-file" {
				data, _ := os.ReadFile(args[i+1])
				payloads = append(payloads, string(data))
				_ = os.Remove(args[i+1])
			}
		}
		return nil
	}

	// Expired pending reply (> 2h old) must be dropped without spawning.
	nativeID := "cc-exp-1"
	if err := writePendingJSON(dataDir, pendingReplyPath(dataDir, nativeID), relayPendingReply{
		MessageID: "om_old", Native: nativeID, Harness: "claude",
		ArmedAt: time.Now().Add(-3 * time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	stopIn, _ := json.Marshal(claudeStopInput{SessionID: nativeID, LastAssistantMessage: "late answer"})
	_ = runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(stopIn), &out)
	if len(payloads) != 0 || pendingExists(pendingReplyPath(dataDir, nativeID)) {
		t.Fatalf("expired reply was not dropped: payloads=%v", payloads)
	}

	// Empty last_assistant_message falls back to transcript_path.
	trPath := filepath.Join(t.TempDir(), "session.jsonl")
	_ = os.WriteFile(trPath, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"h"},{"type":"text","text":"from transcript fallback"}]}}`+"\n"), 0600)
	if err := writePendingJSON(dataDir, pendingReplyPath(dataDir, nativeID), relayPendingReply{
		MessageID: "om_fb", Native: nativeID, Harness: "claude",
		ArmedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	stopFallback, _ := json.Marshal(claudeStopInput{SessionID: nativeID, TranscriptPath: trPath})
	_ = runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(stopFallback), &out)
	if len(payloads) != 1 || payloads[0] != "from transcript fallback" {
		t.Fatalf("transcript fallback payloads = %v", payloads)
	}
}

func TestRunHookAgyMissingConfigExitZeroNoStderr(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	var out, errOut bytes.Buffer
	code := Run(context.Background(), []string{"hook", "agy", "stop", "--config", missing}, &out, &errOut)
	if code != 0 || out.String() != "{}\n" || errOut.Len() != 0 {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}

func TestResolveHookDataDirMatchesConfigLoad(t *testing.T) {
	baseCfg := func(dataDir any) []byte {
		cfg := map[string]any{
			"tenantId":     "tenant_example",
			"appId":        "cli_example",
			"appSecretEnv": "FEISHU_APP_SECRET",
			"model": map[string]any{
				"baseUrl":    "https://model.example/anthropic",
				"tokenEnv":   "MODEL_AUTH_TOKEN",
				"model":      "test-model",
				"smallModel": "test-model",
			},
			"projects": []map[string]any{{
				"id":           "proj",
				"nativeConfig": "inherit",
				"maintainers":  []string{"ou_dm"},
			}},
		}
		if dataDir != nil {
			cfg["dataDir"] = dataDir
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	absTarget := filepath.Join(t.TempDir(), "abs-state")
	cases := []struct {
		name    string
		dataDir any
	}{
		{name: "default_omitted", dataDir: nil},
		{name: "relative_child", dataDir: "custom/state"},
		{name: "relative_parent", dataDir: filepath.Join("..", "sibling-state")},
		{name: "absolute", dataDir: absTarget},
		{name: "absolute_unclean", dataDir: filepath.Join(absTarget, "sub", "..")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "nested")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			cfgPath := filepath.Join(dir, "config.json")
			if err := os.WriteFile(cfgPath, baseCfg(tc.dataDir), 0600); err != nil {
				t.Fatal(err)
			}
			loaded, err := config.Load(cfgPath)
			if err != nil {
				t.Fatalf("config.Load failed: %v", err)
			}
			got, ok := resolveHookDataDir(cfgPath)
			if !ok || got != loaded.DataDir {
				t.Fatalf("resolveHookDataDir(%q) = (%q, %v), want (%q, true)", cfgPath, got, ok, loaded.DataDir)
			}
		})
	}

	// Fail-open rejections: missing, directory, invalid JSON, non-object, empty/NUL/wrong-type dataDir, >256 KiB.
	dir := t.TempDir()
	badFiles := map[string][]byte{
		"invalid.json":   []byte(`{not json`),
		"null.json":      []byte(`null`),
		"array.json":     []byte(`[]`),
		"empty_dir.json": []byte(`{"dataDir":""}`),
		"space_dir.json": []byte(`{"dataDir":"   "}`),
		"nul_dir.json":   []byte("{\"dataDir\":\"bad\\u0000dir\"}"),
		"num_dir.json":   []byte(`{"dataDir":123}`),
		"oversized.json": []byte(`{"dataDir":"state","pad":"` + strings.Repeat("x", hookConfigLimit+64) + `"}`),
	}
	for name, content := range badFiles {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, content, 0600); err != nil {
			t.Fatal(err)
		}
		if got, ok := resolveHookDataDir(p); ok {
			t.Fatalf("resolveHookDataDir(%s) unexpectedly succeeded with %q", name, got)
		}
	}
	if _, ok := resolveHookDataDir(filepath.Join(dir, "missing.json")); ok {
		t.Fatal("resolveHookDataDir accepted missing file")
	}
	if _, ok := resolveHookDataDir(dir); ok {
		t.Fatal("resolveHookDataDir accepted directory")
	}
	if _, ok := resolveHookDataDir(""); ok {
		t.Fatal("resolveHookDataDir accepted empty path")
	}
}

func TestHookNoopFastPathDoesNotWriteOrSpawn(t *testing.T) {
	work := t.TempDir()
	cfgPath, dataDir := writeHookTestConfig(t, work)
	origSpawn := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = origSpawn })
	spawnDetachedHook = func(args []string) error {
		t.Fatalf("unexpected detached spawn on no-op hook: %v", args)
		return nil
	}

	// Normal prompt without existing relay-pending dir writes nothing.
	promptIn, _ := json.Marshal(claudePromptInput{SessionID: "sess-noop-1", Prompt: "hello world"})
	var out bytes.Buffer
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "prompt", ConfigPath: cfgPath}, bytes.NewReader(promptIn), &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(relayPendingDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("no-op claude prompt created relay-pending dir: %v", err)
	}

	agyPromptIn, _ := json.Marshal(agyPreInvocationInput{ConversationID: "conv-noop-1", LastUserInput: "hello agy"})
	out.Reset()
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "agy", HookEvent: "pre-invocation", ConfigPath: cfgPath}, bytes.NewReader(agyPromptIn), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{}\n" {
		t.Fatalf("agy pre-invocation stdout = %q", out.String())
	}

	// No-op stops return cleanly without reading transcript or spawning.
	claudeStop, _ := json.Marshal(claudeStopInput{
		SessionID:            "sess-noop-1",
		LastAssistantMessage: strings.Repeat("answer ", 2048),
		TranscriptPath:       filepath.Join(t.TempDir(), "missing.jsonl"),
	})
	out.Reset()
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(claudeStop), &out); err != nil {
		t.Fatal(err)
	}

	agyStop, _ := json.Marshal(agyStopInput{
		ConversationID:    "conv-noop-1",
		TranscriptPath:    filepath.Join(t.TempDir(), "missing.jsonl"),
		TerminationReason: "NO_TOOL_CALL",
	})
	out.Reset()
	if err := runHook(context.Background(), Options{Command: "hook", HookHarness: "agy", HookEvent: "stop", ConfigPath: cfgPath}, bytes.NewReader(agyStop), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{}\n" {
		t.Fatalf("agy stop stdout = %q", out.String())
	}
}

func writeBenchmarkHookConfig(b *testing.B) string {
	b.Helper()
	work, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	dataDir := b.TempDir()
	projects := make([]map[string]any, 0, 5)
	groups := make([]map[string]any, 0, 5)
	for i := 0; i < 5; i++ {
		pid := "proj-" + string(rune('a'+i))
		projects = append(projects, map[string]any{
			"id":           pid,
			"nativeConfig": "inherit",
			"maintainers":  []string{"ou_owner", "ou_maint_" + pid},
			"allowedTools": []string{"Read", "Grep", "Glob"},
		})
		groups = append(groups, map[string]any{
			"chatId":    "oc_group_" + pid,
			"projectId": pid,
			"members":   []string{"ou_member_1", "ou_member_2"},
		})
	}
	cfg := map[string]any{
		"tenantId":     "tenant_example",
		"appId":        "cli_example",
		"appSecretEnv": "FEISHU_APP_SECRET",
		"dataDir":      dataDir,
		"model": map[string]any{
			"baseUrl":    "https://model.example/anthropic",
			"tokenEnv":   "MODEL_AUTH_TOKEN",
			"model":      "test-model",
			"smallModel": "test-model",
			"extraHeaders": map[string]string{
				"X-Trace-Source": "feishu-bot",
			},
		},
		"projects": projects,
		"groups":   groups,
		"dms": []map[string]any{{
			"userId":     "ou_owner",
			"projectId":  "proj-a",
			"adoptRoots": []string{work},
		}},
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		b.Fatal(err)
	}
	cfgPath := filepath.Join(b.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, data, 0600); err != nil {
		b.Fatal(err)
	}
	if _, err := config.Load(cfgPath); err != nil {
		b.Fatalf("benchmark fixture config invalid: %v", err)
	}
	return cfgPath
}

func BenchmarkHookNoopStop(b *testing.B) {
	cfgPath := writeBenchmarkHookConfig(b)
	claudeStopPayload, _ := json.Marshal(claudeStopInput{
		SessionID:            "bench-session-1234",
		LastAssistantMessage: strings.Repeat("The refactoring completed cleanly and all tests pass.\n", 128),
		TranscriptPath:       "/nonexistent/transcript.jsonl",
		CWD:                  "/workspace/project",
	})
	agyStopPayload, _ := json.Marshal(agyStopInput{
		ConversationID:    "bench-conv-1234",
		TranscriptPath:    "/nonexistent/transcript.jsonl",
		TerminationReason: "NO_TOOL_CALL",
	})
	claudePromptPayload, _ := json.Marshal(claudePromptInput{
		SessionID: "bench-session-1234",
		Prompt:    "explain how the caching layer works in this repository",
	})

	b.Run("claude_stop", func(b *testing.B) {
		var out bytes.Buffer
		opts := Options{Command: "hook", HookHarness: "claude", HookEvent: "stop", ConfigPath: cfgPath}
		reader := bytes.NewReader(claudeStopPayload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			reader.Reset(claudeStopPayload)
			out.Reset()
			if err := runHook(context.Background(), opts, reader, &out); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("agy_stop", func(b *testing.B) {
		var out bytes.Buffer
		opts := Options{Command: "hook", HookHarness: "agy", HookEvent: "stop", ConfigPath: cfgPath}
		reader := bytes.NewReader(agyStopPayload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			reader.Reset(agyStopPayload)
			out.Reset()
			if err := runHook(context.Background(), opts, reader, &out); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("claude_prompt", func(b *testing.B) {
		var out bytes.Buffer
		opts := Options{Command: "hook", HookHarness: "claude", HookEvent: "prompt", ConfigPath: cfgPath}
		reader := bytes.NewReader(claudePromptPayload)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			reader.Reset(claudePromptPayload)
			out.Reset()
			if err := runHook(context.Background(), opts, reader, &out); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("config_load_baseline", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := config.Load(cfgPath); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestCodexHooksReturnOneAnswerForTheForwardedTurn(t *testing.T) {
	cfg, data := writeHookTestConfig(t, t.TempDir())
	unlock, err := workspace.Lock(data)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	original := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = original })
	var calls, answer string
	spawnDetachedHook = func(args []string) error {
		if calls != "" {
			t.Fatal("duplicated Codex stop")
		}
		calls = strings.Join(args, " ")
		for i, arg := range args {
			if arg == "--text-file" {
				b, e := os.ReadFile(args[i+1])
				if e != nil {
					t.Fatal(e)
				}
				answer = string(b)
				_ = os.Remove(args[i+1])
			}
		}
		return nil
	}
	run := func(event, name, turn, prompt, final string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"hook_event_name": name, "session_id": "c1", "turn_id": turn, "last_assistant_message": final, "prompt": prompt})
		var out bytes.Buffer
		if err := runHook(context.Background(), Options{HookHarness: "codex", HookEvent: event, ConfigPath: cfg}, bytes.NewReader(payload), &out); err != nil || out.String() != "{}\n" {
			t.Fatal(err, out.String())
		}
	}
	run("prompt", "UserPromptSubmit", "t1", relayWrapperHeader+"\n消息ID: om_codex_hook\n内容:\nhello", "")
	run("stop", "SubagentStop", "t1", "", "child result")
	run("stop", "Stop", "t2", "", "different local turn")
	if calls != "" {
		t.Fatal("unrelated hook consumed relay")
	}
	run("stop", "Stop", "t1", "", "public final")
	run("stop", "Stop", "t1", "", "repeat")
	if !strings.Contains(calls, "--message-id om_codex_hook --native c1 --harness codex") || answer != "public final" {
		t.Fatal(calls, answer)
	}
}

func TestCodexStopHookWithoutTurnIDAndTranscriptFallback(t *testing.T) {
	cfg, data := writeHookTestConfig(t, t.TempDir())
	unlock, err := workspace.Lock(data)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	profile := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", profile)
	nativeID := "00000000-0000-4000-8000-000000000099"
	archDir := filepath.Join(profile, "archived_sessions")
	if err := os.MkdirAll(archDir, 0700); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	head, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": nativeID, "cwd": work}})
	rollout := filepath.Join(archDir, "rollout-2026-"+nativeID+".jsonl")
	body := string(head) + "\n" + `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"from archived rollout"}]}}` + "\n"
	if err := os.WriteFile(rollout, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	// Arm a next-stop notify (no turn_id needed).
	notifyPath := pendingNotifyPath(data, nativeID)
	if err := writePendingJSON(data, notifyPath, relayPendingNotify{Native: nativeID, Harness: "codex", ConfigPath: cfg, ArmedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	original := spawnDetachedHook
	t.Cleanup(func() { spawnDetachedHook = original })
	var gotText string
	spawnDetachedHook = func(args []string) error {
		for i, a := range args {
			if a == "--summary-file" {
				b, _ := os.ReadFile(args[i+1])
				gotText = string(b)
				_ = os.Remove(args[i+1])
			}
		}
		return nil
	}
	// Empty turn_id and empty last_assistant_message -> falls back to archived Codex rollout.
	payload, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": nativeID, "last_assistant_message": ""})
	var out bytes.Buffer
	if err := runHook(context.Background(), Options{HookHarness: "codex", HookEvent: "stop", ConfigPath: cfg}, bytes.NewReader(payload), &out); err != nil {
		t.Fatal(err)
	}
	if gotText != "from archived rollout" {
		t.Fatalf("gotText = %q, want %q", gotText, "from archived rollout")
	}
}
