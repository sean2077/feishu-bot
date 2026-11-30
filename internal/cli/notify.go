package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const topicTextLimit = 256 << 10

func notifyResultExit(result core.NotifyResult) int {
	if result.OK {
		return 0
	}
	if result.State == core.AdoptionPending || result.State == core.AdoptionUncertain {
		return 2
	}
	if result.Error == nil {
		return 5
	}
	switch result.Error.Code {
	case core.NotifyErrorNotConfigured:
		return 3
	case core.NotifyErrorGatewayUnavailable:
		return 4
	case core.NotifyErrorTransportFailure:
		return 6
	default:
		return 5
	}
}

func notifyErrorResult(code, message string) core.NotifyResult {
	return core.NotifyResult{Error: &core.AdoptError{Code: code, Message: message}}
}

func printNotifyResult(out io.Writer, o Options, result core.NotifyResult) {
	if o.JSON {
		data, err := json.MarshalIndent(result, "", "  ")
		if err == nil {
			_, _ = fmt.Fprintln(out, string(data))
		}
		return
	}
	if o.Quiet {
		if result.OK {
			_, _ = fmt.Fprintf(out, "ok thread=%s msg=%s\n", result.ThreadID, result.MessageID)
		} else {
			code := valueOr(result.State, "error")
			msg := ""
			if result.Error != nil {
				code = result.Error.Code
				msg = result.Error.Message
			}
			_, _ = fmt.Fprintf(out, "err code=%s %s\n", code, msg)
		}
		return
	}
	if result.OK {
		_, _ = fmt.Fprintf(out, "Notification delivered.\nChat: %s\nRoot: %s\nThread: %s\nMessage: %s\nCreated: %t\n", result.ChatID, result.RootMessageID, result.ThreadID, result.MessageID, result.Created)
		if result.SessionName != "" {
			_, _ = fmt.Fprintf(out, "Session: %s\n", result.SessionName)
		}
		if result.TopicURL != "" {
			_, _ = fmt.Fprintf(out, "Topic: %s\n", result.TopicURL)
		}
	} else {
		state := result.State
		if state == "" {
			state = "error"
		}
		_, _ = fmt.Fprintf(out, "Notification not confirmed (state: %s).\n", state)
		if result.RootMessageID != "" {
			_, _ = fmt.Fprintf(out, "Root: %s\n", result.RootMessageID)
		}
		if result.Error != nil {
			_, _ = fmt.Fprintf(out, "Error: %s: %s\n", result.Error.Code, result.Error.Message)
		}
	}
	for _, warning := range result.Warnings {
		_, _ = fmt.Fprintf(out, "Warning: %s\n", warning)
	}
}

func readTopicText(path string) (string, error) {
	if path == "" {
		return "", errors.New("topic reply requires --text-file")
	}
	var reader io.Reader
	if path == "-" {
		reader = os.Stdin
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", errors.New("invalid text file")
		}
		file, err := os.Open(absolute)
		if err != nil {
			return "", errors.New("cannot read text file")
		}
		defer file.Close()
		reader = file
	}
	data, err := io.ReadAll(io.LimitReader(reader, topicTextLimit+1))
	if err != nil {
		return "", errors.New("cannot read text file")
	}
	if len(data) > topicTextLimit {
		return "", errors.New("text file exceeds 256 KiB")
	}
	return string(data), nil
}

