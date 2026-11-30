package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sean2077/feishu-bot/internal/core"
	nativepkg "github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/store"
)

func agyFixture(t *testing.T) (*fixture, string, string) {
	t.Helper()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Point CLAUDE_CONFIG_DIR at a non-existent directory to prove agy adoption
	// never requires a Claude Code transcript or config directory.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "missing-claude"))
	t.Setenv("AGENT_PANES_DIR", t.TempDir())
	f := newFixture(t, func(c *core.Config) {
		c.Projects[0].NativeConfig = "inherit"
		c.DMs[0].AdoptRoots = []string{work}
		c.AdoptedArchiveMS = 7 * 86400000
	})
	f.tr.fetchHook = func(_ context.Context, id string, room core.Room) (*core.Message, error) {
		return &core.Message{ID: id, ChatID: room.ChatID, ChatType: "p2p", SenderID: "app", SenderIsSelf: true, ThreadID: "omt_agy", RootID: room.Thread}, nil
	}
	return f, work, "conv-agy-12345678"
}

func TestTopicReplyTruncatesAndAttachesMarkdown(t *testing.T) {
	f, _, nativeID, result := relayFixture(t)
	f.g.adoptSender = func(context.Context, string, string, string) (nativepkg.InboxOutcome, error) {
		return nativepkg.InboxSubmitted, nil
	}
	f.send(relayMessage(f, "om_attach_reply", "hello", result.RootMessageID))
	record, _, _ := f.s.AdoptedTopicByNative(nativeID)
	waitFor(t, "forwarded row", func() bool {
		_, _, found, err := f.s.Forwarded(record.Room, "om_attach_reply")
		return err == nil && found
	})

	var uploadedBody string
	var uploadedPath string
	f.tr.fileHook = func(_ context.Context, path string) (string, error) {
		uploadedPath = path
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		uploadedBody = string(data)
		return "om_file_1", nil
	}
	f.g.config.Limits.TextChars = 80
	long := strings.Repeat("甲", 200)
	reply := f.g.TopicReply(context.Background(), core.TopicReplyRequest{
		Kind: core.ControlKindReply, ID: core.NewID(), At: time.Now().UnixMilli(),
		Native: nativeID, MessageID: "om_attach_reply", Text: long,
	})
	if !reply.OK || !reply.Truncated || len(reply.Warnings) != 1 || !strings.Contains(reply.Warnings[0], "完整正文文件") {
		t.Fatalf("reply = %+v", reply)
	}
	if uploadedBody != long {
		t.Fatalf("uploaded attachment length = %d, want %d", len(uploadedBody), len(long))
	}
	if _, err := os.Stat(uploadedPath); !os.IsNotExist(err) {
		t.Fatalf("temporary export file was not removed: %v", err)
	}
	f.tr.mu.Lock()
	last := f.tr.notices[len(f.tr.notices)-1]
	f.tr.mu.Unlock()
	if !strings.Contains(last, "完整正文见附件") || utf8.RuneCountInString(last) > 80 {
		t.Fatalf("preview = %q (runes=%d)", last, utf8.RuneCountInString(last))
	}

	// Upload failure degrades gracefully with a warning without failing the reply.
	f.send(relayMessage(f, "om_attach_fail", "hello2", result.RootMessageID))
	waitFor(t, "forwarded row 2", func() bool {
		_, _, found, err := f.s.Forwarded(record.Room, "om_attach_fail")
		return err == nil && found
	})
	f.tr.fileHook = func(context.Context, string) (string, error) {
		return "", errors.New("upload unsupported")
	}
	reply2 := f.g.TopicReply(context.Background(), core.TopicReplyRequest{
		Kind: core.ControlKindReply, ID: core.NewID(), At: time.Now().UnixMilli(),
		Native: nativeID, MessageID: "om_attach_fail", Text: long,
	})
	if !reply2.OK || !reply2.Truncated || len(reply2.Warnings) != 1 || !strings.Contains(reply2.Warnings[0], "附件上传失败") {
		t.Fatalf("fallback warning reply = %+v", reply2)
	}
}

