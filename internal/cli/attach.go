package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const attachHelp = `Adopt the current local session (Claude Code, Codex or Antigravity) into a Feishu DM topic.

Usage:
  feishu-bot attach [--config PATH] [--user OPEN_ID] [--title TEXT]
                    [--summary-file PATH|- | --from-transcript] [--native ID]
                    [--holder-pid PID] [--harness claude|agy|codex] [--cwd PATH]
                    [--transcript-path PATH] [--name NAME] [--quiet|-q] [--json]

Defaults come from the running session environment:
  --harness    auto-detected (CLAUDE_CODE_SESSION_ID -> claude; ANTIGRAVITY_CONVERSATION_ID -> agy; CODEX_THREAD_ID -> codex)
  --native     $CLAUDE_CODE_SESSION_ID, $ANTIGRAVITY_CONVERSATION_ID or $CODEX_THREAD_ID
  --holder-pid $CLAUDE_PID (for claude) or Pane Registry / ancestor PID (for agy and codex)
  --config     $FEISHU_BOT_CONFIG, then ~/.feishu-bot/config.json

For Claude Code, the working directory is read from the native transcript below
the inherited Claude configuration directory, never from the shell's current
directory. Enabled agy topics can resume after terminal release with a matching configuration.
For Codex, drain the queue and explicitly attach --holder-pid 0 after closing the local thread. The gateway must
already be running; this command never starts it.

On Windows, Git Bash rewrites arguments that start with '/': set
MSYS_NO_PATHCONV=1 before passing such text, for example a title.
`

const (
	attachRequestDir     = "attach"
	attachSummaryLimit   = 256 << 10
	attachResultLimit    = 64 << 10
	attachWait           = 30 * time.Second
	attachResultPollTime = 150 * time.Millisecond
)

func parseNonNegativePID(value string) (int, error) {
	pid, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || pid < 0 {
		return 0, errors.New("holder PID must be a non-negative integer")
	}
	return pid, nil
}

func attachTarget(c core.Config, o Options) (string, error) {
	if o.AttachUser != "" {
		if !c.AdoptEnabled(o.AttachUser) {
			return "", errors.New("--user does not name a DM with adoptRoots enabled")
		}
		return o.AttachUser, nil
	}
	users := []string{}
	for _, dm := range c.DMs {
		if c.AdoptEnabled(dm.UserID) {
			users = append(users, dm.UserID)
		}
	}
	if len(users) == 1 {
		return users[0], nil
	}
	if len(users) == 0 {
		return "", errors.New("no DM enables adoptRoots; configure dms[].adoptRoots first")
	}
	return "", errors.New("multiple DMs enable adoptRoots; pass --user")
}

func readAttachSummary(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	var reader io.Reader
	var file *os.File
	if path == "-" {
		reader = os.Stdin
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", errors.New("invalid summary file")
		}
		file, err = os.Open(absolute)
		if err != nil {
			return "", errors.New("cannot read summary file")
		}
		defer file.Close()
		reader = file
	}
	data, err := io.ReadAll(io.LimitReader(reader, attachSummaryLimit+1))
	if err != nil {
		return "", errors.New("cannot read summary file")
	}
	if len(data) > attachSummaryLimit {
		return "", errors.New("summary file exceeds 256 KiB")
	}
	return string(data), nil
}

func clipRunes(text string, limit int) string {
	value := []rune(text)
	if len(value) <= limit {
		return text
	}
	return string(value[:limit])
}

func gatewayRunning(dataDir string) error {
	lock, err := workspace.ReadLock(dataDir)
	if err != nil {
		return errors.New("the gateway is not running; start it before adopting a session")
	}
	if !process.Alive(lock.PID) {
		return fmt.Errorf("gateway.lock records PID %d, which is not running; inspect the lock before adopting", lock.PID)
	}
	return nil
}

func writeAttachRequest(dataDir string, req core.AttachRequest) (string, error) {
	return writeControlRequest(dataDir, req.ID, req)
}

func waitAttachResult(ctx context.Context, dataDir, id string) (core.AttachResult, bool, error) {
	var result core.AttachResult
	ok, err := waitControlResult(ctx, dataDir, id, &result)
	return result, ok, err
}

func withdrawAttachRequest(dataDir, id string) bool {
	return withdrawControlRequest(dataDir, id)
}