func runNotify(ctx context.Context, c core.Config, o Options, out io.Writer) error {
	if o.DeleteSummaryFile && o.AttachSummaryFile != "" && o.AttachSummaryFile != "-" {
		defer func() { _ = os.Remove(o.AttachSummaryFile) }()
	}
	user, err := attachTarget(c, o)
	if err != nil {
		result := notifyErrorResult(core.NotifyErrorNotConfigured, err.Error())
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 3}
	}
	harness := resolveHarness(o.Harness, o.AttachNative)
	nativeID := strings.TrimSpace(o.AttachNative)
	if nativeID == "" {
		if harness == "agy" {
			nativeID = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
		} else {
			nativeID = strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
		}
	}
	if nativeID == "" {
		msg := "not running inside Claude Code; pass --native"
		if harness == "agy" {
			msg = "not running inside Antigravity (agy); pass --native"
		}
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, msg)
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}
	if !core.ValidThreadRoot(nativeID) {
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, "--native is not a valid session ID")
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}

	if o.ArmNextStop {
		return armNextStopNotify(c, o, user, harness, nativeID, out)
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
	if harness == "agy" {
		info, infoErr := resolveAgySessionInfo(nativeID, o)
		if infoErr != nil {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, infoErr.Error())
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		holderPID, holderStarted = info.HolderPID, info.HolderStarted
		if err = gatewayRunning(c.DataDir); err != nil {
			result := notifyErrorResult(core.NotifyErrorGatewayUnavailable, err.Error())
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 4}
		}
		if info.CWD == "" {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "agy notify requires a working directory; pass --cwd")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		cwd, err = workspace.PhysicalDirectory(info.CWD)
		if err != nil {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session working directory is not available")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		if !c.AdoptWorkAllowed(user, cwd) {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session working directory is outside the configured adoptRoots")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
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
				result := notifyErrorResult(core.NotifyErrorInvalidRequest, "not running inside Claude Code; pass --holder-pid")
				printNotifyResult(out, o, result)
				return &exitCodeError{code: 5}
			}
			holderPID, err = parseNonNegativePID(raw)
			if err != nil {
				result := notifyErrorResult(core.NotifyErrorInvalidRequest, err.Error())
				printNotifyResult(out, o, result)
				return &exitCodeError{code: 5}
			}
		}
		if holderPID > 0 {
			if started, ok := process.StartTime(holderPID); ok {
				holderStarted = started
			}
		}
		if err = gatewayRunning(c.DataDir); err != nil {
			result := notifyErrorResult(core.NotifyErrorGatewayUnavailable, err.Error())
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 4}
		}
		_, configDir, _, err = workspace.InheritedConfig()
		if err != nil {
			result := notifyErrorResult(core.NotifyErrorNotConfigured, err.Error())
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 3}
		}
		transcript, locErr := native.LocateTranscript(configDir, nativeID)
		if locErr != nil {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, locErr.Error())
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		cwd, err = workspace.PhysicalDirectory(transcript.CWD)
		if err != nil {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session working directory is not available")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		if !native.SameProjectDir(native.EncodeProjectDir(cwd), filepath.Base(filepath.Dir(transcript.Path))) {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session physical working directory does not match its transcript project directory")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
		}
		if !c.AdoptWorkAllowed(user, cwd) {
			result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session working directory is outside the configured adoptRoots")
			printNotifyResult(out, o, result)
			return &exitCodeError{code: 5}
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
	} else {
		summary, err = readAttachSummary(o.AttachSummaryFile)
	}
	if err != nil {
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, err.Error())
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}
	title := strings.Join(strings.Fields(o.AttachTitle), " ")
	if strings.TrimSpace(summary) == "" && title == "" {
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, "notify requires a non-empty summary")
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}
	// Pass the full bounded summary so the gateway can send a preview and attach
	// the complete markdown text as a file when it exceeds the message limit.
	req := core.NotifyRequest{
		Kind:            core.ControlKindNotify,
		ID:              core.NewID(),
		At:              time.Now().UnixMilli(),
		User:            user,
		Native:          nativeID,
		Harness:         harness,
		CWD:             cwd,
		HolderPID:       holderPID,
		HolderStarted:   holderStarted,
		Title:           title,
		SessionName:     name,
		Summary:         summary,
		ConfigPath:      o.ConfigPath,
		MessagingSocket: messagingSocket,
		MessagingToken:  messagingToken,
		AgyLSAddress:    agyLSAddress,
		AgyCSRFToken:    agyCSRFToken,
		AgyBin:          agyBin,
	}
	if _, err = writeControlRequest(c.DataDir, req.ID, req); err != nil {
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, err.Error())
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}
	var result core.NotifyResult
	confirmed, err := waitControlResult(ctx, c.DataDir, req.ID, &result)
	if errors.Is(err, errInvalidControlResult) {
		printNotifyResult(out, o, notifyErrorResult(core.NotifyErrorInvalidRequest, "网关拒绝了通知请求：请求格式或大小无效；未发送"))
		return &exitCodeError{code: 5}
	}
	if err != nil {
		printNotifyResult(out, o, notifyErrorResult(core.NotifyErrorTransportFailure, err.Error()))
		return &exitCodeError{code: 6}
	}
	if !confirmed {
		if withdrawControlRequest(c.DataDir, req.ID) {
			printNotifyResult(out, o, notifyErrorResult(core.NotifyErrorTransportFailure, "notification request withdrawn before processing"))
		} else {
			printNotifyResult(out, o, notifyErrorResult(core.NotifyErrorTransportFailure, "notification result unconfirmed; check Feishu and do not resend"))
		}
		return &exitCodeError{code: 6}
	}
	printNotifyResult(out, o, result)
	return &exitCodeError{code: notifyResultExit(result)}
}