func TestNotifyLongSummaryAttachesFullMarkdown(t *testing.T) {
	f, work, nativeID := adoptFixture(t)
	f.g.config.Limits.TextChars = 100
	var uploads []string
	f.tr.fileHook = func(_ context.Context, path string) (string, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		uploads = append(uploads, string(data))
		return "om_notify_file", nil
	}
	longCreate := strings.Repeat("乙", 240)
	first := f.g.Notify(context.Background(), notifyRequest(nativeID, work, longCreate))
	if !first.OK || !first.Created || !first.Truncated || len(uploads) != 1 || uploads[0] != longCreate {
		t.Fatalf("first long notify: %+v uploads=%d", first, len(uploads))
	}
	f.tr.mu.Lock()
	firstPreview := f.tr.notices[len(f.tr.notices)-1]
	f.tr.mu.Unlock()
	if !strings.Contains(firstPreview, "完整正文见附件") || utf8.RuneCountInString(firstPreview) > 100 {
		t.Fatalf("first preview = %q", firstPreview)
	}

	longAppend := strings.Repeat("丙", 260)
	req2 := notifyRequest(nativeID, work, longAppend)
	req2.Title = "阶段报告"
	second := f.g.Notify(context.Background(), req2)
	if !second.OK || second.Created || !second.Truncated || len(uploads) != 2 || !strings.Contains(uploads[1], longAppend) {
		t.Fatalf("second long notify: %+v uploads=%d", second, len(uploads))
	}
}

func TestRelayWrapperMentionsStopHookAndFromTranscript(t *testing.T) {
	f, _, _, _ := relayFixture(t)
	text := f.g.relayWrapper(core.Message{ID: "om_hook_note", Text: "ping"}, adoptEndpoint{})
	for _, want := range []string{
		"[来自飞书私聊话题，网关已校验为 owner 本人]",
		"消息ID: om_hook_note",
		"Stop hook",
		"feishu-bot topic reply --message-id om_hook_note --text-file -",
		"--from-transcript",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("wrapper missing %q:\n%s", want, text)
		}
	}
}

func TestDiscoverLiveHolderUsesPaneRegistryFallback(t *testing.T) {
	configDir := t.TempDir()
	panesDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("AGENT_PANES_DIR", panesDir)

	pid := os.Getpid()
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": pid, "sessionId": "native-pane", "entrypoint": "cli", "status": "idle",
		"messagingSocketPath": "/tmp/pane.sock", "updatedAt": 10,
	})
	instDir := filepath.Join(panesDir, "inst-a")
	if err := os.MkdirAll(instDir, 0700); err != nil {
		t.Fatal(err)
	}
	paneJSON, _ := json.Marshal(map[string]any{
		"version": 1, "harness": "claude", "pane_id": "7", "pid": pid,
		"session_id": "native-pane", "updated_at": 1700000100,
		"native": map[string]any{
			"messaging_socket": "/tmp/pane.sock",
			"messaging_token":  "pane-secret-token",
		},
	})
	if err := os.WriteFile(filepath.Join(instDir, "7.json"), paneJSON, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate Windows/macOS where /proc is unavailable (env returns nil).
	holder, ok := discoverLiveHolder("native-pane", func(int) map[string]string { return nil })
	if !ok || holder.PID != pid || holder.Socket != "/tmp/pane.sock" || holder.Token != "pane-secret-token" {
		t.Fatalf("pane registry fallback holder = %+v %v", holder, ok)
	}

	// Socket mismatch in pane registry must not override session registry socket.
	mismatchJSON, _ := json.Marshal(map[string]any{
		"version": 1, "harness": "claude", "pane_id": "7", "pid": pid,
		"session_id": "native-pane", "updated_at": 1700000200,
		"native": map[string]any{
			"messaging_socket": "/tmp/other.sock",
			"messaging_token":  "other-token",
		},
	})
	if err := os.WriteFile(filepath.Join(instDir, "7.json"), mismatchJSON, 0600); err != nil {
		t.Fatal(err)
	}
	holder, ok = discoverLiveHolder("native-pane", func(int) map[string]string { return nil })
	if !ok || holder.relay() {
		t.Fatalf("mismatched pane socket should not populate relay: %+v %v", holder, ok)
	}
}

