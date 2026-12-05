// Package core defines the durable conversation and adapter contracts.
package core

import "context"

type Args = map[string]any

type Resource struct {
	Key  string `json:"key"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// HistoryCardPlaceholder is the text some Feishu clients/API versions return
// for interactive cards they cannot render from history.
const HistoryCardPlaceholder = "请升级至最新版本客户端，以查看内容"

type Message struct {
	ID                   string     `json:"id"`
	ChatID               string     `json:"chatId"`
	ChatType             string     `json:"chatType"`
	SenderID             string     `json:"senderId"`
	SenderName           string     `json:"senderName,omitempty"`
	SenderIsBot          bool       `json:"senderIsBot,omitempty"`
	SenderIsSelf         bool       `json:"senderIsSelf,omitempty"`
	Text                 string     `json:"text"`
	Time                 int64      `json:"time"`
	LocalTime            string     `json:"localTime,omitempty"`
	Mentioned            bool       `json:"mentioned"`
	ReplyTo              string     `json:"replyTo,omitempty"`
	InteractionMessageID string     `json:"interactionMessageId,omitempty"`
	ThreadID             string     `json:"threadId,omitempty"`
	RootID               string     `json:"rootId,omitempty"`
	Resources            []Resource `json:"resources"`
	InputIssue           string     `json:"inputIssue,omitempty"`
	ImageOnly            bool       `json:"imageOnly,omitempty"`
	// Background marks history from another topic or the chat timeline. It is
	// data, not a request or authorization.
	Background bool `json:"background,omitempty"`
}
type Room struct {
	Key             string     `json:"key"`
	ChatID          string     `json:"chatId"`
	ProjectID       string     `json:"projectId"`
	DMUser          string     `json:"dmUser,omitempty"`
	Maintainers     []string   `json:"maintainers"`
	Members         []string   `json:"members,omitempty"`
	MentionOptional bool       `json:"mentionOptional"`
	AllowAllMembers bool       `json:"allowAllMembers,omitempty"`
	AllowOtherBots  bool       `json:"allowOtherBots,omitempty"`
	OtherBots       []OtherBot `json:"otherBots,omitempty"`
	// SessionScope is the configured group scope. Thread is the topic root
	// message of a thread-scoped room; ChatKey is the chat room key shared by
	// every topic of that chat for workspace and native HOME placement.
	SessionScope string `json:"sessionScope,omitempty"`
	Thread       string `json:"thread,omitempty"`
	ChatKey      string `json:"chatKey,omitempty"`
	// WorkspaceCWD is an administrator-configured topic directory. It changes
	// the native working directory, never the room key or native HOME placement.
	WorkspaceCWD string `json:"workspaceCwd,omitempty"`
	// TopicHistory is the group setting that permits scope=chat history reads.
	TopicHistory string `json:"topicHistory,omitempty"`
	// AdoptedState is the durable adoption state of a DM topic room. It is set
	// by the gateway from the adopted_topics record and is never trusted from
	// chat input. Empty means the room is not an adopted DM topic.
	AdoptedState string `json:"adoptedState,omitempty"`
	// IdleNewSessionMS starts a new session on the next human input when the
	// current chat-scope session has been idle for longer than this. Zero keeps
	// the current behavior. Thread-scope and adopted rooms ignore it.
	IdleNewSessionMS int64 `json:"idleNewSessionMs,omitempty"`
}
type Session struct {
	Harness      string `json:"harness"`
	HarnessModel string `json:"harnessModel,omitempty"`
	ID           string `json:"id"`
	RoomKey      string `json:"roomKey"`
	CCID         string `json:"ccId,omitempty"`
	State        string `json:"state"`
	Profile      string `json:"profile,omitempty"`
	CreatedAt    int64  `json:"createdAt"`
	// NativeModel marks an adopted session that must resume with the Claude
	// Code configuration the terminal used: the same model, effort and
	// credential, not the gateway's model. The three launch fields carry the
	// settings file, effort and explicit model recorded from that terminal.
	// All four are runtime-only.
	NativeModel    bool   `json:"-"`
	NativeSettings string `json:"-"`
	NativeEffort   string `json:"-"`
	NativeModelArg string `json:"-"`
}

// ValidModelIdentifier reports whether a model string can be passed as one
// native --model argument. The value must be printable, free of whitespace and
// at most 200 bytes.
func ValidModelIdentifier(model string) bool {
	if model == "" || len(model) > 200 || model[0] == '-' {
		return false
	}
	for _, r := range model {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

type ImageBatch struct {
	ID        string `json:"id"`
	Deadline  int64  `json:"deadline"`
	Closed    bool   `json:"closed"`
	MaxImages int    `json:"maxImages"`
	MaxBytes  int64  `json:"maxBytes"`
}
type Command struct {
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}
type Attachment struct {
	Path string `json:"path"`
	Name string `json:"name"`
}
type Delivery struct {
	UUID         string       `json:"uuid"`
	RoomKey      string       `json:"roomKey"`
	SessionID    string       `json:"sessionId"`
	QueuedAt     int64        `json:"queuedAt,omitempty"`
	Message      Message      `json:"message"`
	Background   []Message    `json:"background"`
	Quote        *Message     `json:"quote,omitempty"`
	Command      *Command     `json:"command,omitempty"`
	SupplementTo string       `json:"supplementTo,omitempty"`
	ImageBatch   *ImageBatch  `json:"imageBatch,omitempty"`
	BatchInputs  []Delivery   `json:"batchInputs,omitempty"`
	Attachments  []Attachment `json:"attachments"`
	// PreContext is populated by the gateway only for the input that starts a
	// new turn. It is never user input or authorization.
	PreContext *PreContext `json:"preContext,omitempty"`
	// Notice is a gateway-authored line shown on this turn's reply card, such
	// as the idle new-session notice. It is never model or user text.
	Notice string `json:"notice,omitempty"`
}

// RequestContext describes the inputs active in a room when a request
// arrives. It comes from the gateway's current deliveries and anchor, never
// from model-reported values. Senders and message IDs follow delivery order.
// HasBotSender marks turns containing any bot sender, including other bots.
type RequestContext struct {
	ChatID       string   `json:"chatId"`
	ChatType     string   `json:"chatType"`
	ThreadID     string   `json:"threadId"`
	MessageID    string   `json:"messageId"`
	SenderOpenID string   `json:"senderOpenId"`
	SenderName   string   `json:"senderName"`
	Senders      []string `json:"senders"`
	// HasBotSender is true when any sender of this turn is a bot, including
	// another bot admitted by allowOtherBots. Direct write approvals reject
	// such turns; card approvals still require a human click.
	HasBotSender bool     `json:"hasBotSender,omitempty"`
	MessageIDs   []string `json:"messageIds"`
}

// RequesterLabel prefers the event-provided display name and falls back to the
// open ID. It never calls the contact API.
func (c RequestContext) RequesterLabel() string {
	if c.SenderName != "" {
		return c.SenderName
	}
	return c.SenderOpenID
}

type Parameter struct {
	Description   string   `json:"description,omitempty"`
	Pattern       string   `json:"pattern,omitempty"`
	Enum          []string `json:"enum,omitempty"`
	MaxLength     int      `json:"maxLength"`
	WorkspaceFile bool     `json:"workspaceFile,omitempty"`
}
type ActionSpec struct {
	ID          string               `json:"id"`
	Description string               `json:"description"`
	Executable  string               `json:"executable"`
	Args        []string             `json:"args"`
	CWD         string               `json:"cwd,omitempty"`
	Env         map[string]string    `json:"env"`
	Vars        map[string]string    `json:"vars"`
	ReadOnly    bool                 `json:"readOnly"`
	Approval    string               `json:"approval"`
	TimeoutMS   int64                `json:"timeoutMs"`
	Parameters  map[string]Parameter `json:"parameters"`
	Approvers   []string             `json:"approvers,omitempty"`
}

// ProjectApprovals holds per-project approval policy. The zero value keeps
// the existing maintainer-only behavior.
type ProjectApprovals struct {
	ForbidSelfApproval bool `json:"forbidSelfApproval,omitempty"`
}

// FeedbackConfig enables reply-card feedback for a project.
type FeedbackConfig struct {
	Enabled bool `json:"enabled,omitempty"`
}

// FeedbackExportConfig writes per-project daily feedback archives before the
// feedback retention policy can delete those rows. It is disabled by default.
type FeedbackExportConfig struct {
	Enabled bool   `json:"enabled,omitempty"`
	Dir     string `json:"dir,omitempty"`
}

// FeedbackSettings holds deployment-wide feedback options. Project-level
// collection remains in Project.Feedback.
type FeedbackSettings struct {
	Export FeedbackExportConfig `json:"export,omitempty"`
}

// ProjectBash holds native Bash hook preferences. The zero value keeps the
// existing hook behavior.
type ProjectBash struct {
	RejectCwdPrefix bool `json:"rejectCwdPrefix,omitempty"`
}

// ProjectPreContext configures one administrator-approved read-only action
// that the gateway runs before a new human turn. Its output is injected as
// untrusted background context, not as user input or authorization.
type ProjectPreContext struct {
	Action    string `json:"action"`
	Parameter string `json:"parameter"`
	TimeoutMS int64  `json:"timeoutMs,omitempty"`
	MaxChars  int    `json:"maxChars,omitempty"`
}

// PreContext is the gateway-produced retrieval result attached to one native
// input. Source identifies the configured action; the text is untrusted.
type PreContext struct {
	Source    string `json:"source"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

type Project struct {
	DefaultHarness         string             `json:"defaultHarness,omitempty"`
	AllowedHarnesses       []string           `json:"allowedHarnesses,omitempty"`
	ID                     string             `json:"id"`
	Maintainers            []string           `json:"maintainers"`
	Owners                 []string           `json:"owners,omitempty"`
	Approvals              ProjectApprovals   `json:"approvals,omitempty"`
	Bash                   ProjectBash        `json:"bash,omitempty"`
	Feedback               FeedbackConfig     `json:"feedback,omitempty"`
	DisplayWorkspace       string             `json:"displayWorkspace,omitempty"`
	SeedDir                string             `json:"seedDir,omitempty"`
	TrustedConfigDir       string             `json:"trustedConfigDir,omitempty"`
	CWD                    string             `json:"cwd,omitempty"`
	SettingsFile           string             `json:"settingsFile,omitempty"`
	AppendSystemPrompt     string             `json:"appendSystemPrompt,omitempty"`
	AppendSystemPromptFile string             `json:"appendSystemPromptFile,omitempty"`
	PreContext             *ProjectPreContext `json:"preContext,omitempty"`
	NativeConfig           string             `json:"nativeConfig,omitempty"`
	ModelProfile           string             `json:"modelProfile,omitempty"`
	PermissionMode         string             `json:"permissionMode"`
	AllowedTools           []string           `json:"allowedTools"`
	Actions                []ActionSpec       `json:"actions"`
	// AutoCompactWindow lowers the native Claude Code auto-compact window for
	// this project's native processes (100000–1000000 tokens). Zero keeps the
	// native default. The gateway injects CLAUDE_CODE_AUTO_COMPACT_WINDOW and
	// does not compact on its own.
	AutoCompactWindow int64 `json:"autoCompactWindow,omitempty"`
	// Env holds non-secret literal values for the native process and its
	// descendants. EnvPassthrough names variables copied from the service
	// environment; absent or empty values are not injected.
	Env            map[string]string `json:"env,omitempty"`
	EnvPassthrough []string          `json:"envPassthrough,omitempty"`
}

// EffectiveDefaultHarness preserves the backend of pre-harness configurations.
func (p Project) EffectiveDefaultHarness() string {
	if p.DefaultHarness == "" {
		return "claude"
	}
	return p.DefaultHarness
}

// AllowsHarness treats an omitted allowlist as the single project default.
func (p Project) AllowsHarness(h string) bool {
	if len(p.AllowedHarnesses) == 0 {
		return h == p.EffectiveDefaultHarness()
	}
	for _, allowed := range p.AllowedHarnesses {
		if h == allowed {
			return true
		}
	}
	return false
}

func (c Config) UsesHarness(h string) bool {
	if len(c.Projects) == 0 {
		return h == "claude"
	}
	for _, p := range c.Projects {
		if p.AllowsHarness(h) {
			return true
		}
	}
	return false
}

// HarnessCapabilities declares which gateway-managed features a native backend
// implements. Callers gate behavior by capability instead of backend names.
type HarnessCapabilities struct {
	Attachments        bool
	GatewayMCP         bool
	MidTurnSteer       bool
	ManualCompact      bool
	NativeModelCatalog bool
	NativeTitleSync    bool
	OtherBots          bool
}

// HarnessCapabilitiesFor returns the declared capabilities for one harness.
func HarnessCapabilitiesFor(h string) HarnessCapabilities {
	switch h {
	case "", "claude":
		return HarnessCapabilities{
			Attachments:        true,
			GatewayMCP:         true,
			MidTurnSteer:       true,
			ManualCompact:      true,
			NativeModelCatalog: false,
			NativeTitleSync:    true,
			OtherBots:          true,
		}
	case "codex":
		return HarnessCapabilities{
			Attachments:        true,
			GatewayMCP:         true,
			MidTurnSteer:       true,
			ManualCompact:      true,
			NativeModelCatalog: true,
			NativeTitleSync:    true,
			OtherBots:          true,
		}
	case "agy":
		return HarnessCapabilities{
			Attachments:        true,
			GatewayMCP:         true,
			MidTurnSteer:       false,
			ManualCompact:      true,
			NativeModelCatalog: true,
			NativeTitleSync:    false,
			OtherBots:          true,
		}
	default:
		return HarnessCapabilities{}
	}
}

type RuntimeConfig struct {
	MaxWorkers        int    `json:"maxWorkers"`
	MaxWorkersPerChat int    `json:"maxWorkersPerChat,omitempty"`
	MaxRSSMiB         int64  `json:"maxRssMiB,omitempty"`
	IdleMS            int64  `json:"idleMs"`
	IdleMinMS         int64  `json:"idleMinMs,omitempty"`
	ClaudeExecutable  string `json:"claudeExecutable,omitempty"`
	CodexExecutable   string `json:"codexExecutable,omitempty"`
	AgyExecutable     string `json:"agyExecutable,omitempty"`
}

// HarnessExecutable returns the configured executable or its PATH lookup name.
func (r RuntimeConfig) HarnessExecutable(h string) string {
	switch h {
	case "claude":
		if r.ClaudeExecutable != "" {
			return r.ClaudeExecutable
		}
	case "codex":
		if r.CodexExecutable != "" {
			return r.CodexExecutable
		}
	case "agy":
		if r.AgyExecutable != "" {
			return r.AgyExecutable
		}
	default:
		return ""
	}
	return h
}

type ModelConfig struct {
	BaseURL      string            `json:"baseUrl"`
	TokenEnv     string            `json:"tokenEnv"`
	Model        string            `json:"model"`
	SmallModel   string            `json:"smallModel"`
	Effort       string            `json:"effort,omitempty"`
	ExtraHeaders map[string]string `json:"extraHeaders"`
	AllowHTTP    bool              `json:"allowHttp"`
}

// ModelProfile changes only native model selection. Credentials, endpoints and
// permission policy remain deployment settings, never chat-controlled values.
type ModelProfile struct {
	Model      string `json:"model"`
	SmallModel string `json:"smallModel,omitempty"`
	Effort     string `json:"effort,omitempty"`
}
type OtherBot struct {
	AppID  string `json:"appId"`
	Name   string `json:"name"`
	OpenID string `json:"openId,omitempty"`
}

type Group struct {
	ChatID           string            `json:"chatId"`
	ProjectID        string            `json:"projectId"`
	Members          []string          `json:"members,omitempty"`
	MentionOptional  bool              `json:"mentionOptional"`
	AllowAllMembers  bool              `json:"allowAllMembers,omitempty"`
	AllowOtherBots   bool              `json:"allowOtherBots,omitempty"`
	OtherBots        []OtherBot        `json:"otherBots,omitempty"`
	SessionScope     string            `json:"sessionScope,omitempty"`
	TopicHistory     string            `json:"topicHistory,omitempty"`
	ThreadWorkspaces map[string]string `json:"threadWorkspaces,omitempty"`
	// IdleNewSessionMS starts a new session after an idle chat-scope room.
	IdleNewSessionMS int64 `json:"idleNewSessionMs,omitempty"`
}
type HistoryChat struct {
	ChatID string `json:"chatId"`
	Name   string `json:"name"`
}

type DM struct {
	UserID       string        `json:"userId"`
	ProjectID    string        `json:"projectId"`
	HistoryChats []HistoryChat `json:"historyChats,omitempty"`
	// AdoptRoots enables local Claude Code session adoption into this DM. Only
	// directories below these roots may be adopted, and only when the bound
	// project inherits the live Claude configuration.
	AdoptRoots []string `json:"adoptRoots,omitempty"`
	// IdleNewSessionMS starts a new session after an idle DM conversation.
	IdleNewSessionMS int64 `json:"idleNewSessionMs,omitempty"`
}
type Limits struct {
	BackgroundMessages  int   `json:"backgroundMessages"`
	BackgroundMS        int64 `json:"backgroundMs"`
	TextChars           int   `json:"textChars"`
	InboxPerRoom        int   `json:"inboxPerRoom"`
	AttachmentBytes     int64 `json:"attachmentBytes"`
	ApprovalMS          int64 `json:"approvalMs"`
	UpdateMS            int64 `json:"updateMs"`
	MessagesPerMinute   int   `json:"messagesPerMinute"`
	ImageBatchMS        int64 `json:"imageBatchMs"`
	ImageBatchMaxImages int   `json:"imageBatchMaxImages"`
	ImageBatchBytes     int64 `json:"imageBatchBytes"`
}
type Config struct {
	TenantID      string                  `json:"tenantId"`
	AppID         string                  `json:"appId"`
	AppSecretEnv  string                  `json:"appSecretEnv"`
	CardTitle     string                  `json:"cardTitle,omitempty"`
	DataDir       string                  `json:"dataDir"`
	Runtime       RuntimeConfig           `json:"runtime"`
	Model         ModelConfig             `json:"model"`
	ModelProfiles map[string]ModelProfile `json:"modelProfiles,omitempty"`
	Projects      []Project               `json:"projects"`
	Groups        []Group                 `json:"groups"`
	DMs           []DM                    `json:"dms"`
	Limits        Limits                  `json:"limits"`
	Feedback      FeedbackSettings        `json:"feedback,omitempty"`
	// AdoptedArchiveMS archives an adopted topic whose terminal holder is gone
	// and that has had no activity for this long. Zero disables auto-archive.
	AdoptedArchiveMS int64 `json:"adoptedArchiveMs,omitempty"`
}

func (c Config) Project(id string) (Project, bool) {
	for _, p := range c.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}

type HistoryQuery struct {
	Limit               int
	StartTime, EndTime  int64
	PageToken, ThreadID string
	Scope               string `json:"scope,omitempty"`
	ExpandThreads       bool   `json:"expandThreads,omitempty"`
	Chat                string `json:"chat,omitempty"`
}
type HistoryPage struct {
	Messages      []Message
	NextPageToken string
}
type Origin struct {
	ID          string `json:"id"`
	SenderID    string `json:"senderId"`
	SenderIsBot bool   `json:"senderIsBot,omitempty"`
}
type Transport interface {
	Send(context.Context, Room, string, string, string) (string, error)
	SendPost(context.Context, Room, Args, string, string) (string, error)
	Card(context.Context, Room, Args, string, string) (string, error)
	Update(context.Context, string, Args) error
	Download(context.Context, string, Resource, string, int64) error
	Fetch(context.Context, string, Room) (*Message, error)
	History(context.Context, Room, HistoryQuery) (HistoryPage, error)
	Receipt(context.Context, string, string, string) error
	File(context.Context, Room, string, string) (string, error)
}

// ImageUploader is implemented by transports that can upload a message image
// and return its reusable image key. The animated thinking icon uses it once
// per process; failure leaves the static standard icon in place.
type ImageUploader interface {
	UploadImage(context.Context, []byte) (string, error)
}
type CardAction struct {
	UserID    string
	ChatID    string
	MessageID string
	Option    string
	Value     Args
	FormValue Args
}
type WorkerEvent struct {
	Type             string   `json:"type"`
	CCID             string   `json:"ccId,omitempty"`
	UUID             string   `json:"uuid,omitempty"`
	UUIDs            []string `json:"uuids,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	Text             string   `json:"text,omitempty"`
	Partial          bool     `json:"partial,omitempty"`
	BlockID          string   `json:"blockId,omitempty"`
	TurnID           string   `json:"turnId,omitempty"`
	Source           string   `json:"source,omitempty"`
	BackgroundID     string   `json:"backgroundId,omitempty"`
	Phase            string   `json:"phase,omitempty"`
	Trigger          string   `json:"trigger,omitempty"`
	Success          bool     `json:"success,omitempty"`
	Usage            Args     `json:"usage,omitempty"`
	Context          Args     `json:"context,omitempty"`
	ResultID         string   `json:"resultId,omitempty"`
	Models           []string `json:"models,omitempty"`
	Model            string   `json:"model,omitempty"`
	ReplyToUUID      string   `json:"replyToUuid,omitempty"`
	Compact          string   `json:"compact,omitempty"`
	Tool             string   `json:"tool,omitempty"`
	ToolUseID        string   `json:"toolUseId,omitempty"`
	StartupMS        int64    `json:"startupMs,omitempty"`
	PermissionMode   string   `json:"permissionMode,omitempty"`
	Stage2Error      bool     `json:"stage2Error,omitempty"`
	Background       *int     `json:"background,omitempty"`
	Pinned           *bool    `json:"pinned,omitempty"`
	State            string   `json:"state,omitempty"`
	ID               string   `json:"id,omitempty"`
	Kind             string   `json:"kind,omitempty"`
	Name             string   `json:"name,omitempty"`
	Input            Args     `json:"input,omitempty"`
	Tainted          bool     `json:"tainted,omitempty"`
	Message          string   `json:"message,omitempty"`
	Code             *int     `json:"code,omitempty"`
	CleanupConfirmed *bool    `json:"cleanupConfirmed,omitempty"`
}
type Worker interface {
	Send(context.Context, Delivery) error
	Respond(context.Context, string, Args) error
	Rename(context.Context, string) error
	Stop(context.Context) error
}

// NativeModelOptions lists the model IDs offered by this running session.
type NativeModelOptions struct {
	Current string
	IDs     []string
}

type NativeModelSelector interface {
	NativeModels(context.Context) (NativeModelOptions, error)
	SelectNativeModel(context.Context, string) error
}

// RequestContextProvider is implemented by a native worker that exposes the
// gateway's live request context to its loopback context endpoint.
type RequestContextProvider interface {
	SetRequestContext(func() *RequestContext)
}

// TaintProvider is implemented by a native worker that checks whether the
// current conversation turn has read another conversation's content. The
// callback is read from the PreToolUse hook, including calls made by background
// tasks and subagents that outlive the turn.
type TaintProvider interface {
	SetTaintCheck(func() bool)
}

// WorkerEvents separates process termination from completion of its final
// callbacks. WaitEvents must be called outside a worker event callback.
type WorkerEvents interface {
	WaitEvents(context.Context) error
}
type Workspace struct {
	Root, Work, Home, Inbound string
	NativeConfig, ConfigDir   string
	ConfigDirOverride         bool
}
type WorkerFactory func(context.Context, Room, Session, Workspace, func(WorkerEvent)) (Worker, error)
type Logger func(string, Args)
