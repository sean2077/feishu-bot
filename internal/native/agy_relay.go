package native

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

const agySendTimeout = 10 * time.Second

// NewAgySender binds the local agentapi relay to the service configuration.
// The child receives only its registered transport credentials and the common
// native environment, never the gateway's Feishu and model secrets.
func NewAgySender(c core.Config) func(context.Context, string, string, string, string, string) (InboxOutcome, error) {
	return func(ctx context.Context, bin, address, token, id, text string) (InboxOutcome, error) {
		home, err := os.UserHomeDir()
		if err != nil {
			return InboxNotSent, err
		}
		env := HarnessEnvironment(c, core.Workspace{Home: home, NativeConfig: "inherit"}, core.Project{}, "agy")
		return sendAgy(ctx, env, bin, address, token, id, text)
	}
}

// sendAgy submits one message to a live local Antigravity conversation
// via `agy agentapi send-message -- <conversationID> <text>`.
//
// Pre-launch validation or binary resolution failures return InboxNotSent;
// exit status 0 returns InboxSubmitted; post-launch errors or timeouts return
// InboxUncertain so callers never auto-retry a potentially delivered message.
// The CSRF token is never included in returned errors.
func sendAgy(ctx context.Context, env []string, agyBin, lsAddress, csrfToken, conversationID, text string) (InboxOutcome, error) {
	lsAddress = strings.TrimSpace(lsAddress)
	csrfToken = strings.TrimSpace(csrfToken)
	conversationID = strings.TrimSpace(conversationID)
	if lsAddress == "" || strings.ContainsRune(lsAddress, 0) {
		return InboxNotSent, errors.New("agy language server address is missing or invalid")
	}
	if csrfToken == "" || strings.ContainsRune(csrfToken, 0) {
		return InboxNotSent, errors.New("agy CSRF token is missing or invalid")
	}
	if !validSessionID(conversationID) {
		return InboxNotSent, errors.New("agy conversation ID is invalid")
	}
	if strings.ContainsRune(text, 0) {
		return InboxNotSent, errors.New("agy relay text contains NUL")
	}
	if strings.TrimSpace(text) == "" {
		return InboxNotSent, errors.New("agy relay text is empty")
	}
	if err := ctx.Err(); err != nil {
		return InboxNotSent, err
	}
	resolved, err := resolveAgyBinary(agyBin)
	if err != nil {
		return InboxNotSent, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, agySendTimeout)
	defer cancel()
	cmd := exec.Command(resolved, "agentapi", "send-message", "--", conversationID, text)
	cmd.Env = agyRelayEnv(env, lsAddress, csrfToken)
	cmd.Stdin = nil
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err = process.Run(sendCtx, cmd); err != nil {
		if errors.Is(err, process.ErrNotStarted) {
			return InboxNotSent, errors.New("agy relay failed to start")
		}
		return InboxUncertain, errors.New("agy relay submission failed")
	}
	return InboxSubmitted, nil
}

func resolveAgyBinary(explicit string) (string, error) {
	bin := strings.TrimSpace(explicit)
	if bin == "" {
		if runtime.GOOS == "windows" {
			bin = "agy.exe"
		} else {
			bin = "agy"
		}
	}
	if strings.ContainsRune(bin, 0) {
		return "", errors.New("agy binary path is invalid")
	}
	if isRejectedScriptExt(bin) {
		return "", errors.New("agy binary must not be a .cmd or .bat script")
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return "", errors.New("agy binary was not found")
	}
	if isRejectedScriptExt(resolved) {
		return "", errors.New("agy binary must not be a .cmd or .bat script")
	}
	return resolved, nil
}

func isRejectedScriptExt(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".cmd" || ext == ".bat"
}

func agyRelayEnv(base []string, lsAddress, csrfToken string) []string {
	out := make([]string, 0, len(base)+2)
	for _, entry := range base {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(name) {
		case "ANTIGRAVITY_CONVERSATION_ID",
			"ANTIGRAVITY_PROJECT_ID",
			"ANTIGRAVITY_TRAJECTORY_ID",
			"ANTIGRAVITY_SOURCE_METADATA",
			"ANTIGRAVITY_LS_ADDRESS",
			"ANTIGRAVITY_CSRF_TOKEN":
			continue
		}
		out = append(out, entry)
	}
	out = append(out, "ANTIGRAVITY_LS_ADDRESS="+lsAddress, "ANTIGRAVITY_CSRF_TOKEN="+csrfToken)
	return out
}
