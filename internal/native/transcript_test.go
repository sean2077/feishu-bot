package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func transcriptFixture(t *testing.T, cwd string) (string, string) {
	t.Helper()
	config := t.TempDir()
	native := "11111111-2222-3333-4444-555555555555"
	dir := filepath.Join(config, "projects", EncodeProjectDir(cwd))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, native+".jsonl")
	lines := []string{
		`{"type":"mode","mode":"normal","sessionId":"` + native + `"}`,
		`{"type":"user","cwd":` + quote(cwd) + `,"message":{"role":"user"}}`,
		`{"type":"assistant","cwd":` + quote(cwd) + `,"message":{"role":"assistant","model":"model-a"}}`,
		`{"type":"assistant","cwd":` + quote(cwd) + `,"message":{"role":"assistant","model":"model-b"}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return config, native
}

func quote(s string) string {
	data, _ := json.Marshal(s)
	return string(data)
}

func TestLocateTranscript(t *testing.T) {
	cwd := t.TempDir()
	config, native := transcriptFixture(t, cwd)
	tr, err := LocateTranscript(config, native)
	if err != nil {
		t.Fatal(err)
	}
	if tr.CWD != cwd || tr.Model != "model-b" || !strings.HasSuffix(tr.Path, native+".jsonl") {
		t.Fatalf("transcript: %+v", tr)
	}
}

func TestLocateTranscriptRejectsAmbiguityAndMismatch(t *testing.T) {
	cwd := t.TempDir()
	config, native := transcriptFixture(t, cwd)
	other := filepath.Join(config, "projects", "wrong-dir")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, native+".jsonl"), []byte(`{"cwd":`+quote(cwd)+`}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LocateTranscript(config, native); err == nil || !strings.Contains(err.Error(), "multiple") {
		t.Fatalf("ambiguous transcript accepted: %v", err)
	}
	if _, err := LocateTranscript(config, "../escape"); err == nil {
		t.Fatal("path traversal native ID accepted")
	}
	if _, err := LocateTranscript(config, "missing-native"); err == nil {
		t.Fatal("missing transcript accepted")
	}
}

