package native

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Transcript is the local Claude Code session record needed to adopt a
// running terminal session: where it ran and the model it last used.
type Transcript struct {
	Path  string
	CWD   string
	Model string
}

const (
	transcriptScanLimit = 16 << 20
	transcriptTailLimit = 4 << 20
)

func validSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, ch := range id {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

// EncodeProjectDir mirrors Claude Code's project directory encoding: every
// ASCII alphanumeric byte is kept, every other character becomes '-'.
func EncodeProjectDir(cwd string) string {
	var out strings.Builder
	for _, ch := range cwd {
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' {
			out.WriteRune(ch)
		} else {
			out.WriteByte('-')
		}
	}
	return out.String()
}

// SameProjectDir compares two encoded project directory names with the case
// sensitivity of the host filesystem.
func SameProjectDir(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// LocateTranscript finds the single JSONL transcript for nativeID below the
// Claude configuration directory. The startup cwd is read from the first
// record that carries it and must agree with the encoded project directory;
// ambiguity or disagreement is rejected rather than guessed.
func LocateTranscript(configDir, nativeID string) (Transcript, error) {
	if !validSessionID(nativeID) {
		return Transcript{}, errors.New("invalid native session ID")
	}
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return Transcript{}, errors.New("cannot read the Claude projects directory")
	}
	matches := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(projects, entry.Name(), nativeID+".jsonl")
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() {
			matches = append(matches, path)
		}
	}
	if len(matches) == 0 {
		return Transcript{}, errors.New("local Claude Code transcript was not found")
	}
	if len(matches) > 1 {
		return Transcript{}, errors.New("local Claude Code transcript has multiple matches")
	}
	path := matches[0]
	cwd, err := firstCWD(path)
	if err != nil {
		return Transcript{}, err
	}
	if !filepath.IsAbs(cwd) {
		return Transcript{}, errors.New("local Claude Code transcript has no absolute working directory")
	}
	expected := EncodeProjectDir(cwd)
	actual := filepath.Base(filepath.Dir(path))
	if !SameProjectDir(actual, expected) {
		return Transcript{}, errors.New("local Claude Code transcript directory does not match its working directory")
	}
	return Transcript{Path: path, CWD: cwd, Model: lastModel(path)}, nil
}

func firstCWD(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("cannot read the local Claude Code transcript")
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, transcriptScanLimit))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		var record struct {
			CWD string `json:"cwd"`
		}
		if json.Unmarshal(scanner.Bytes(), &record) == nil && record.CWD != "" {
			return record.CWD, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", errors.New("cannot read the local Claude Code transcript")
	}
	return "", errors.New("local Claude Code transcript has no working directory")
}

func readTailLines(path string, maxBytes int64) ([][]byte, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("transcript path is empty")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("transcript path is not a regular file")
	}
	if info.Size() <= 0 {
		return nil, nil
	}
	offset := int64(0)
	partial := false
	if info.Size() > maxBytes {
		offset = info.Size() - maxBytes
		partial = true
	}
	if _, err = file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(data, []byte{'\n'})
	if partial && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines, nil
}

func lastModel(path string) string {
	lines, err := readTailLines(path, transcriptTailLimit)
	if err != nil {
		return ""
	}
	model := ""
	for i := len(lines) - 1; i >= 0; i-- {
		var record struct {
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(lines[i], &record) == nil && record.Message.Model != "" {
			model = record.Message.Model
			break
		}
	}
	return model
}

// LastAssistantText reads the bounded tail of a Claude Code JSONL transcript
// and returns the latest assistant message's public text content. Thinking,
// redacted_thinking, tool_use, tool_result, and sidechain entries are skipped.
func LastAssistantText(path string) (string, error) {
	lines, err := readTailLines(path, transcriptTailLimit)
	if err != nil {
		return "", errors.New("cannot read local Claude Code transcript")
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var record struct {
			Type            string `json:"type"`
			IsSidechain     bool   `json:"isSidechain"`
			ParentToolUseID string `json:"parent_tool_use_id"`
			Message         struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		if record.IsSidechain || record.ParentToolUseID != "" {
			continue
		}
		if record.Type != "assistant" && !(record.Type == "" && record.Message.Role == "assistant") {
			continue
		}
		if text := extractClaudeAssistantContent(record.Message.Content); text != "" {
			return text, nil
		}
	}
	return "", errors.New("no assistant text found in Claude Code transcript")
}

func extractClaudeAssistantContent(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(raw, &plain) == nil {
		return strings.TrimSpace(plain)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Type != "text" {
			continue
		}
		if trimmed := strings.TrimSpace(block.Text); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}

// LastAgyAssistantText reads the bounded tail of an Antigravity (agy) JSONL
// transcript and returns the latest MODEL *_RESPONSE entry with non-empty
// string content. When path points at transcript.jsonl and a sibling
// transcript_full.jsonl exists in the same directory, the full file is
// preferred because transcript.jsonl truncates long content fields.
func LastAgyAssistantText(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("agy transcript path is empty")
	}
	target := path
	if filepath.Base(path) == "transcript.jsonl" {
		sibling := filepath.Join(filepath.Dir(path), "transcript_full.jsonl")
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() {
			target = sibling
		}
	}
	lines, err := readTailLines(target, transcriptTailLimit)
	if err != nil {
		return "", errors.New("cannot read local agy transcript")
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var record struct {
			Source  string          `json:"source"`
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		if record.Source != "MODEL" || !strings.HasSuffix(record.Type, "_RESPONSE") {
			continue
		}
		var content string
		if json.Unmarshal(record.Content, &content) != nil {
			continue
		}
		if trimmed := strings.TrimSpace(content); trimmed != "" {
			return trimmed, nil
		}
	}
	return "", errors.New("no assistant response found in agy transcript")
}

// LocateAgyTranscript locates the local Antigravity (agy) transcript for
// conversationID, preferring transcript_full.jsonl over transcript.jsonl.
// Default appDataDir uses $ANTIGRAVITY_APP_DATA_DIR or ~/.gemini/antigravity-cli.
func LocateAgyTranscript(appDataDir, conversationID string) (string, error) {
	if !validSessionID(conversationID) {
		return "", errors.New("invalid agy conversation ID")
	}
	base := strings.TrimSpace(appDataDir)
	if base == "" {
		base = strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR"))
	}
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("cannot determine agy app data directory")
		}
		base = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	logsDir := filepath.Join(base, "brain", conversationID, ".system_generated", "logs")
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		candidate := filepath.Join(logsDir, name)
		info, err := os.Lstat(candidate)
		if err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", errors.New("local agy transcript was not found")
}