func TestAgyNotifyLiveRelayPersistAndNoTokenLeak(t *testing.T) {
	f, work, nativeID := agyFixture(t)
	var logs []string
	f.g.logger = func(event string, detail core.Args) {
		data, _ := json.Marshal(detail)
		logs = append(logs, event+" "+string(data))
	}
	pid := os.Getpid()
	started, _ := process.StartTime(pid)
	req := core.NotifyRequest{
		Kind:          core.ControlKindNotify,
		ID:            core.NewID(),
		At:            time.Now().UnixMilli(),
		User:          "member",
		Native:        nativeID,
		Harness:       "agy",
		CWD:           work,
		HolderPID:     pid,
		HolderStarted: started,
		Title:         "agy 协作",
		SessionName:   "agy-demo",
		Summary:       "initial agy summary",
		ConfigPath:    fixtureConfigPath(t),
		AgyLSAddress:  "127.0.0.1:41001",
		AgyCSRFToken:  "agy-csrf-secret-value",
	}
	res := f.g.Notify(context.Background(), req)
	if !res.OK || !res.Created || res.State != store.AdoptedOpen {
		t.Fatalf("agy notify create: %+v", res)
	}
	// Root card must note live-relay-only semantics.
	if len(f.tr.userCards) != 1 {
		t.Fatalf("root cards = %d", len(f.tr.userCards))
	}
	cardJSON, _ := json.Marshal(f.tr.userCards[0].card)
	if !strings.Contains(string(cardJSON), "Antigravity (agy) · 仅在线终端中继（终端退出后不支持网关续跑）") {
		t.Fatalf("agy root card missing notice: %s", cardJSON)
	}
	record, found, err := f.s.AdoptedTopicByNative(nativeID)
	if err != nil || !found || record.EffectiveHarness() != "agy" {
		t.Fatalf("agy record = %+v %v %v", record, found, err)
	}

	// Persisted endpoint file exists with 0600 and survives simulated restart.
	path := endpointPathFor(t, f.g, nativeID)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("agy endpoint file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("endpoint mode = %v", info.Mode().Perm())
	}
	f.g.clearAdoptEndpoint(record.Room)
	f.g.restoreAdoptEndpoints()
	ep, ok := f.g.endpointFor(record.Room)
	if !ok || !ep.Restored || ep.Harness != "agy" || ep.AgyLSAddress != "127.0.0.1:41001" || ep.AgyCSRFToken != "agy-csrf-secret-value" {
		t.Fatalf("restored agy endpoint: %+v %v", ep, ok)
	}

	// Owner topic message dispatches through agySender, not adoptSender or Claude worker.
	var gotAddr, gotCSRF, gotConv, gotText string
	f.g.agySender = func(_ context.Context, _, addr, csrf, conv, text string) (nativepkg.InboxOutcome, error) {
		gotAddr, gotCSRF, gotConv, gotText = addr, csrf, conv, text
		return nativepkg.InboxSubmitted, nil
	}
	f.g.adoptSender = func(context.Context, string, string, string) (nativepkg.InboxOutcome, error) {
		t.Fatal("claude adoptSender must not be called for agy topic")
		return nativepkg.InboxNotSent, nil
	}
	msg := core.Message{
		ID: "om_agy_in_1", ChatID: "oc_adopted", ChatType: "p2p", SenderID: "member",
		ThreadID: "omt_agy", RootID: res.RootMessageID, Text: "ping agy",
		Time: time.Now().UnixMilli(), Resources: []core.Resource{},
	}
	f.send(msg)
	if gotAddr != "127.0.0.1:41001" || gotCSRF != "agy-csrf-secret-value" || gotConv != nativeID || !strings.Contains(gotText, "ping agy") {
		t.Fatalf("agySender args = %q %q %q %q", gotAddr, gotCSRF, gotConv, gotText)
	}
	if f.starts.Load() != 0 {
		t.Fatal("agy relay launched a Claude worker")
	}

	// Topic reply completes the forwarded message.
	reply := f.g.TopicReply(context.Background(), core.TopicReplyRequest{
		Kind: core.ControlKindReply, ID: core.NewID(), At: time.Now().UnixMilli(),
		Native: nativeID, Harness: "agy", MessageID: "om_agy_in_1", Text: "pong from agy",
	})
	if !reply.OK || reply.MessageID == "" {
		t.Fatalf("agy topic reply = %+v", reply)
	}

	// Verify CSRF token never entered audit rows or logs.
	rows, err := f.s.DB.Query("SELECT event,detail FROM audit")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var event, detail string
		if rows.Scan(&event, &detail) == nil {
			logs = append(logs, event+" "+detail)
		}
	}
	for _, entry := range logs {
		if strings.Contains(entry, "agy-csrf-secret-value") || strings.Contains(entry, "127.0.0.1:41001") {
			t.Fatalf("agy credential leaked into audit/log: %s", entry)
		}
	}
}

