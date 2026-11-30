package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sean2077/feishu-bot/internal/process"
)

func writePaneFile(t *testing.T, root, sub, name string, payload map[string]any) {
	t.Helper()
	dir := filepath.Join(root, sub)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPaneRegistryDirRespectsEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENT_PANES_DIR", dir)
	if got := PaneRegistryDir(); got != dir {
		t.Fatalf("PaneRegistryDir = %q, want %q", got, dir)
	}
}

func TestFindLivePaneEntryClaudeAndAgy(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENT_PANES_DIR", root)
	pid := os.Getpid()
	started, _ := process.StartTime(pid)

	// Older claude entry + newer claude entry + dead PID entry + agy entry in _nosock.
	writePaneFile(t, root, "inst-1", "10.json", map[string]any{
		"version": 1, "harness": "claude", "pane_id": 10, "pid": pid,
		"session_id": "sess-claude", "updated_at": 1700000100,
		"native": map[string]any{"messaging_socket": "/tmp/old.sock", "messaging_token": "old-tok"},
	})
	writePaneFile(t, root, "inst-1", "11.json", map[string]any{
		"version": 1, "harness": "claude", "pane_id": "11", "pid": pid,
		"session_id": "sess-claude", "updated_at": 1700000200,
		"native": map[string]any{"messaging_socket": "/tmp/new.sock", "messaging_token": "new-tok"},
	})
	writePaneFile(t, root, "inst-1", "12.json", map[string]any{
		"version": 1, "harness": "claude", "pane_id": 12, "pid": 1 << 30,
		"session_id": "sess-claude", "updated_at": 1700000900,
		"native": map[string]any{"messaging_socket": "/tmp/dead.sock", "messaging_token": "dead-tok"},
	})
	writePaneFile(t, root, "_nosock", "conv-agy.json", map[string]any{
		"version": 1, "harness": "agy", "pid": pid, "cwd": "/example/work",
		"session_id": "conv-agy", "session_name": "agy-demo", "updated_at": "2026-11-30T10:00:00Z",
		"native": map[string]any{"ls_address": "127.0.0.1:41234", "csrf_token": "csrf-secret", "conversation_id": "conv-agy"},
	})

	entry, gotStarted, ok := FindLivePaneEntry("", "claude", "sess-claude", pid, started)
	if !ok || entry.Native.MessagingSocket != "/tmp/new.sock" || entry.Native.MessagingToken != "new-tok" {
		t.Fatalf("claude pane entry = %+v %v", entry, ok)
	}
	if started != 0 && gotStarted != started {
		t.Fatalf("start time = %d, want %d", gotStarted, started)
	}

	// Start time mismatch rejects PID reuse when OS reports start time.
	if started != 0 {
		if _, _, ok := FindLivePaneEntry("", "claude", "sess-claude", pid, started+1); ok {
			t.Fatal("mismatched start time was accepted")
		}
	}

	// Harness isolation: agy entry is not returned for claude and vice versa.
	if _, _, ok := FindLivePaneEntry("", "claude", "conv-agy", 0, 0); ok {
		t.Fatal("agy entry matched claude lookup")
	}
	agyEntry, _, ok := FindLivePaneEntry("", "agy", "conv-agy", 0, 0)
	if !ok || agyEntry.Native.LSAddress != "127.0.0.1:41234" || agyEntry.Native.CSRFToken != "csrf-secret" || agyEntry.SessionName != "agy-demo" {
		t.Fatalf("agy pane entry = %+v %v", agyEntry, ok)
	}
}
