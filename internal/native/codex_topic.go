package native

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

// CodexTranscript reads only the metadata at the head of the selected local rollout.
// An explicit path must belong to the same Codex profile and thread.
func CodexTranscript(profile, id, path string) (Transcript, error) {
	if profile == "" || !core.ValidCodexThreadID(id) {
		return Transcript{}, errors.New("invalid Codex thread or profile")
	}
	var roots []string
	for _, sub := range []string{"sessions", "archived_sessions"} {
		if r, e := filepath.EvalSymlinks(filepath.Join(profile, sub)); e == nil {
			roots = append(roots, r)
		}
	}
	if len(roots) == 0 {
		return Transcript{}, errors.New("cannot locate Codex session directory")
	}
	if path == "" {
		var matches []string
		for _, r := range roots {
			for _, pat := range []string{
				filepath.Join(r, "*", "*", "*", "rollout-*-"+id+".jsonl"),
				filepath.Join(r, "rollout-*-"+id+".jsonl"),
			} {
				if m, e := filepath.Glob(pat); e == nil {
					matches = append(matches, m...)
				}
			}
		}
		if len(matches) != 1 {
			return Transcript{}, errors.New("could not uniquely locate the local Codex rollout; pass --transcript-path")
		}
		path = matches[0]
	}
	physical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Transcript{}, errors.New("Codex rollout is outside the session directory")
	}
	inside := false
	for _, r := range roots {
		if core.Inside(r, physical) {
			inside = true
			break
		}
	}
	if !inside {
		return Transcript{}, errors.New("Codex rollout is outside the session directory")
	}
	info, err := os.Stat(physical)
	if err != nil || !info.Mode().IsRegular() {
		return Transcript{}, errors.New("Codex rollout is unavailable")
	}
	f, err := os.Open(physical)
	if err != nil {
		return Transcript{}, err
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, transcriptTailLimit+1)).ReadBytes('\n')
	if err != nil && err != io.EOF || len(line) > transcriptTailLimit {
		return Transcript{}, errors.New("invalid Codex rollout header")
	}
	var meta struct {
		Type    string
		Payload struct{ ID, CWD string }
	}
	if json.Unmarshal(line, &meta) != nil || meta.Type != "session_meta" || meta.Payload.ID != id || !filepath.IsAbs(meta.Payload.CWD) {
		return Transcript{}, errors.New("Codex rollout identity does not match the local thread")
	}
	return Transcript{Path: physical, CWD: meta.Payload.CWD}, nil
}

func LastCodexAssistantText(path string) (string, error) {
	text, ok, err := scanTranscriptTail(path, transcriptTailLimit, func(line []byte) (string, bool) {
		if !bytes.Contains(line, []byte(`"assistant"`)) {
			return "", false
		}
		var row struct {
			Type    string
			Payload struct {
				Type, Role, Phase string
				Content           []struct{ Type, Text string }
			}
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "response_item" || row.Payload.Type != "message" || row.Payload.Role != "assistant" || row.Payload.Phase == "commentary" {
			return "", false
		}
		var parts []string
		for _, block := range row.Payload.Content {
			if block.Type == "output_text" && strings.TrimSpace(block.Text) != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "\n"), len(parts) > 0
	})
	if err != nil || !ok {
		return "", errors.New("no public assistant reply in the local Codex rollout")
	}
	return text, nil
}

// Queue a single textual owner message. Never pass --resume: the existing
// holder owns this thread. A failed post-start submission has unknown outcome.
func SendCodex(ctx context.Context, c core.Config, profile, work, id, text string) (InboxOutcome, error) {
	if !core.ValidCodexThreadID(id) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) || profile == "" {
		return InboxNotSent, errors.New("invalid local Codex queue request")
	}
	child, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	binary, err := HarnessExecutable(c, "codex")
	if err != nil {
		return InboxNotSent, errors.New("Codex executable is unavailable")
	}
	cmd := exec.Command(binary, "queue", "--thread", id, "--message", text)
	if cmd.Err != nil {
		return InboxNotSent, errors.New("Codex executable is unavailable")
	}
	cmd.Dir = work
	// A queue command targets the local CLI daemon using its local profile.
	// Do not forward the Feishu service's secrets or remote endpoint overrides.
	home, err := os.UserHomeDir()
	if err != nil {
		return InboxNotSent, err
	}
	cmd.Env = HarnessEnvironment(c, core.Workspace{Home: home, NativeConfig: "inherit", ConfigDir: profile}, core.Project{}, "codex")
	if err := process.Run(child, cmd); err != nil {
		if errors.Is(err, process.ErrNotStarted) {
			return InboxNotSent, errors.New("local Codex queue did not start")
		}
		return InboxUncertain, errors.New("Codex queue submission was not confirmed")
	}
	return InboxSubmitted, nil
}
