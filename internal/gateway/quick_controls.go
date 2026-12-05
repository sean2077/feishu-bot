package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sean2077/feishu-bot/internal/core"
)

type quickControl struct {
	Room          string `json:"room"`
	Session       string `json:"session"`
	Revision      string `json:"revision"`
	Turn          string `json:"turn,omitempty"`
	Output        string `json:"output,omitempty"`
	Requester     string `json:"requester,omitempty"`
	Confirm       bool   `json:"confirm,omitempty"`
	TargetSession string `json:"targetSession,omitempty"`
	Query         string `json:"query,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
	Action        string `json:"action"`
}

func messageReply(m core.Message) string {
	if m.InteractionMessageID != "" {
		return m.InteractionMessageID
	}
	return m.ID
}

func (g *Gateway) signQuick(p quickControl) string {
	data, _ := json.Marshal(p)
	mac := hmac.New(sha256.New, g.historyKey[:])
	_, _ = mac.Write([]byte("quick/v1\x00"))
	_, _ = mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(data) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (g *Gateway) readQuick(token string) (quickControl, bool) {
	var p quickControl
	if len(token) > 4096 {
		return p, false
	}
	payload, signature, ok := strings.Cut(token, ".")
	if !ok {
		return p, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return p, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return p, false
	}
	mac := hmac.New(sha256.New, g.historyKey[:])
	_, _ = mac.Write([]byte("quick/v1\x00"))
	_, _ = mac.Write(data)
	if !hmac.Equal(sig, mac.Sum(nil)) || json.Unmarshal(data, &p) != nil || p.Room == "" || p.Session == "" || p.Revision == "" {
		return quickControl{}, false
	}
	return p, true
}

// Identical render context produces identical JSON. In particular, wall time
// must not invalidate streaming snapshot deduplication or a frozen create body.
func (g *Gateway) quickControls(r core.Room, session, turn, output string) []any {
	return g.quickControlSet(r, session, turn, output, "", "", false, true)
}

// quickTurnControls carries the requester of the turn in the signed payload.
// The requester is taken from the native anchor, never from a card callback.
func (g *Gateway) quickTurnControls(r core.Room, session, turn, output, requester, harness string) []any {
	return g.quickControlSet(r, session, turn, output, "", requester, false, core.HarnessCapabilitiesFor(harness).MidTurnSteer)
}

// A later failed delivery attempt gets new controls, while duplicate clicks on
// the same visible attempt remain one-shot. The outbox ID itself stays stable.
func (g *Gateway) quickOutputControls(r core.Room, session, output string, attempt int) []any {
	return g.quickControlSet(r, session, "", output, "retry:"+strconv.Itoa(attempt), "", true, true)
}

// quickFinalControls is the compact terminal card: only status stays visible;
// session/answer actions are folded into the overflow menu.
func (g *Gateway) quickFinalControls(r core.Room, session, output string) []any {
	return g.quickControlSet(r, session, "", output, "final", "", false, true)
}

func (g *Gateway) quickRevision(r core.Room, session, turn, output, salt string) string {
	return core.Hash(jsonText([]string{r.Key, session, turn, output, salt}))[:32]
}

func (g *Gateway) quickControlSet(r core.Room, session, turn, output, salt, requester string, retry, supportsSupplement bool) []any {
	if session == "" {
		return nil
	}
	p := quickControl{Room: r.Key, Session: session, Turn: turn, Output: output, Requester: requester}
	p.Revision = g.quickRevision(r, session, turn, output, salt)
	makeButton := func(action, label, style string) core.Args {
		q := p
		q.Action = action
		b := button(label, nil, style)
		delete(b, "value")
		element := action
		if element == "supplement" {
			element = "extra"
		}
		b["element_id"] = "gateway_quick_" + element
		b["behaviors"] = []any{core.Args{"type": "callback", "value": core.Args{"quick_control": g.signQuick(q)}}}
		return b
	}
	visible := []any{makeButton("status", "查看状态", "default")}
	overflowActions := []string{"answer"}
	if turn != "" {
		overflowActions = append(overflowActions, "stop")
	}
	if retry && output != "" {
		overflowActions = append(overflowActions, "retry")
	}
	labels := map[string]string{"answer": "待回答", "stop": "停止本轮", "retry": "重试交付"}
	tokens := core.Args{}
	options := []any{}
	for _, action := range overflowActions {
		q := p
		q.Action = action
		if action == "retry" {
			q.Confirm = true
		}
		tokens[action] = g.signQuick(q)
		options = append(options, core.Args{
			"text":  core.Args{"tag": "plain_text", "content": labels[action]},
			"value": action,
		})
	}
	overflow := core.Args{
		"tag":        "overflow",
		"element_id": "gateway_quick_more",
		"options":    options,
		"behaviors":  []any{core.Args{"type": "callback", "value": core.Args{"quick_controls": tokens}}},
	}
	columns := []any{}
	for _, b := range visible {
		columns = append(columns, core.Args{"tag": "column", "width": "auto", "elements": []any{b}})
	}
	// Keep the more menu on the same row as the visible controls. A separate
	// overflow element renders on its own line and wastes vertical space.
	columns = append(columns, core.Args{"tag": "column", "width": "auto", "elements": []any{overflow}})
	result := []any{
		core.Args{"tag": "hr", "element_id": "gateway_quick_div"},
		core.Args{"tag": "column_set", "element_id": "gateway_quick_row", "flex_mode": "none", "horizontal_spacing": "medium", "columns": columns},
	}
	if turn != "" && supportsSupplement {
		submit := makeButton("supplement", "发送", "primary_filled")
		submit["name"] = "quick_supplement_submit"
		submit["form_action_type"] = "submit"
		result = append(result, core.Args{"tag": "form", "element_id": "gateway_quick_form", "name": "quick_supplement_form", "elements": []any{
			core.Args{"tag": "column_set", "flex_mode": "none", "horizontal_spacing": "medium", "columns": []any{
				core.Args{"tag": "column", "width": "weighted", "weight": 1, "vertical_align": "bottom", "elements": []any{
					core.Args{"tag": "input", "name": "quick_supplement", "input_type": "multiline_text", "rows": 2, "width": "fill", "max_length": min(1000, g.config.Limits.TextChars), "required": true, "placeholder": core.Args{"tag": "plain_text", "content": "仅补充这次正在执行的前台任务"}},
				}},
				core.Args{"tag": "column", "width": "auto", "vertical_align": "bottom", "elements": []any{submit}},
			}},
		}})
	}
	return result
}

func replaceQuickControls(card core.Args, controls []any) core.Args {
	data, err := json.Marshal(card)
	if err != nil {
		return card
	}
	copy := core.Args{}
	if json.Unmarshal(data, &copy) != nil {
		return card
	}
	body := argsOf(copy["body"])
	if body == nil {
		return copy
	}
	old, _ := body["elements"].([]any)
	elements := make([]any, 0, len(old)+len(controls))
	for _, element := range old {
		if !strings.HasPrefix(stringArg(argsOf(element), "element_id"), "gateway_quick_") {
			elements = append(elements, element)
		}
	}
	body["elements"] = append(elements, controls...)
	copy["body"] = body
	return copy
}

// Bind only after successful platform delivery and outside an existing store
// transaction (the store deliberately owns one SQLite connection).
func (g *Gateway) bindQuickControls(message string, card core.Args) error {
	if message == "" {
		return nil
	}
	var found *quickControl
	mismatch := false
	record := func(token string) {
		p, valid := g.readQuick(token)
		if !valid {
			return
		}
		if found != nil && (found.Room != p.Room || found.Session != p.Session || found.Revision != p.Revision) {
			mismatch = true
		}
		q := p
		found = &q
	}
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			if token, ok := v["quick_control"].(string); ok {
				record(token)
			}
			if controls := argsOf(v["quick_controls"]); controls != nil {
				for _, raw := range controls {
					if token, ok := raw.(string); ok {
						record(token)
					}
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(card)
	if mismatch {
		return errors.New("card controls refer to multiple revisions")
	}
	if found == nil {
		_, err := g.store.DB.Exec("DELETE FROM card_controls WHERE message=?", message)
		return err
	}
	now := time.Now().UnixMilli()
	return g.store.Transaction(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM card_controls WHERE expires<=?", now); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM card_control_uses WHERE message=? AND revision!=?", message, found.Revision); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO card_controls(message,room,session,revision,expires) VALUES(?,?,?,?,?) ON CONFLICT(message) DO UPDATE SET room=excluded.room,session=excluded.session,revision=excluded.revision,expires=excluded.expires`, message, found.Room, found.Session, found.Revision, now+int64(24*time.Hour/time.Millisecond))
		return err
	})
}