func printAttachResult(out io.Writer, o Options, result core.AttachResult) error {
	if o.JSON {
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintln(out, string(data)); err != nil {
			return err
		}
	} else if o.Quiet {
		if result.OK {
			_, _ = fmt.Fprintf(out, "ok thread=%s root=%s\n", result.ThreadID, result.RootMessageID)
		} else {
			_, _ = fmt.Fprintf(out, "err state=%s %s\n", valueOr(result.State, "error"), result.Error)
		}
	} else {
		if result.OK {
			_, _ = fmt.Fprintf(out, "Adopted into a Feishu DM topic.\nChat: %s\nRoot message: %s\nThread: %s\n", result.ChatID, result.RootMessageID, result.ThreadID)
			if result.SessionName != "" {
				_, _ = fmt.Fprintf(out, "Session: %s\n", result.SessionName)
			}
			if result.TopicURL != "" {
				_, _ = fmt.Fprintf(out, "Topic: %s\n", result.TopicURL)
			}
		} else {
			_, _ = fmt.Fprintf(out, "Adoption not confirmed (state: %s).\n", valueOr(result.State, "unknown"))
			if result.ChatID != "" {
				_, _ = fmt.Fprintf(out, "Chat: %s\n", result.ChatID)
			}
			if result.RootMessageID != "" {
				_, _ = fmt.Fprintf(out, "Root message: %s\n", result.RootMessageID)
			}
		}
		for _, warning := range result.Warnings {
			_, _ = fmt.Fprintf(out, "Warning: %s\n", warning)
		}
	}
	if !result.OK {
		if result.Error != "" {
			return errors.New(result.Error)
		}
		return errors.New("adoption not confirmed")
	}
	return nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func resolveHarness(explicit, explicitNative string) string {
	if h := strings.ToLower(strings.TrimSpace(explicit)); h != "" {
		return h
	}
	for _, h := range []string{"claude", "agy", "codex"} {
		id := nativeIDFromEnv(h)
		if id != "" && (explicitNative == "" || explicitNative == id) {
			return h
		}
	}
	return "claude"
}

func nativeIDFromEnv(h string) string {
	var key string
	switch h {
	case "claude":
		key = "CLAUDE_CODE_SESSION_ID"
	case "agy":
		key = "ANTIGRAVITY_CONVERSATION_ID"
	case "codex":
		key = "CODEX_THREAD_ID"
	}
	return strings.TrimSpace(os.Getenv(key))
}

func terminalProfile(h string, holderKnown bool) string {
	if h == "claude" || !holderKnown {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir, _, err := workspace.NativeProfile(h, home)
	if err != nil {
		return ""
	}
	if h == "agy" && os.Getenv("ANTIGRAVITY_APP_DATA_DIR") != "" {
		dir = os.Getenv("ANTIGRAVITY_APP_DATA_DIR")
	}
	physical, err := workspace.PhysicalDirectory(dir)
	if err != nil {
		return ""
	}
	return physical
}

type terminalSessionInfo struct {
	HolderPID      int
	HolderStarted  int64
	CWD            string
	SessionName    string
	TranscriptPath string
	LSAddress      string
	CSRFToken      string
	AgyBin         string
}

func resolveTerminalInfo(harness, nativeID string, o Options) (terminalSessionInfo, error) {
	expectedPID := 0
	if o.AttachHolderSet {
		expectedPID = o.AttachHolderPID
	}
	paneEntry, paneStarted, hasPane := native.FindLivePaneEntry("", harness, nativeID, expectedPID, 0)
	info := terminalSessionInfo{}
	if o.AttachHolderSet {
		info.HolderPID = o.AttachHolderPID
	} else if raw := strings.TrimSpace(os.Getenv("ANTIGRAVITY_PID")); raw != "" && harness == "agy" {
		pid, err := parseNonNegativePID(raw)
		if err != nil {
			return info, err
		}
		info.HolderPID = pid
	} else if hasPane && paneEntry.PID > 0 {
		info.HolderPID = paneEntry.PID
		info.HolderStarted = paneStarted
	} else if harness == "codex" {
		info.HolderPID = findAncestorPID("codex")
	} else {
		info.HolderPID = findAncestorPID("agy", "antigravity-cli")
	}
	if info.HolderPID > 0 && info.HolderStarted == 0 {
		if started, ok := process.StartTime(info.HolderPID); ok {
			info.HolderStarted = started
		}
	}
	info.CWD = strings.TrimSpace(o.AttachCWD)
	if info.CWD == "" && hasPane {
		info.CWD = strings.TrimSpace(paneEntry.CWD)
	}
	if info.CWD == "" {
		if wd, err := os.Getwd(); err == nil {
			info.CWD = wd
		}
	}
	if name := strings.Join(strings.Fields(o.AttachName), " "); name != "" {
		info.SessionName = clipRunes(name, core.AdoptNameRunes)
	} else if hasPane && strings.TrimSpace(paneEntry.SessionName) != "" {
		info.SessionName = clipRunes(strings.Join(strings.Fields(paneEntry.SessionName), " "), core.AdoptNameRunes)
	}
	info.TranscriptPath = strings.TrimSpace(o.TranscriptPath)
	if info.TranscriptPath == "" && hasPane {
		info.TranscriptPath = strings.TrimSpace(paneEntry.TranscriptPath)
	}
	if harness == "codex" {
		dir := terminalProfile(harness, true)
		if tr, err := native.CodexTranscript(dir, nativeID, info.TranscriptPath); err == nil {
			if o.AttachCWD != "" && !core.SamePath(o.AttachCWD, tr.CWD) {
				return info, errors.New("working directory does not match the Codex session")
			}
			info.CWD = tr.CWD
			info.TranscriptPath = tr.Path
		} else if info.TranscriptPath != "" {
			return info, err
		}
		return info, nil
	}
	info.LSAddress = strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_ADDRESS"))
	if info.LSAddress == "" && hasPane {
		info.LSAddress = strings.TrimSpace(paneEntry.Native.LSAddress)
	}
	info.CSRFToken = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	if info.CSRFToken == "" && hasPane {
		info.CSRFToken = strings.TrimSpace(paneEntry.Native.CSRFToken)
	}
	if bin := strings.TrimSpace(os.Getenv("ANTIGRAVITY_AGENTAPI_EXE")); bin != "" {
		ext := strings.ToLower(filepath.Ext(bin))
		if ext != ".cmd" && ext != ".bat" {
			info.AgyBin = bin
		}
	}
	return info, nil
}

func readTranscriptText(harness, configDir, nativeID, explicitPath string) (string, error) {
	path := strings.TrimSpace(explicitPath)
	var text string
	var err error
	if harness == "codex" {
		home, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		profile, _, e := workspace.NativeProfile(harness, home)
		if e != nil {
			return "", e
		}
		tr, e := native.CodexTranscript(profile, nativeID, path)
		if e != nil {
			return "", e
		}
		text, err = native.LastCodexAssistantText(tr.Path)
	} else if harness == "agy" {
		if path == "" {
			if entry, _, ok := native.FindLivePaneEntry("", "agy", nativeID, 0, 0); ok {
				path = strings.TrimSpace(entry.TranscriptPath)
			}
		}
		if path == "" {
			path, err = native.LocateAgyTranscript("", nativeID)
			if err != nil {
				return "", err
			}
		}
		text, err = native.LastAgyAssistantText(path)
	} else {
		if path == "" {
			if configDir == "" {
				if _, dir, _, cfgErr := workspace.InheritedConfig(); cfgErr == nil {
					configDir = dir
				}
			}
			if configDir == "" {
				return "", errors.New("cannot locate Claude Code configuration directory")
			}
			tr, locErr := native.LocateTranscript(configDir, nativeID)
			if locErr != nil {
				return "", locErr
			}
			path = tr.Path
		}
		text, err = native.LastAssistantText(path)
	}
	if err != nil {
		return "", err
	}
	return clipUTF8Bytes(text, topicTextLimit), nil
}

func resolveClaudeInboxCredentials(nativeID string, holderPID int, holderStarted int64) (string, string) {
	socket := strings.TrimSpace(os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"))
	token := os.Getenv("CLAUDE_CODE_MESSAGING_TOKEN")
	if socket != "" && token != "" {
		return socket, token
	}
	if entry, _, ok := native.FindLivePaneEntry("", "claude", nativeID, holderPID, holderStarted); ok {
		regSock := strings.TrimSpace(entry.Native.MessagingSocket)
		regTok := strings.TrimSpace(entry.Native.MessagingToken)
		if regSock != "" && regTok != "" && (socket == "" || socket == regSock) {
			return regSock, regTok
		}
	}
	return socket, token
}

func runAttach(ctx context.Context, c core.Config, o Options, out io.Writer) error {
	if o.DeleteSummaryFile && o.AttachSummaryFile != "" && o.AttachSummaryFile != "-" {
		defer func() { _ = os.Remove(o.AttachSummaryFile) }()
	}
	user, err := attachTarget(c, o)
	if err != nil {
		return err
	}
	harness := resolveHarness(o.Harness, o.AttachNative)
	nativeID := strings.TrimSpace(o.AttachNative)
	if nativeID == "" {
		nativeID = nativeIDFromEnv(harness)
	}
	if nativeID == "" {
		if harness != "claude" {
			return fmt.Errorf("not running inside %s; pass --native", harness)
		}
		return errors.New("not running inside Claude Code; pass --native")
	}
	if !core.ValidThreadRoot(nativeID) {
		return errors.New("--native is not a valid session ID")
	}

	var (
		holderPID       int
		holderStarted   int64
		cwd             string
		name            string
		configDir       string
		transcriptPath  = strings.TrimSpace(o.TranscriptPath)
		messagingSocket string
		messagingToken  string
		agyLSAddress    string
		agyCSRFToken    string
		agyBin          string
	)
	if harness != "claude" {
		info, infoErr := resolveTerminalInfo(harness, nativeID, o)
		if infoErr != nil {
			return infoErr
		}
		holderPID, holderStarted = info.HolderPID, info.HolderStarted
		if err = gatewayRunning(c.DataDir); err != nil {
			return err
		}
		if info.CWD == "" {
			return errors.New("agy attach requires a working directory; pass --cwd")
		}
		cwd, err = workspace.PhysicalDirectory(info.CWD)
		if err != nil {
			return errors.New("local session working directory is not available")
		}
		if !c.AdoptWorkAllowed(user, cwd) {
			return errors.New("local session working directory is outside the configured adoptRoots")
		}
		name = info.SessionName
		if transcriptPath == "" {
			transcriptPath = info.TranscriptPath
		}
		agyLSAddress, agyCSRFToken, agyBin = info.LSAddress, info.CSRFToken, info.AgyBin
	} else {
		holderPID = o.AttachHolderPID
		if !o.AttachHolderSet {
			raw := strings.TrimSpace(os.Getenv("CLAUDE_PID"))
			if raw == "" {
				return errors.New("not running inside Claude Code; pass --holder-pid")
			}
			holderPID, err = parseNonNegativePID(raw)
			if err != nil {
				return err
			}
		}
		if holderPID > 0 {
			if started, ok := process.StartTime(holderPID); ok {
				holderStarted = started
			}
		}
		if err = gatewayRunning(c.DataDir); err != nil {
			return err
		}
		_, configDir, _, err = workspace.InheritedConfig()
		if err != nil {
			return err
		}
		transcript, locErr := native.LocateTranscript(configDir, nativeID)
		if locErr != nil {
			return locErr
		}
		cwd, err = workspace.PhysicalDirectory(transcript.CWD)
		if err != nil {
			return errors.New("local session working directory is not available")
		}
		if !native.SameProjectDir(native.EncodeProjectDir(cwd), filepath.Base(filepath.Dir(transcript.Path))) {
			return errors.New("local session physical working directory does not match its transcript project directory (symlink or case difference); restart Claude Code from the physical path before adopting")
		}
		if !c.AdoptWorkAllowed(user, cwd) {
			return errors.New("local session working directory is outside the configured adoptRoots")
		}
		if transcriptPath == "" {
			transcriptPath = transcript.Path
		}
		name = adoptSessionName(o.AttachName, configDir, holderPID, nativeID)
		messagingSocket, messagingToken = resolveClaudeInboxCredentials(nativeID, holderPID, holderStarted)
	}

	var summary string
	if o.FromTranscript {
		summary, err = readTranscriptText(harness, configDir, nativeID, transcriptPath)
		if err != nil {
			return err
		}
	} else {
		summary, err = readAttachSummary(o.AttachSummaryFile)
		if err != nil {
			return err
		}
	}
	req := core.AttachRequest{
		Kind:            core.ControlKindAttach,
		ID:              core.NewID(),
		At:              time.Now().UnixMilli(),
		User:            user,
		Native:          nativeID,
		Harness:         harness,
		CWD:             cwd,
		HolderPID:       holderPID,
		HolderStarted:   holderStarted,
		Title:           strings.Join(strings.Fields(o.AttachTitle), " "),
		SessionName:     name,
		Summary:         clipRunes(summary, core.AdoptSummaryRunes),
		ConfigPath:      o.ConfigPath,
		MessagingSocket: messagingSocket,
		MessagingToken:  messagingToken,
		ReleaseTerminal: harness == "codex" && o.AttachHolderSet && holderPID == 0,
		NativeProfile:   terminalProfile(harness, holderPID > 0 || o.AttachHolderSet),
		AgyLSAddress:    agyLSAddress,
		AgyCSRFToken:    agyCSRFToken,
		AgyBin:          agyBin,
	}
	if _, err = writeAttachRequest(c.DataDir, req); err != nil {
		return err
	}
	result, confirmed, err := waitAttachResult(ctx, c.DataDir, req.ID)
	if errors.Is(err, errInvalidControlResult) {
		return errors.New("adoption request was rejected by the gateway: the control result could not be applied; do not resend")
	}
	if err != nil {
		return err
	}
	if !confirmed {
		if withdrawAttachRequest(c.DataDir, req.ID) {
			return errors.New("adoption not confirmed: the request was withdrawn before processing; no topic was created.")
		}
		return errors.New("adoption not confirmed: the gateway did not answer within 30 seconds; it may still process the request. Check Feishu; do not resend.")
	}
	return printAttachResult(out, o, result)
}
