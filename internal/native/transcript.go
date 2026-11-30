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
	transcriptScanLimit        = 16 << 20
	transcriptTailInitialLimit = 64 << 10
	transcriptTailLimit        = 4 << 20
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

// scanTranscriptTail progressively reads the tail of path from EOF backwards
// starting at 64 KiB and expanding 4x (256 KiB -> 1 MiB -> 4 MiB, capped at
// maxTail). Each iteration scans only newly uncovered complete lines without
// re-reading previously checked tail lines, and drops the potentially partial
// first line whenever offset > 0.
func scanTranscriptTail(path string, maxTail int64, match func(line []byte) (string, bool)) (string, bool, error) {
	if strings.TrimSpace(path) == "" {
		return "", false, errors.New("transcript path is empty")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("transcript path is not a regular file")
	}
	size := info.Size()
	if size <= 0 {
		return "", false, nil
	}
	limit := maxTail
	if limit <= 0 {
		limit = transcriptTailLimit
	}
	if limit > size {
		limit = size
	}
	window := int64(transcriptTailInitialLimit)
	if window > limit {
		window = limit
	}
	end := size
	for {
		offset := size - window
		if end <= offset {
			break
		}
		buf := make([]byte, end-offset)
		n, readErr := file.ReadAt(buf, offset)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", false, readErr
		}
		buf = buf[:n]
		scanBuf := buf
		nextEnd := end
		if offset > 0 {
			firstNL := bytes.IndexByte(buf, '\n')
			if firstNL < 0 {
				// Entire window lies inside a single line wider than end-offset;
				// keep end unchanged and expand to include its start.
				scanBuf = nil
			} else {
				scanBuf = buf[firstNL+1:]
				nextEnd = offset + int64(firstNL)
			}
		} else {
			nextEnd = 0
		}
		for len(scanBuf) > 0 {
			idx := bytes.LastIndexByte(scanBuf, '\n')
			var line []byte
			if idx < 0 {
				line = scanBuf
				scanBuf = nil
			} else {
				line = scanBuf[idx+1:]
				scanBuf = scanBuf[:idx]
			}
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			if val, ok := match(line); ok {
				return val, true, nil
			}
		}
		end = nextEnd
		if offset == 0 || window >= limit {
			break
		}
		if window > limit/4 {
			window = limit
		} else {
			window *= 4
		}
	}
	return "", false, nil
}

func lastModel(path string) string {
	model, _, err := scanTranscriptTail(path, transcriptTailLimit, func(line []byte) (string, bool) {
		if !bytes.Contains(line, []byte(`"model"`)) {
			return "", false
		}
		var record struct {
			Message struct {
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &record) == nil && record.Message.Model != "" {
			return record.Message.Model, true
		}
		return "", false
	})
	if err != nil {
		return ""
	}
	return model
}

// LastAssistantText reads the bounded tail of a Claude Code JSONL transcript
// and returns the latest assistant message's public text content. Thinking,
// redacted_thinking, tool_use, tool_result, and sidechain entries are skipped.
func LastAssistantText(path string) (string, error) {
	text, found, err := scanTranscriptTail(path, transcriptTailLimit, func(line []byte) (string, bool) {
		if !bytes.Contains(line, []byte(`"assistant"`)) {
			return "", false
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
			return "", false
		}
		if record.IsSidechain || record.ParentToolUseID != "" {
			return "", false
		}
		if record.Type != "assistant" && !(record.Type == "" && record.Message.Role == "assistant") {
			return "", false
		}
		if extracted := extractClaudeAssistantContent(record.Message.Content); extracted != "" {
			return extracted, true
		}
		return "", false
	})
	if err != nil {
		return "", errors.New("cannot read local Claude Code transcript")
	}
	if !found {
		return "", errors.New("no assistant text found in Claude Code transcript")
	}
	return text, nil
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
	text, found, err := scanTranscriptTail(target, transcriptTailLimit, func(line []byte) (string, bool) {
		if !bytes.Contains(line, []byte(`"MODEL"`)) || !bytes.Contains(line, []byte(`_RESPONSE"`)) {
			return "", false
		}
		var record struct {
			Source  string          `json:"source"`
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(line, &record) != nil {
			return "", false
		}
		if record.Source != "MODEL" || !strings.HasSuffix(record.Type, "_RESPONSE") {
			return "", false
		}
		var content string
		if json.Unmarshal(record.Content, &content) != nil {
			return "", false
		}
		if trimmed := strings.TrimSpace(content); trimmed != "" {
			return trimmed, true
		}
		return "", false
	})
	if err != nil {
		return "", errors.New("cannot read local agy transcript")
	}
	if !found {
		return "", errors.New("no assistant response found in agy transcript")
	}
	return text, nil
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