func armNextStopNotify(c core.Config, o Options, user, harness, nativeID string, out io.Writer) error {
	pending := relayPendingNotify{
		Native:         nativeID,
		Harness:        harness,
		Title:          strings.Join(strings.Fields(o.AttachTitle), " "),
		Name:           strings.Join(strings.Fields(o.AttachName), " "),
		User:           user,
		CWD:            strings.TrimSpace(o.AttachCWD),
		TranscriptPath: strings.TrimSpace(o.TranscriptPath),
		ConfigPath:     o.ConfigPath,
		ArmedAt:        time.Now().UnixMilli(),
	}
	if harness == "agy" {
		if info, err := resolveAgySessionInfo(nativeID, o); err == nil {
			if pending.CWD == "" {
				pending.CWD = info.CWD
			}
			if pending.Name == "" {
				pending.Name = info.SessionName
			}
			if pending.TranscriptPath == "" {
				pending.TranscriptPath = info.TranscriptPath
			}
			pending.HolderPID = info.HolderPID
		}
	} else {
		if o.AttachHolderSet {
			pending.HolderPID = o.AttachHolderPID
		} else if raw := strings.TrimSpace(os.Getenv("CLAUDE_PID")); raw != "" {
			if pid, err := parseNonNegativePID(raw); err == nil {
				pending.HolderPID = pid
			}
		}
		if pending.TranscriptPath == "" || pending.CWD == "" {
			if _, configDir, _, err := workspace.InheritedConfig(); err == nil {
				if tr, err := native.LocateTranscript(configDir, nativeID); err == nil {
					if pending.TranscriptPath == "" {
						pending.TranscriptPath = tr.Path
					}
					if pending.CWD == "" {
						pending.CWD = tr.CWD
					}
				}
			}
		}
	}
	if pending.CWD != "" {
		if physical, err := workspace.PhysicalDirectory(pending.CWD); err == nil {
			if !c.AdoptWorkAllowed(user, physical) {
				result := notifyErrorResult(core.NotifyErrorInvalidRequest, "local session working directory is outside the configured adoptRoots")
				printNotifyResult(out, o, result)
				return &exitCodeError{code: 5}
			}
			pending.CWD = physical
		}
	}
	if err := writePendingJSON(c.DataDir, pendingNotifyPath(c.DataDir, nativeID), pending); err != nil {
		result := notifyErrorResult(core.NotifyErrorInvalidRequest, "cannot write pending stop notification")
		printNotifyResult(out, o, result)
		return &exitCodeError{code: 5}
	}
	switch {
	case o.JSON:
		data, _ := json.MarshalIndent(map[string]any{
			"ok":      true,
			"armed":   true,
			"native":  nativeID,
			"harness": harness,
		}, "", "  ")
		_, _ = fmt.Fprintln(out, string(data))
	case o.Quiet:
		_, _ = fmt.Fprintf(out, "armed native=%s\n", core.ShortNative(nativeID))
	default:
		_, _ = fmt.Fprintf(out, "Armed next-stop notification for session %s (%s).\n", core.ShortNative(nativeID), harness)
	}
	return &exitCodeError{code: 0}
}

func topicReplyNative(o Options) (string, error) {
	harness := resolveHarness(o.Harness, o.AttachNative)
	nativeID := strings.TrimSpace(o.AttachNative)
	if nativeID == "" {
		if harness == "agy" {
			nativeID = strings.TrimSpace(os.Getenv("ANTIGRAVITY_CONVERSATION_ID"))
		} else {
			nativeID = strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
		}
	}
	if nativeID == "" {
		return "", errors.New("topic reply 需要 --native、CLAUDE_CODE_SESSION_ID 或 ANTIGRAVITY_CONVERSATION_ID")
	}
	if !core.ValidThreadRoot(nativeID) {
		return "", errors.New("--native 不是合法会话 ID")
	}
	return nativeID, nil
}