func TestLocateTranscriptVerifiesEncodedDirectory(t *testing.T) {
	cwd := t.TempDir()
	config := t.TempDir()
	native := "session-mismatch"
	dir := filepath.Join(config, "projects", "not-the-cwd")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, native+".jsonl"), []byte(`{"cwd":`+quote(cwd)+`}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LocateTranscript(config, native); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched project directory accepted: %v", err)
	}
}

func TestEncodeProjectDir(t *testing.T) {
	cases := map[string]string{
		`C:\Users\admin\Workspace\project`: "C--Users-admin-Workspace-project",
		`/home/user/my_project.v2`:         "-home-user-my-project-v2",
		"plain":                            "plain",
	}
	for input, want := range cases {
		if got := EncodeProjectDir(input); got != want {
			t.Fatalf("EncodeProjectDir(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSameProjectDirFollowsHostCaseRules(t *testing.T) {
	if !SameProjectDir("encoded", "encoded") {
		t.Fatal("identical project directories differ")
	}
	got := SameProjectDir("encoded", "ENCODED")
	want := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if got != want {
		t.Fatalf("SameProjectDir case rule = %v on %s", got, runtime.GOOS)
	}
}

func TestLastAssistantTextClaude(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"question"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"internal"},{"type":"text","text":"earlier answer"}]}}`,
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"sidechain answer"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"role":"assistant","content":[{"type":"text","text":"subagent answer"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret"},{"type":"redacted_thinking","data":"abc"},{"type":"tool_use","id":"t1","name":"Bash"},{"type":"text","text":"first paragraph"},{"type":"tool_result","tool_use_id":"t1","content":"ignored"},{"type":"text","text":"second paragraph"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Read"}]}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LastAssistantText(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "first paragraph\n\nsecond paragraph"
	if got != want {
		t.Fatalf("LastAssistantText = %q, want %q", got, want)
	}

	// Plain string content works too.
	plainPath := filepath.Join(dir, "plain.jsonl")
	if err := os.WriteFile(plainPath, []byte(`{"type":"assistant","message":{"role":"assistant","content":"  plain reply  "}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := LastAssistantText(plainPath); err != nil || got != "plain reply" {
		t.Fatalf("plain LastAssistantText = %q, %v", got, err)
	}

	// Missing assistant text returns an error.
	emptyPath := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(emptyPath, []byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"only thinking"}]}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LastAssistantText(emptyPath); err == nil {
		t.Fatal("expected error when no public text exists")
	}
}

func TestLastAgyAssistantTextPrefersFullSibling(t *testing.T) {
	dir := t.TempDir()
	compact := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	compactLines := []string{
		`{"source":"USER","type":"USER_INPUT","content":"hi"}`,
		`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"truncated...","truncated_fields":["content"]}`,
		`{"source":"MODEL","type":"GENERIC","content":"tool output should be skipped"}`,
	}
	fullLines := []string{
		`{"source":"USER","type":"USER_INPUT","content":"hi"}`,
		`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"full complete response body"}`,
		`{"source":"MODEL","type":"PLANNER_RESPONSE","thinking":"tool call only","tool_calls":[]}`,
		`{"source":"MODEL","type":"GENERIC","content":"tool output should be skipped"}`,
	}
	if err := os.WriteFile(compact, []byte(strings.Join(compactLines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(strings.Join(fullLines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LastAgyAssistantText(compact)
	if err != nil {
		t.Fatal(err)
	}
	if got != "full complete response body" {
		t.Fatalf("LastAgyAssistantText = %q, want full sibling content", got)
	}

	// Falls back to transcript.jsonl when transcript_full.jsonl is absent.
	if err := os.Remove(full); err != nil {
		t.Fatal(err)
	}
	got, err = LastAgyAssistantText(compact)
	if err != nil || got != "truncated..." {
		t.Fatalf("fallback LastAgyAssistantText = %q, %v", got, err)
	}
}

func TestLocateAgyTranscript(t *testing.T) {
	appDir := t.TempDir()
	convID := "conv-1234_abcd"
	logsDir := filepath.Join(appDir, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		t.Fatal(err)
	}
	compact := filepath.Join(logsDir, "transcript.jsonl")
	full := filepath.Join(logsDir, "transcript_full.jsonl")
	if err := os.WriteFile(compact, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := LocateAgyTranscript(appDir, convID)
	if err != nil || got != compact {
		t.Fatalf("compact locate = %q, %v", got, err)
	}
	if err := os.WriteFile(full, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = LocateAgyTranscript(appDir, convID)
	if err != nil || got != full {
		t.Fatalf("full locate = %q, %v", got, err)
	}
	// Env default works when appDataDir is empty.
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", appDir)
	got, err = LocateAgyTranscript("", convID)
	if err != nil || got != full {
		t.Fatalf("env locate = %q, %v", got, err)
	}
	// Path traversal rejected.
	if _, err := LocateAgyTranscript(appDir, "../escape"); err == nil {
		t.Fatal("path traversal conversation ID accepted")
	}
	if _, err := LocateAgyTranscript(appDir, "missing-conv"); err == nil {
		t.Fatal("missing agy transcript accepted")
	}
}

func buildPaddingLines(totalBytes int, template string) string {
	var b strings.Builder
	b.Grow(totalBytes + len(template) + 1)
	for b.Len() < totalBytes {
		b.WriteString(template)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestScanTranscriptTailProgressiveCases(t *testing.T) {
	dir := t.TempDir()
	padLine := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("p", 900) + `"}}`

	t.Run("match_within_64k_window", func(t *testing.T) {
		path := filepath.Join(dir, "small_window.jsonl")
		var b strings.Builder
		b.WriteString(buildPaddingLines(300<<10, padLine))
		b.WriteString(`{"type":"assistant","message":{"role":"assistant","model":"claude-old","content":[{"type":"text","text":"earlier"}]}}` + "\n")
		b.WriteString(buildPaddingLines(128<<10, padLine))
		b.WriteString(`{"type":"assistant","message":{"role":"assistant","model":"claude-new","content":[{"type":"text","text":"recent tail answer"}]}}` + "\n")
		b.WriteString(buildPaddingLines(2<<10, padLine))
		if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LastAssistantText(path)
		if err != nil || got != "recent tail answer" {
			t.Fatalf("LastAssistantText = %q, %v", got, err)
		}
		if model := lastModel(path); model != "claude-new" {
			t.Fatalf("lastModel = %q, want claude-new", model)
		}
	})

	t.Run("match_buried_over_256k_expands", func(t *testing.T) {
		path := filepath.Join(dir, "buried.jsonl")
		var b strings.Builder
		b.WriteString(buildPaddingLines(128<<10, padLine))
		b.WriteString(`{"type":"assistant","message":{"role":"assistant","model":"claude-buried","content":[{"type":"text","text":"deep buried answer"}]}}` + "\n")
		b.WriteString(buildPaddingLines(360<<10, padLine))
		if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LastAssistantText(path)
		if err != nil || got != "deep buried answer" {
			t.Fatalf("LastAssistantText = %q, %v", got, err)
		}
		if model := lastModel(path); model != "claude-buried" {
			t.Fatalf("lastModel = %q, want claude-buried", model)
		}
	})

	t.Run("large_line_spanning_64k_boundary", func(t *testing.T) {
		largeText := "HEAD-" + strings.Repeat("Z", 96<<10) + "-TAIL"
		assistantLine := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + largeText + `"}]}}`

		// Subcase A: large assistant line sits near EOF with trailing non-matching lines.
		pathWithTail := filepath.Join(dir, "spanning_with_tail.jsonl")
		var b strings.Builder
		b.WriteString(buildPaddingLines(128<<10, padLine))
		b.WriteString(assistantLine + "\n")
		b.WriteString(buildPaddingLines(12<<10, padLine))
		if err := os.WriteFile(pathWithTail, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LastAssistantText(pathWithTail)
		if err != nil || got != largeText {
			t.Fatalf("spanning with tail: err=%v len=%d want=%d", err, len(got), len(largeText))
		}

		// Subcase B: large assistant line is the final line (no trailing newline).
		pathAtEOF := filepath.Join(dir, "spanning_eof.jsonl")
		b.Reset()
		b.WriteString(buildPaddingLines(128<<10, padLine))
		b.WriteString(assistantLine)
		if err := os.WriteFile(pathAtEOF, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		got, err = LastAssistantText(pathAtEOF)
		if err != nil || got != largeText {
			t.Fatalf("spanning at EOF: err=%v len=%d want=%d", err, len(got), len(largeText))
		}
	})

	t.Run("agy_progressive_and_full_sibling", func(t *testing.T) {
		agyDir := filepath.Join(dir, "agy")
		if err := os.MkdirAll(agyDir, 0700); err != nil {
			t.Fatal(err)
		}
		compact := filepath.Join(agyDir, "transcript.jsonl")
		full := filepath.Join(agyDir, "transcript_full.jsonl")
		agyPad := `{"source":"USER","type":"USER_INPUT","content":"` + strings.Repeat("u", 900) + `"}`
		largeAgy := "AGY-" + strings.Repeat("A", 80<<10) + "-END"

		var b strings.Builder
		b.WriteString(buildPaddingLines(100<<10, agyPad))
		b.WriteString(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"` + largeAgy + `"}` + "\n")
		b.WriteString(buildPaddingLines(300<<10, agyPad))
		if err := os.WriteFile(compact, []byte(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"truncated..."}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := LastAgyAssistantText(compact)
		if err != nil || got != largeAgy {
			t.Fatalf("LastAgyAssistantText buried large line: err=%v len=%d want=%d", err, len(got), len(largeAgy))
		}
	})

	t.Run("respects_maxTail_cap", func(t *testing.T) {
		path := filepath.Join(dir, "capped.jsonl")
		var b strings.Builder
		b.WriteString(`{"type":"assistant","message":{"role":"assistant","content":"too-old"}}` + "\n")
		b.WriteString(buildPaddingLines(300<<10, padLine))
		if err := os.WriteFile(path, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
		_, found, err := scanTranscriptTail(path, 128<<10, func(line []byte) (string, bool) {
			if strings.Contains(string(line), "too-old") {
				return "too-old", true
			}
			return "", false
		})
		if err != nil || found {
			t.Fatalf("expected cap miss, got found=%v err=%v", found, err)
		}
	})
}

func BenchmarkLastAssistantTextProgressive(b *testing.B) {
	dir := b.TempDir()
	padLine := `{"type":"user","message":{"role":"user","content":"` + strings.Repeat("tool-output-chunk-", 60) + `"}}`
	prefix := buildPaddingLines(6<<20, padLine)

	nearPath := filepath.Join(dir, "near_6m.jsonl")
	{
		var sb strings.Builder
		sb.Grow(len(prefix) + 8192)
		sb.WriteString(prefix)
		sb.WriteString(`{"type":"assistant","message":{"role":"assistant","model":"claude-bench","content":[{"type":"text","text":"final concise answer"}]}}` + "\n")
		sb.WriteString(buildPaddingLines(4<<10, padLine))
		if err := os.WriteFile(nearPath, []byte(sb.String()), 0600); err != nil {
			b.Fatal(err)
		}
	}

	buriedPath := filepath.Join(dir, "buried_6m.jsonl")
	{
		var sb strings.Builder
		sb.Grow(len(prefix) + (320 << 10))
		sb.WriteString(prefix)
		sb.WriteString(`{"type":"assistant","message":{"role":"assistant","model":"claude-bench","content":[{"type":"text","text":"buried answer"}]}}` + "\n")
		sb.WriteString(buildPaddingLines(300<<10, padLine))
		if err := os.WriteFile(buriedPath, []byte(sb.String()), 0600); err != nil {
			b.Fatal(err)
		}
	}

	agyDir := filepath.Join(dir, "agy")
	if err := os.MkdirAll(agyDir, 0700); err != nil {
		b.Fatal(err)
	}
	agyCompact := filepath.Join(agyDir, "transcript.jsonl")
	agyFull := filepath.Join(agyDir, "transcript_full.jsonl")
	{
		agyPad := `{"source":"USER","type":"USER_INPUT","content":"` + strings.Repeat("agy-tool-output-", 60) + `"}`
		var sb strings.Builder
		sb.Grow(6<<20 + 8192)
		sb.WriteString(buildPaddingLines(6<<20, agyPad))
		sb.WriteString(`{"source":"MODEL","type":"PLANNER_RESPONSE","content":"agy final answer"}` + "\n")
		sb.WriteString(buildPaddingLines(4<<10, agyPad))
		if err := os.WriteFile(agyCompact, []byte("{}\n"), 0600); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(agyFull, []byte(sb.String()), 0600); err != nil {
			b.Fatal(err)
		}
	}

	b.Run("claude_tail_within_64k_on_6mb", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			got, err := LastAssistantText(nearPath)
			if err != nil || got != "final concise answer" {
				b.Fatalf("got=%q err=%v", got, err)
			}
		}
	})

	b.Run("claude_buried_300k_on_6mb", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			got, err := LastAssistantText(buriedPath)
			if err != nil || got != "buried answer" {
				b.Fatalf("got=%q err=%v", got, err)
			}
		}
	})

	b.Run("agy_tail_within_64k_on_6mb", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			got, err := LastAgyAssistantText(agyCompact)
			if err != nil || got != "agy final answer" {
				b.Fatalf("got=%q err=%v", got, err)
			}
		}
	})
}