func (g *Gateway) quickBound(ctx context.Context, a core.CardAction, p quickControl) bool {
	var n int
	err := g.store.DB.QueryRowContext(ctx, `SELECT count(*) FROM card_controls c JOIN sessions s ON s.id=c.session AND s.room=c.room WHERE c.message=? AND c.room=? AND c.session=? AND c.revision=? AND c.expires>? AND s.state='open'`, a.MessageID, p.Room, p.Session, p.Revision, time.Now().UnixMilli()).Scan(&n)
	return err == nil && n == 1
}

func (g *Gateway) claimQuick(ctx context.Context, a core.CardAction, p quickControl) (bool, error) {
	claimed := false
	err := g.store.Transaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO card_control_uses(message,revision,action)
SELECT c.message,c.revision,? FROM card_controls c JOIN sessions s ON s.id=c.session AND s.room=c.room
WHERE c.message=? AND c.room=? AND c.session=? AND c.revision=? AND c.expires>? AND s.state='open'`, p.Action, a.MessageID, p.Room, p.Session, p.Revision, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		claimed = n == 1
		return err
	})
	return claimed && err == nil, err
}

func (g *Gateway) quickRate(ctx context.Context, r core.Room, actor string) bool {
	if !lockWithin(ctx, &g.mu) {
		return false
	}
	now := time.Now().UnixMilli()
	defer g.mu.Unlock()
	// Same budget as messages: per chat and author across all topics.
	key := r.WorkspaceKey() + ":" + actor
	recent := g.rates[key][:0]
	for _, at := range g.rates[key] {
		if at > now-60000 {
			recent = append(recent, at)
		}
	}
	allowed := len(recent) < g.config.Limits.MessagesPerMinute
	if allowed {
		recent = append(recent, now)
	}
	g.rates[key] = recent
	return allowed
}

func (g *Gateway) quickAction(ctx context.Context, a core.CardAction) (string, bool, error) {
	token := stringArg(a.Value, "quick_control")
	if token == "" && a.Option != "" {
		token = stringArg(argsOf(a.Value["quick_controls"]), a.Option)
	}
	if token == "" {
		return "", false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", true, err
	}
	p, valid := g.readQuick(token)
	isFeedback := p.Action == "feedback_useful" || p.Action == "feedback_useless"
	if !valid {
		_, isFeedback = feedbackPayload(token)
	}
	if isFeedback {
		text, err := g.feedbackAction(ctx, a, token)
		return text, true, err
	}
	if !valid {
		return "此快捷操作已失效，请使用最新卡片或命令。", true, nil
	}
	r, allowed := g.roomFromKey(p.Room)
	if !allowed || a.ChatID != r.ChatID || a.MessageID == "" || !AuthorizedAuthor(r, a.UserID) {
		return "", true, nil
	}
	// Cards delivered before the feature was retired still carry a signed copy
	// control. Acknowledge the click even when the binding has expired or the
	// session has moved on; do not resend text.
	if p.Action == "copy" {
		return "复制功能已下线。", true, nil
	}
	if !g.quickBound(ctx, a, p) {
		if err := ctx.Err(); err != nil {
			return "", true, err
		}
		return "卡片已刷新、过期或会话已切换，请使用最新卡片。", true, nil
	}
	if p.Action == "stop" {
		if !canManage(r, a.UserID) && (p.Requester == "" || a.UserID != p.Requester) {
			return "只有提问人或管理员可以停止本轮。", true, nil
		}
	} else if (p.Action == "retry" || p.Action == "resume") && !canManage(r, a.UserID) {
		return "此操作需要本聊天维护者。", true, nil
	}
	if p.Action != "stop" && !g.quickRate(ctx, r, a.UserID) {
		if err := ctx.Err(); err != nil {
			return "", true, err
		}
		return "操作过于频繁，请稍后再试。", true, nil
	}
	if err := ctx.Err(); err != nil {
		return "", true, err
	}
	m := core.Message{ID: a.MessageID, ChatID: r.ChatID, SenderID: a.UserID}
	switch p.Action {
	case "status":
		g.task(func() { g.refreshStatusCard(r, a.UserID) })
		return "正在刷新状态卡片。", true, nil
	case "resume_interrupted":
		return g.resumeInterrupted(ctx, r, a, p)
	case "answer":
		if !lockWithin(ctx, &g.approvalMu) {
			return "", true, ctx.Err()
		}
		ids := []string{}
		for id, request := range g.approvals {
			if request.room.Key == r.Key && request.session == p.Session && request.kind == "question" && request.expires > time.Now().UnixMilli() {
				ids = append(ids, id)
			}
		}
		g.approvalMu.Unlock()
		if len(ids) == 0 {
			return "当前没有待回答问题；审批仍需使用相应审批卡。", true, nil
		}
		sort.Strings(ids)
		lines := []string{"请在最新追问卡选择并提交；也可回复："}
		for _, id := range ids {
			lines = append(lines, "`/answer "+id+" 回答正文`")
		}
		g.notify(r, strings.Join(lines, "\n"), &m)
		return "已发送当前问题的回答入口。", true, nil
	case "supplement":
		text, err := g.quickSupplement(ctx, r, a, p)
		return text, true, err
	case "sessions":
		g.task(func() {
			if !g.quickBound(g.ctx, a, p) {
				return
			}
			m.Text = "/sessions " + p.Query
			if p.Cursor != "" {
				m.Text = "/sessions --cursor " + p.Cursor
			}
			if err := g.sessionsReply(g.ctx, r, m); err != nil {
				g.audit(r.Key, "session_page_failed", core.Args{"error": core.Redact(err.Error(), g.secrets)})
			}
		})
		return "已请求会话列表。", true, nil
	case "resume":
		id, err := g.store.ResolveSessionContext(ctx, r.Key, p.TargetSession)
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		if err != nil || p.TargetSession == "" || id != p.TargetSession || id == p.Session {
			return "所选历史会话不存在或不属于当前聊天。", true, nil
		}
		claimed, err := g.claimQuick(ctx, a, p)
		if err != nil || !claimed {
			return "会话恢复已提交或卡片已失效。", true, err
		}
		g.task(func() {
			unlock := g.inputLocks.lock(r.Key)
			defer unlock()
			if !g.quickBound(g.ctx, a, p) {
				return
			}
			ctx, cancel := context.WithTimeout(g.ctx, 15*time.Second)
			defer cancel()
			m.Text = "/resume " + p.TargetSession
			if err := g.command(ctx, r, m); err != nil {
				g.audit(r.Key, "quick_resume_failed", core.Args{"error": core.Redact(err.Error(), g.secrets)})
			}
		})
		return "已请求停止当前运行并选择历史会话；下一条消息才恢复模型。", true, nil
	case "stop":
		target, err := g.callbackTarget(ctx, r)
		if err != nil {
			return "", true, err
		}
		if p.Turn == "" || target == nil || target.UUID != p.Turn || target.SessionID != p.Session {
			return "本轮已经结束；旧按钮不会停止后续任务。", true, nil
		}
		claimed, err := g.claimQuick(ctx, a, p)
		if err != nil || !claimed {
			return "停止请求已提交或卡片已失效。", true, err
		}
		g.task(func() { g.quickStop(r, a, p) })
		return "已请求停止这次前台运行。", true, nil
	case "retry":
		o, err := g.outputContext(ctx, p.Output)
		allowed := err == nil && p.Output != "" && o.Room == r.Key && o.Session == p.Session && g.outputAllowedContext(ctx, o, r)
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		if !allowed {
			return "交付记录不存在或已失效。", true, nil
		}
		if !contains([]string{"pending", "uncertain", "blocked"}, o.State) {
			return "输出已送达或正在发送，无需重复提交。", true, nil
		}
		if p.Confirm && !g.retryConfirmed(a, p) {
			return "重试可能重复：请在 30 秒内再次选择「重试交付」确认。", true, nil
		}
		claimed, err := g.claimQuick(ctx, a, p)
		if err != nil || !claimed {
			return "补发已提交；后续操作请查看 /outputs。", true, err
		}
		g.task(func() {
			if g.quickBound(g.ctx, a, p) {
				_, _ = g.deliverOutput(g.ctx, p.Output, r, true)
			}
		})
		return "已请求补发保存的输出；结果未知时可能重复。", true, nil
	}
	return "无效快捷操作。", true, nil
}

func (g *Gateway) quickStop(r core.Room, a core.CardAction, p quickControl) {
	unlock := g.inputLocks.lock(r.Key)
	defer unlock()
	if !g.quickBound(g.ctx, a, p) {
		return
	}
	s := g.getSlot(r.Key)
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(g.ctx, 10*time.Second)
	defer cancel()
	s.events.Lock()
	s.mu.Lock()
	eligible := s.live && s.busy && s.session.ID == p.Session && s.anchor == p.Turn && s.compacting == ""
	s.mu.Unlock()
	if !eligible {
		s.events.Unlock()
		return
	}
	// Keep the event lock across the durable pause and invalidation: a result
	// must not advance to a later turn after the stale check. As with /stop,
	// save intent before the first cancellation, including the fallback marker
	// when SQLite cannot record it. stopRoomGeneration can safely save it again.
	pauseErr := g.persistStopPause(ctx, r.Key, p.Session)
	if pauseErr != nil {
		g.audit(r.Key, "stop_pause_persistence_failed", core.Args{"session": p.Session, "error": pauseErr.Error()})
		if ctx.Err() != nil {
			s.events.Unlock()
			g.notify(r, "停止尚未确认，请检查 /status 和服务诊断。", nil)
			return
		}
	}
	g.blockAfterFailedStop(r.Key)
	s.mu.Lock()
	s.live = false
	s.cancel()
	s.mu.Unlock()
	s.events.Unlock()
	err := g.stopRoomGeneration(ctx, r, s)
	if err != nil {
		text := "停止尚未确认，请检查 /status 和服务诊断。"
		if errors.Is(err, errStopState) {
			text = stopStateNotice
		}
		g.notify(r, text, nil)
		return
	}
	g.notify(r, "已停止本聊天运行，保留原生上下文和会话 ID。", nil)
}

func (g *Gateway) quickSupplement(ctx context.Context, r core.Room, a core.CardAction, p quickControl) (string, error) {
	text := strings.TrimSpace(stringArg(a.FormValue, "quick_supplement"))
	if text == "" || utf8.RuneCountInString(text) > min(1000, g.config.Limits.TextChars) {
		return "请填写补充正文（最多 1000 字）；更长内容请使用 /btw。", nil
	}
	unlock, err := g.inputLocks.lockContext(ctx, r.Key)
	if err != nil {
		return "请稍后重新提交。", err
	}
	defer unlock()
	if !g.quickBound(ctx, a, p) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "卡片已更新，请重新填写最新卡片。", nil
	}
	s, err := g.callbackSlot(ctx, r.Key)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "本轮已经结束，补充未提交。", nil
	}
	// The event lock is held while a result is persisted; wait for it only
	// within the callback deadline.
	if !lockWithin(ctx, &s.events) {
		return "请稍后重新提交。", ctx.Err()
	}
	defer s.events.Unlock()
	if !core.HarnessCapabilitiesFor(s.session.Harness).MidTurnSteer {
		return "此后端暂不支持运行中补充。", nil
	}
	target, err := g.callbackTarget(ctx, r)
	if err != nil {
		return "", err
	}
	if p.Turn == "" || target == nil || target.UUID != p.Turn || target.SessionID != p.Session {
		return "本轮已经结束，补充未提交；如需新任务请发送普通消息。", nil
	}
	id := "card:" + core.Hash(jsonText([]string{a.MessageID, p.Revision, a.UserID, text}))
	seen, err := g.store.SeenContext(ctx, r.Key, id)
	if err != nil {
		return "", err
	}
	if seen {
		return "这段补充已接收，无需重复提交。", nil
	}
	now := time.Now().UnixMilli()
	m := core.Message{ID: id, InteractionMessageID: a.MessageID, ChatID: r.ChatID, ChatType: "group", SenderID: a.UserID, Text: text, Time: now, Mentioned: true, Resources: []core.Resource{}}
	if r.DMUser != "" {
		m.ChatType = "p2p"
	}
	d := core.Delivery{UUID: core.NewID(), RoomKey: r.Key, SessionID: p.Session, Message: m, SupplementTo: p.Turn}
	if err := ctx.Err(); err != nil {
		// Feishu has already reported a timeout to the user; do not commit.
		return "请稍后重新提交。", err
	}
	if err := g.queueInput(ctx, d, now); err != nil {
		if errors.Is(err, errInboxFull) {
			return "本聊天待交付输入已达上限，请查看 /status。", nil
		}
		return "", err
	}
	g.kick(r)
	return "补充已保存，等待交给本轮原生输入流。", nil
}

// Callback validation waits on the same mutexes as ordinary input, but does
// not outlive the platform deadline while another input waits for storage.
func (g *Gateway) beginCallback(ctx context.Context) bool {
	if !lockWithin(ctx, &g.mu) {
		return false
	}
	defer g.mu.Unlock()
	if g.closing {
		return false
	}
	g.wg.Add(1)
	return true
}

func (g *Gateway) callbackSlot(ctx context.Context, room string) (*slot, error) {
	if !lockWithin(ctx, &g.mu) {
		return nil, ctx.Err()
	}
	defer g.mu.Unlock()
	return g.slots[room], nil
}

func (g *Gateway) callbackTarget(ctx context.Context, r core.Room) (*core.Delivery, error) {
	s, err := g.callbackSlot(ctx, r.Key)
	if err != nil || s == nil {
		return nil, err
	}
	if !lockWithin(ctx, &s.mu) {
		return nil, ctx.Err()
	}
	defer s.mu.Unlock()
	d, ok := s.deliveries[s.anchor]
	if !s.live || !s.busy || s.compacting != "" || s.anchor == "" || !ok || d.Command != nil {
		return nil, nil
	}
	return &d, nil
}
