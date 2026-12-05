package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const (
	hookHelp = `Run local harness hooks for zero-double-generation Feishu relay delivery.

Usage:
  feishu-bot hook claude prompt [--config PATH]
  feishu-bot hook claude stop [--config PATH]
  feishu-bot hook agy pre-invocation [--config PATH]
  feishu-bot hook agy stop [--config PATH]
  feishu-bot hook codex prompt|stop [--config PATH]

Hooks are fail-open (exit 0 cleanly when config is missing, the gateway is not
running, or no pending state exists). For agy hooks, "{}" is always written to
stdout before any work.
`
	relayPendingDirName   = "relay-pending"
	relayPendingTTL       = 2 * time.Hour
	hookStdinLimit        = 4 << 20
	hookConfigLimit       = 256 << 10
	pendingStateFileLimit = 64 << 10
	relayWrapperHeader    = "[来自飞书私聊话题，网关已校验为 owner 本人]"
)

type relayPendingReply struct {
	MessageID  string `json:"message_id"`
	Native     string `json:"native"`
	Harness    string `json:"harness"`
	ConfigPath string `json:"config_path,omitempty"`
	ArmedAt    int64  `json:"armed_at"`
}

type relayPendingNotify struct {
	Native         string `json:"native"`
	Harness        string `json:"harness"`
	Title          string `json:"title,omitempty"`
	Name           string `json:"name,omitempty"`
	User           string `json:"user,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	ConfigPath     string `json:"config_path,omitempty"`
	HolderPID      int    `json:"holder_pid,omitempty"`
	ArmedAt        int64  `json:"armed_at"`
}

type claudePromptInput struct {
	SessionID      string `json:"session_id"`
	Prompt         string `json:"prompt"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
}

type claudeStopInput struct {
	SessionID            string `json:"session_id"`
	StopHookActive       bool   `json:"stop_hook_active"`
	LastAssistantMessage string `json:"last_assistant_message"`
	TranscriptPath       string `json:"transcript_path"`
	CWD                  string `json:"cwd"`
}

type agyPreInvocationInput struct {
	ConversationID string `json:"conversationId"`
	LastUserInput  string `json:"lastUserInput"`
	TranscriptPath string `json:"transcriptPath"`
	CWD            string `json:"cwd"`
}

type agyStopInput struct {
	ConversationID     string `json:"conversationId"`
	TranscriptPath     string `json:"transcriptPath"`
	CWD                string `json:"cwd"`
	TerminationReason  string `json:"terminationReason"`
	Error              any    `json:"error"`
	FullyIdle          *bool  `json:"fullyIdle"`
	ContinuationActive *bool  `json:"continuationActive"`
}

// spawnDetachedHook launches a detached feishu-bot worker so the hook returns
// immediately and survives harness process-group termination. Tests may swap
// this variable to inspect spawned arguments and payload files directly.
var spawnDetachedHook = spawnDetachedSelf

func relayPendingDir(dataDir string) string {
	return filepath.Join(dataDir, relayPendingDirName)
}

func pendingReplyPath(dataDir, nativeID string) string {
	return filepath.Join(relayPendingDir(dataDir), nativeID+".reply.json")
}

func pendingNotifyPath(dataDir, nativeID string) string {
	return filepath.Join(relayPendingDir(dataDir), nativeID+".notify.json")
}

