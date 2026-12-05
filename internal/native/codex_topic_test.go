package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestLocalCodexTranscriptBindsThreadProfileAndPublicAnswer(t *testing.T) {
	profile := t.TempDir()
	id := "00000000-0000-4000-8000-000000000001"
	dir := filepath.Join(profile, "sessions", "2026", "12", "05")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-time-"+id+".jsonl")
	work := t.TempDir()
	head, _ := json.Marshal(map[string]any{"type": "session_meta", "payload": map[string]string{"id": id, "cwd": work}})
	data := string(head) + "\n" + `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"done"}]}}` + "\n" + `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"interim"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	tr, err := CodexTranscript(profile, id, "")
	if err != nil || tr.CWD != work {
		t.Fatal(tr, err)
	}
	answer, err := LastCodexAssistantText(tr.Path)
	if err != nil || answer != "done" {
		t.Fatal(answer, err)
	}
	if _, err := CodexTranscript(profile, "00000000-0000-4000-8000-000000000002", path); err == nil {
		t.Fatal("wrong thread accepted")
	}
	if _, err := CodexTranscript(t.TempDir(), id, path); err == nil {
		t.Fatal("wrong profile accepted")
	}
}

func TestCodexLoadedDaemonBlocksTerminalRelease(t *testing.T) {
	for _, tc := range []struct {
		replies []string
		ok      bool
	}{
		{[]string{`{"id":1,"result":{}}`, `{"id":2,"result":{"data":["other"],"nextCursor":"next"}}`, `{"id":3,"result":{"data":["target"]}}`}, false},
		{[]string{`{"id":1,"result":{}}`, `{"id":2,"result":{"data":[]}}`}, true},
		{[]string{`{"id":1,"result":{}}`, `{"id":2,"result":{"unrecognized":[]}}`}, false},
	} {
		i := 0
		err := checkCodexLoaded("target", func(v any) error {
			b, _ := json.Marshal(v)
			if strings.Contains(string(b), "resume") {
				t.Fatal("release performed a mutating probe")
			}
			return nil
		}, func(v any) error {
			if i == len(tc.replies) {
				return errors.New("unexpected read")
			}
			err := json.Unmarshal([]byte(tc.replies[i]), v)
			i++
			return err
		})
		if (err == nil) != tc.ok {
			t.Fatalf("replies=%v err=%v", tc.replies, err)
		}
	}
}

// This uses the installed queue command and a synthetic local history file.
// No model, account or Feishu connection is needed.
func TestRealCodexQueueIntoIsolatedThread(t *testing.T) {
	binary := os.Getenv("CODEX_NATIVE_PATH")
	if binary == "" {
		t.Skip("set CODEX_NATIVE_PATH to a CLI with queue support")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	profile := filepath.Join(home, ".codex")
	work := t.TempDir()
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "APPDATA", "LOCALAPPDATA"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(key, "http://127.0.0.1:9")
	}
	t.Setenv("CODEX_HOME", profile)
	dir := filepath.Join(profile, "sessions", "2026", "12", "05")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	id := core.NewID()
	meta := map[string]any{"timestamp": "2026-12-05T00:00:00Z", "type": "session_meta", "payload": map[string]any{"id": id, "timestamp": "2026-12-05T00:00:00Z", "cwd": work, "originator": "codex_cli_rs", "cli_version": "0.172.0", "source": "cli", "model_provider": "openai", "base_instructions": map[string]string{"text": "local queue fixture"}}}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-05T00-00-00-"+id+".jsonl"), append(b, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	c := core.Config{Runtime: core.RuntimeConfig{CodexExecutable: binary}}
	outcome, err := SendCodex(context.Background(), c, profile, work, id, "Local queue fixture; no model turn requested.")
	if outcome != InboxSubmitted || err != nil {
		t.Fatalf("queue = %v, %v", outcome, err)
	}
}