func runTopicReply(ctx context.Context, c core.Config, o Options, out io.Writer) error {
	if o.DeleteTextFile && o.TopicTextFile != "" && o.TopicTextFile != "-" {
		defer func() { _ = os.Remove(o.TopicTextFile) }()
	}
	fail := func(code int, message string) error {
		result := core.TopicReplyResult{Error: &core.AdoptError{Code: messageCode(code), Message: message}}
		if o.JSON {
			data, _ := json.MarshalIndent(result, "", "  ")
			_, _ = fmt.Fprintln(out, string(data))
		} else if o.Quiet {
			_, _ = fmt.Fprintf(out, "err code=%s %s\n", messageCode(code), message)
		} else {
			_, _ = fmt.Fprintf(out, "Reply not confirmed: %s\n", message)
		}
		return &exitCodeError{code: code}
	}
	if o.TopicMessageID == "" {
		return fail(5, "topic reply 需要 --message-id")
	}
	harness := resolveHarness(o.Harness, o.AttachNative)
	nativeID, err := topicReplyNative(o)
	if err != nil {
		return fail(5, err.Error())
	}
	var text string
	if o.FromTranscript {
		text, err = readTranscriptText(harness, "", nativeID, o.TranscriptPath)
	} else {
		text, err = readTopicText(o.TopicTextFile)
	}
	if err != nil {
		return fail(5, err.Error())
	}
	if strings.TrimSpace(text) == "" {
		return fail(5, "reply text is empty")
	}
	if err = gatewayRunning(c.DataDir); err != nil {
		return fail(4, err.Error())
	}
	req := core.TopicReplyRequest{
		Kind:       core.ControlKindReply,
		ID:         core.NewID(),
		At:         time.Now().UnixMilli(),
		Native:     nativeID,
		Harness:    harness,
		MessageID:  o.TopicMessageID,
		Text:       text,
		ConfigPath: o.ConfigPath,
	}
	if _, err = writeControlRequest(c.DataDir, req.ID, req); err != nil {
		return fail(5, err.Error())
	}
	var result core.TopicReplyResult
	confirmed, err := waitControlResult(ctx, c.DataDir, req.ID, &result)
	if errors.Is(err, errInvalidControlResult) {
		return fail(5, "网关拒绝了回复请求：请求格式或大小无效；未重发")
	}
	if err != nil || !confirmed {
		return fail(6, "reply result unconfirmed; check the topic and do not resend")
	}
	if result.OK {
		// Prevent a subsequent Stop hook from duplicating this manual reply.
		clearPendingReplyIfMatches(c.DataDir, nativeID, o.TopicMessageID)
	}
	if o.JSON {
		data, _ := json.MarshalIndent(result, "", "  ")
		_, _ = fmt.Fprintln(out, string(data))
	} else if o.Quiet {
		if result.OK {
			_, _ = fmt.Fprintf(out, "ok msg=%s\n", result.MessageID)
		} else if result.Error != nil {
			_, _ = fmt.Fprintf(out, "err code=%s %s\n", result.Error.Code, result.Error.Message)
		}
	} else if result.OK {
		_, _ = fmt.Fprintf(out, "Reply delivered: %s\n", result.MessageID)
		for _, warning := range result.Warnings {
			_, _ = fmt.Fprintf(out, "Warning: %s\n", warning)
		}
	} else if result.Error != nil {
		_, _ = fmt.Fprintf(out, "Reply not confirmed: %s\n", result.Error.Message)
	}
	if result.OK {
		return &exitCodeError{code: 0}
	}
	if result.Error == nil {
		return &exitCodeError{code: 5}
	}
	switch result.Error.Code {
	case core.NotifyErrorGatewayUnavailable:
		return &exitCodeError{code: 4}
	case core.NotifyErrorTransportFailure:
		return &exitCodeError{code: 6}
	case core.NotifyErrorUncertain:
		return &exitCodeError{code: 6}
	case core.NotifyErrorNotConfigured:
		return &exitCodeError{code: 3}
	default:
		return &exitCodeError{code: 5}
	}
}

func messageCode(code int) string {
	switch code {
	case 3:
		return core.NotifyErrorNotConfigured
	case 4:
		return core.NotifyErrorGatewayUnavailable
	case 6:
		return core.NotifyErrorTransportFailure
	default:
		return core.NotifyErrorInvalidRequest
	}
}

const notifyHelp = `Send a task-result summary to the owner's adopted Feishu DM topic.

Usage:
  feishu-bot notify [--config PATH]
                    (--summary-file PATH|- | --from-transcript | --arm-next-stop)
                    [--title TEXT] [--native ID] [--holder-pid PID] [--user OPEN_ID]
                    [--harness claude|agy] [--cwd PATH] [--transcript-path PATH]
                    [--name NAME] [--quiet|-q] [--json]

The first call creates the topic; later calls append one reply to the same
topic. --arm-next-stop records a one-shot pending notification and exits 0 so
the Stop hook automatically delivers the final assistant answer with zero
double-generation. --from-transcript reads the latest assistant text directly
from the local transcript. --config defaults to $FEISHU_BOT_CONFIG, then
~/.feishu-bot/config.json. Exit codes: 0 ok, 2 pending or uncertain (do not
resend), 3 not configured, 4 gateway unavailable, 5 invalid request, 6
transport failure. Only 3 and 4 are safe for a legacy DM fallback.
`

const topicHelp = `Reply to a forwarded Feishu topic message from the local session.

Usage:
  feishu-bot topic reply --message-id om_xxx (--text-file -|PATH | --from-transcript)
                         [--native ID] [--harness claude|agy] [--transcript-path PATH]
                         [--config PATH] [--quiet|-q] [--json]

--native defaults to $CLAUDE_CODE_SESSION_ID (claude) or
$ANTIGRAVITY_CONVERSATION_ID (agy). --config defaults to $FEISHU_BOT_CONFIG,
then ~/.feishu-bot/config.json. Normal final answers to forwarded messages are
auto-delivered by the Stop hook; run topic reply directly only when overriding
or customizing the reply. A successful manual reply clears any matching pending
auto-reply so the Stop hook does not duplicate it.
`