func writePendingJSON(dataDir, targetPath string, value any) error {
	dir := relayPendingDir(dataDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pending-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err = tmp.Chmod(0600); err != nil {
		cleanup()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err = tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err = os.Rename(tmpName, targetPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func readPendingFile(path string, dst any) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > pendingStateFileLimit {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > pendingStateFileLimit {
		return false
	}
	return json.Unmarshal(data, dst) == nil
}

func pendingExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func pendingExpired(armedAt int64) bool {
	if armedAt <= 0 {
		return false
	}
	return time.Since(time.UnixMilli(armedAt)) > relayPendingTTL
}

func claimPendingFile(path string, dst any) bool {
	claimed := path + ".claimed-" + core.NewID()
	if err := os.Rename(path, claimed); err != nil {
		return false
	}
	defer func() { _ = os.Remove(claimed) }()
	return readPendingFile(claimed, dst)
}

func clearPendingReplyIfMatches(dataDir, nativeID, messageID string) {
	if strings.TrimSpace(dataDir) == "" || !core.ValidThreadRoot(nativeID) {
		return
	}
	paths, _ := filepath.Glob(pendingReplyPath(dataDir, nativeID+".codex.*"))
	paths = append(paths, pendingReplyPath(dataDir, nativeID))
	for _, path := range paths {
		var pending relayPendingReply
		if readPendingFile(path, &pending) && (pending.MessageID == "" || pending.MessageID == messageID) {
			_ = os.Remove(path)
		}
	}
}

func clipUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && (s[n]&0xc0) == 0x80 {
		n--
	}
	return s[:n]
}

func writeDetachedPayload(dataDir, text string) (string, error) {
	text = clipUTF8Bytes(text, topicTextLimit)
	dir := relayPendingDir(dataDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".payload-*.txt")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	if err = tmp.Chmod(0600); err != nil {
		cleanup()
		return "", err
	}
	if _, err = tmp.WriteString(text); err != nil {
		cleanup()
		return "", err
	}
	if err = tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func cleanupStalePendingFiles(dataDir string) {
	entries, err := os.ReadDir(relayPendingDir(dataDir))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !(strings.Contains(name, ".codex.") && strings.HasSuffix(name, ".reply.json")) && !strings.HasPrefix(name, ".payload-") && !strings.HasPrefix(name, ".pending-") && !strings.Contains(name, ".claimed-") {
			continue
		}
		path := filepath.Join(relayPendingDir(dataDir), name)
		if info, err := os.Lstat(path); err == nil && time.Since(info.ModTime()) > relayPendingTTL {
			_ = os.Remove(path)
		}
	}
}

func spawnDetachedSelf(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	detachHookCmd(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

// parseRelayForwardPrompt inspects a user prompt for the verified-owner Feishu
// topic relay wrapper and returns the forwarded message ID when present.
func parseRelayForwardPrompt(prompt string) (string, bool) {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, relayWrapperHeader) {
		return "", false
	}
	rest := trimmed[len(relayWrapperHeader):]
	for len(rest) > 0 {
		line, after, found := strings.Cut(rest, "\n")
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(line, "消息ID:") {
			id := strings.TrimSpace(strings.TrimPrefix(line, "消息ID:"))
			if id == "" || len(id) > 128 || strings.ContainsAny(id, " \t\r\n\x00") {
				return "", false
			}
			return id, true
		}
		if !found {
			break
		}
		rest = after
	}
	return "", false
}

// resolveHookDataDir extracts and resolves only dataDir from configPath using
// the same path rules as config.Load, avoiding full schema validation on the
// hook hot path.
func resolveHookDataDir(configPath string) (string, bool) {
	if strings.TrimSpace(configPath) == "" {
		return "", false
	}
	file, err := os.Open(configPath)
	if err != nil {
		return "", false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > hookConfigLimit {
		return "", false
	}
	var buf bytes.Buffer
	capHint := int(info.Size()) + bytes.MinRead
	if capHint > hookConfigLimit+bytes.MinRead {
		capHint = hookConfigLimit + bytes.MinRead
	}
	buf.Grow(capHint)
	if _, err := buf.ReadFrom(io.LimitReader(file, hookConfigLimit+1)); err != nil {
		return "", false
	}
	if buf.Len() == 0 || buf.Len() > hookConfigLimit {
		return "", false
	}
	data := bytes.TrimSpace(buf.Bytes())
	if len(data) == 0 || data[0] != '{' {
		return "", false
	}
	cfg := struct {
		DataDir string `json:"dataDir"`
	}{DataDir: "state"}
	if json.Unmarshal(data, &cfg) != nil {
		return "", false
	}
	if strings.TrimSpace(cfg.DataDir) == "" || strings.ContainsRune(cfg.DataDir, 0) {
		return "", false
	}
	if filepath.IsAbs(cfg.DataDir) {
		return filepath.Clean(cfg.DataDir), true
	}
	absCfg, err := filepath.Abs(configPath)
	if err != nil {
		return "", false
	}
	absData, err := filepath.Abs(filepath.Join(filepath.Dir(absCfg), cfg.DataDir))
	if err != nil {
		return "", false
	}
	return absData, true
}

func hasAgyStopError(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return strings.TrimSpace(x) != ""
	default:
		return true
	}
}

func shouldHandleAgyStop(in agyStopInput) bool {
	if in.ContinuationActive != nil && *in.ContinuationActive {
		return false
	}
	if in.FullyIdle != nil && !*in.FullyIdle {
		return false
	}
	if hasAgyStopError(in.Error) {
		return false
	}
	reason := strings.TrimSpace(in.TerminationReason)
	return reason == "" || reason == "NO_TOOL_CALL"
}

func runHook(_ context.Context, o Options, stdin io.Reader, stdout io.Writer) error {
	// Antigravity hooks require a valid JSON response on stdout even when
	// exiting early or failing open.
	if o.HookHarness == "agy" || o.HookHarness == "codex" {
		_, _ = io.WriteString(stdout, "{}\n")
	}
	dataDir, ok := resolveHookDataDir(o.ConfigPath)
	if !ok {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, hookStdinLimit+1))
	if err != nil || len(raw) == 0 || len(raw) > hookStdinLimit {
		return nil
	}
	switch o.HookHarness + ":" + o.HookEvent {
	case "codex:prompt", "codex:stop":
		handleCodexHook(dataDir, o.ConfigPath, o.HookEvent, raw)
	case "claude:prompt":
		handleClaudePromptHook(dataDir, o.ConfigPath, raw)
	case "agy:pre-invocation":
		handleAgyPreInvocationHook(dataDir, o.ConfigPath, raw)
	case "claude:stop":
		handleClaudeStopHook(dataDir, o.ConfigPath, raw)
	case "agy:stop":
		handleAgyStopHook(dataDir, o.ConfigPath, raw)
	}
	return nil
}

// Bind a Codex reply to the exact turn when turn_id is supplied. A Stop for a
// neighbouring local turn or a subagent sharing the parent session ID must not
// consume its response. notify --arm-next-stop still dispatches when turn_id is
// absent, and empty last_assistant_message falls back to the local rollout.
func handleCodexHook(dataDir, configPath, event string, raw []byte) {
	var in struct {
		claudeStopInput
		TurnID    string `json:"turn_id"`
		HookEvent string `json:"hook_event_name"`
		Prompt    string `json:"prompt"`
	}
	if json.Unmarshal(raw, &in) != nil || !core.ValidThreadRoot(in.SessionID) {
		return
	}
	if event == "prompt" && in.HookEvent == "UserPromptSubmit" {
		if !core.ValidThreadRoot(in.TurnID) {
			return
		}
		path := pendingReplyPath(dataDir, in.SessionID+".codex."+in.TurnID)
		if id, ok := parseRelayForwardPrompt(in.Prompt); ok {
			_ = writePendingJSON(dataDir, path, relayPendingReply{MessageID: id, Native: in.SessionID, Harness: "codex", ConfigPath: configPath, ArmedAt: time.Now().UnixMilli()})
		}
	} else if event == "stop" && in.HookEvent == "Stop" && !in.StopHookActive {
		replyPath := ""
		if core.ValidThreadRoot(in.TurnID) {
			replyPath = pendingReplyPath(dataDir, in.SessionID+".codex."+in.TurnID)
		}
		text := strings.TrimSpace(in.LastAssistantMessage)
		if text == "" {
			if fallback, err := readTranscriptText("codex", "", in.SessionID, in.TranscriptPath); err == nil {
				text = strings.TrimSpace(fallback)
			}
		}
		dispatchHookFiles(dataDir, configPath, "codex", in.SessionID, text, in.CWD, in.TranscriptPath, replyPath)
	}
}

func handleClaudePromptHook(dataDir, configPath string, raw []byte) {
	var in struct {
		SessionID string `json:"session_id"`
		Prompt    string `json:"prompt"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	nativeID := strings.TrimSpace(in.SessionID)
	if nativeID == "" {
		nativeID = strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
	}
	if !core.ValidThreadRoot(nativeID) {
		return
	}
	handlePromptPending(dataDir, configPath, "claude", nativeID, in.Prompt)
}

func handleAgyPreInvocationHook(dataDir, configPath string, raw []byte) {
	var in struct {
		ConversationID string `json:"conversationId"`
		LastUserInput  string `json:"lastUserInput"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	nativeID := strings.TrimSpace(in.ConversationID)
	if nativeID == "" {
		nativeID = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	}
	if !core.ValidThreadRoot(nativeID) {
		return
	}
	handlePromptPending(dataDir, configPath, "agy", nativeID, in.LastUserInput)
}

func handlePromptPending(dataDir, configPath, harness, nativeID, prompt string) {
	msgID, ok := parseRelayForwardPrompt(prompt)
	replyPath := pendingReplyPath(dataDir, nativeID)
	if !ok {
		if !pendingExists(replyPath) {
			return
		}
		// Normal local terminal prompt: remove any stale pending auto-reply so
		// local messages never accidentally reply to Feishu.
		_ = os.Remove(replyPath)
		return
	}
	_ = writePendingJSON(dataDir, replyPath, relayPendingReply{
		MessageID:  msgID,
		Native:     nativeID,
		Harness:    harness,
		ConfigPath: configPath,
		ArmedAt:    time.Now().UnixMilli(),
	})
}

func handleClaudeStopHook(dataDir, configPath string, raw []byte) {
	var head struct {
		SessionID      string `json:"session_id"`
		StopHookActive bool   `json:"stop_hook_active"`
	}
	if json.Unmarshal(raw, &head) != nil || head.StopHookActive {
		return
	}
	nativeID := strings.TrimSpace(head.SessionID)
	if nativeID == "" {
		nativeID = strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
	}
	if !core.ValidThreadRoot(nativeID) {
		return
	}
	replyPath := pendingReplyPath(dataDir, nativeID)
	notifyPath := pendingNotifyPath(dataDir, nativeID)
	if !pendingExists(replyPath) && !pendingExists(notifyPath) {
		return
	}
	var in claudeStopInput
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	text := strings.TrimSpace(in.LastAssistantMessage)
	if text == "" {
		tPath := strings.TrimSpace(in.TranscriptPath)
		if tPath == "" {
			if _, configDir, _, err := workspace.InheritedConfig(); err == nil {
				if tr, err := native.LocateTranscript(configDir, nativeID); err == nil {
					tPath = tr.Path
				}
			}
		}
		if tPath != "" {
			if extracted, err := native.LastAssistantText(tPath); err == nil {
				text = strings.TrimSpace(extracted)
			}
		}
	}
	dispatchStopPending(dataDir, configPath, "claude", nativeID, text, in.CWD, in.TranscriptPath)
}

func handleAgyStopHook(dataDir, configPath string, raw []byte) {
	var in agyStopInput
	if json.Unmarshal(raw, &in) != nil || !shouldHandleAgyStop(in) {
		return
	}
	nativeID := strings.TrimSpace(in.ConversationID)
	if nativeID == "" {
		nativeID = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
	}
	if !core.ValidThreadRoot(nativeID) {
		return
	}
	replyPath := pendingReplyPath(dataDir, nativeID)
	notifyPath := pendingNotifyPath(dataDir, nativeID)
	if !pendingExists(replyPath) && !pendingExists(notifyPath) {
		return
	}
	tPath := strings.TrimSpace(in.TranscriptPath)
	if tPath == "" {
		var peek relayPendingNotify
		if readPendingFile(notifyPath, &peek) && strings.TrimSpace(peek.TranscriptPath) != "" {
			tPath = strings.TrimSpace(peek.TranscriptPath)
		}
	}
	if tPath == "" {
		if located, err := native.LocateAgyTranscript("", nativeID); err == nil {
			tPath = located
		}
	}
	if tPath == "" {
		return
	}
	text, err := native.LastAgyAssistantText(tPath)
	if err != nil {
		return
	}
	dispatchStopPending(dataDir, configPath, "agy", nativeID, strings.TrimSpace(text), in.CWD, tPath)
}

func dispatchStopPending(dataDir, fallbackConfig, harness, nativeID, text, hookCWD, hookTranscript string) {
	dispatchHookFiles(dataDir, fallbackConfig, harness, nativeID, text, hookCWD, hookTranscript, pendingReplyPath(dataDir, nativeID))
}

func dispatchHookFiles(dataDir, fallbackConfig, harness, nativeID, text, hookCWD, hookTranscript, replyPath string) {
	if text == "" {
		return
	}
	if gatewayRunning(dataDir) != nil {
		return
	}
	cleanupStalePendingFiles(dataDir)
	if replyPath != "" && pendingExists(replyPath) {
		var pending relayPendingReply
		if readPendingFile(replyPath, &pending) && pending.Harness == harness && claimPendingFile(replyPath, &pending) && pending.Harness == harness && !pendingExpired(pending.ArmedAt) && pending.MessageID != "" {
			payloadPath, err := writeDetachedPayload(dataDir, text)
			if err == nil {
				cfg := strings.TrimSpace(pending.ConfigPath)
				if cfg == "" {
					cfg = fallbackConfig
				}
				h := strings.TrimSpace(pending.Harness)
				if h == "" {
					h = harness
				}
				args := []string{
					"topic", "reply",
					"--message-id", pending.MessageID,
					"--native", nativeID,
					"--harness", h,
					"--text-file", payloadPath,
					"--delete-text-file",
					"--quiet",
				}
				if cfg != "" {
					args = append(args, "--config", cfg)
				}
				if spawnDetachedHook(args) != nil {
					_ = os.Remove(payloadPath)
				}
			}
		}
	}

	notifyPath := pendingNotifyPath(dataDir, nativeID)
	if pendingExists(notifyPath) {
		var pending relayPendingNotify
		if readPendingFile(notifyPath, &pending) && pending.Harness == harness && claimPendingFile(notifyPath, &pending) && pending.Harness == harness && !pendingExpired(pending.ArmedAt) {
			payloadPath, err := writeDetachedPayload(dataDir, text)
			if err == nil {
				cfg := strings.TrimSpace(pending.ConfigPath)
				if cfg == "" {
					cfg = fallbackConfig
				}
				h := strings.TrimSpace(pending.Harness)
				if h == "" {
					h = harness
				}
				args := []string{
					"notify",
					"--native", nativeID,
					"--harness", h,
					"--summary-file", payloadPath,
					"--delete-summary-file",
					"--quiet",
				}
				if cfg != "" {
					args = append(args, "--config", cfg)
				}
				if pending.Title != "" {
					args = append(args, "--title", pending.Title)
				}
				if pending.Name != "" {
					args = append(args, "--name", pending.Name)
				}
				if pending.User != "" {
					args = append(args, "--user", pending.User)
				}
				cwd := strings.TrimSpace(pending.CWD)
				if cwd == "" {
					cwd = strings.TrimSpace(hookCWD)
				}
				if cwd != "" {
					args = append(args, "--cwd", cwd)
				}
				tPath := strings.TrimSpace(pending.TranscriptPath)
				if tPath == "" {
					tPath = strings.TrimSpace(hookTranscript)
				}
				if tPath != "" {
					args = append(args, "--transcript-path", tPath)
				}
				if pending.HolderPID > 0 {
					args = append(args, "--holder-pid", strconv.Itoa(pending.HolderPID))
				}
				if spawnDetachedHook(args) != nil {
					_ = os.Remove(payloadPath)
				}
			}
		}
	}
}

func errInvalidHarness() error {
	return errors.New("--harness must be claude, agy or codex")
}