func TestAgyOfflineNeverLaunchesClaudeWorkerAndNotifiesOnce(t *testing.T) {
	f, work, nativeID := agyFixture(t)
	res := f.g.Attach(context.Background(), core.AttachRequest{
		Kind: core.ControlKindAttach, ID: core.NewID(), At: time.Now().UnixMilli(),
		User: "member", Native: nativeID, Harness: "agy", CWD: work,
		HolderPID: 1 << 30, // Dead PID simulating exited terminal.
	})
	if !res.OK {
		t.Fatalf("agy attach: %+v", res)
	}

	// Send two owner messages while terminal is offline.
	for _, id := range []string{"om_agy_off_1", "om_agy_off_2"} {
		f.send(core.Message{
			ID: id, ChatID: "oc_adopted", ChatType: "p2p", SenderID: "member",
			ThreadID: "omt_agy", RootID: res.RootMessageID, Text: "are you there?",
			Time: time.Now().UnixMilli(), Resources: []core.Resource{},
		})
	}
	waitFor(t, "agy offline notice", func() bool {
		return noticeContains(f, agyOfflineNotice)
	})
	if f.starts.Load() != 0 {
		t.Fatalf("offline agy topic launched %d Claude workers", f.starts.Load())
	}
	// Ensure notice was posted only once.
	f.tr.mu.Lock()
	count := 0
	for _, n := range f.tr.notices {
		if n == agyOfflineNotice {
			count++
		}
	}
	f.tr.mu.Unlock()
	if count != 1 {
		t.Fatalf("offline notice count = %d, want 1", count)
	}
	// Direct adoptionHold safety net also blocks dispatch.
	room, ok := f.g.roomFromKey(res.Room)
	if !ok || !f.g.adoptionHold(room) {
		t.Fatalf("adoptionHold did not block offline agy room")
	}

	// Sending /new switches away from the adopted agy session so normal Claude
	// conversation works again if the user explicitly asks for it.
	f.send(core.Message{
		ID: "om_agy_new", ChatID: "oc_adopted", ChatType: "p2p", SenderID: "member",
		ThreadID: "omt_agy", RootID: res.RootMessageID, Text: "/new",
		Time: time.Now().UnixMilli(), Resources: []core.Resource{},
	})
	waitFor(t, "new session notice", func() bool {
		return noticeContains(f, "已新建本聊天会话")
	})
	if f.g.adoptionHold(room) {
		t.Fatal("/new did not release agy adoption hold")
	}
}
