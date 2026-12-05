package core

import (
	"context"
	"net/url"
	"regexp"
)

// Codex queue also accepts exact thread names. Require the canonical UUID so
// an ambiguous display name cannot point a relay at another session.
var codexThreadUUID = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func ValidCodexThreadID(id string) bool { return codexThreadUUID.MatchString(id) }

// Adopted topic states are also written to the adopted_topics table. They are
// repeated here so the CLI, transport and gateway share the report vocabulary
// without importing the store.
const (
	AdoptionPending   = "pending"
	AdoptionOpen      = "open"
	AdoptionUncertain = "uncertain"
)

// Adoption limits keep the root card and first topic reply bounded.
const (
	AdoptTitleRunes   = 80
	AdoptNameRunes    = 80
	AdoptSummaryRunes = 6000
)

// ShortNative returns the native session ID prefix used for display when no
// session name is available.
func ShortNative(native string) string {
	if len(native) > 8 {
		return native[:8]
	}
	return native
}

// TopicAppLink returns the Feishu applink that opens one DM topic. Feishu's
// message lookup uses the same open_chat_id/open_thread_id shape.
func TopicAppLink(chatID, threadID string) string {
	if chatID == "" || threadID == "" {
		return ""
	}
	query := url.Values{
		"open_chat_id":   {chatID},
		"open_thread_id": {threadID},
		"openchatid":     {chatID},
		"openthreadid":   {threadID},
	}
	return "https://applink.feishu.cn/client/thread/open?" + query.Encode()
}

// AttachRequest is the local control-channel request that adopts one running
// local session (Claude Code or Antigravity) into a Feishu DM topic. It is
// written by the CLI below the gateway data directory (mode 0700).
type AttachRequest struct {
	Kind            string `json:"kind,omitempty"`
	ID              string `json:"id"`
	At              int64  `json:"at"`
	User            string `json:"user"`
	Native          string `json:"native"`
	Harness         string `json:"harness,omitempty"`
	CWD             string `json:"cwd,omitempty"`
	HolderPID       int    `json:"holderPid,omitempty"`
	HolderStarted   int64  `json:"holderStarted,omitempty"`
	Title           string `json:"title,omitempty"`
	SessionName     string `json:"sessionName,omitempty"`
	Summary         string `json:"summary,omitempty"`
	ConfigPath      string `json:"configPath,omitempty"`
	MessagingSocket string `json:"messagingSocket,omitempty"`
	MessagingToken  string `json:"messagingToken,omitempty"`
	ReleaseTerminal bool   `json:"releaseTerminal,omitempty"`
	NativeProfile   string `json:"nativeProfile,omitempty"`
	AgyLSAddress    string `json:"agyLsAddress,omitempty"`
	AgyCSRFToken    string `json:"agyCsrfToken,omitempty"`
	AgyBin          string `json:"agyBin,omitempty"`
}

// AttachResult is the gateway's answer to AttachRequest. State is empty for a
// rejected request; pending and uncertain results are not success and must not
// cause the caller to replay the external write.
type AttachResult struct {
	OK            bool     `json:"ok"`
	State         string   `json:"state,omitempty"`
	Room          string   `json:"room,omitempty"`
	ChatID        string   `json:"chatId,omitempty"`
	RootMessageID string   `json:"rootMessageId,omitempty"`
	ThreadID      string   `json:"threadId,omitempty"`
	SessionName   string   `json:"session_name,omitempty"`
	TopicURL      string   `json:"topic_url,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// UserCardSender sends one interactive card to a user's private chat by
// open_id and reports the created message and its chat ID. The adoption flow
// needs the chat ID before any DM chat event has identified it.
type UserCardSender interface {
	SendUserCard(context.Context, string, Args) (messageID, chatID string, err error)
}
