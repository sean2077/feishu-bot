package gateway

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

const (
	feedbackLifetime     = 30 * 24 * time.Hour // Retained answer available for a quoted vote.
	platformCardLifetime = 14 * 24 * time.Hour
	buttonLifetime       = platformCardLifetime - time.Hour // Leave a window to update the original card.
	feedbackButtonClosed = "此卡按钮反馈已结束。可引用原回答发送 /feedback 有用 或 /feedback 无用。"
)

type feedbackCard struct {
	message, room, session, output string
	yes, no, question, answer      string
	expires                        int64
}

var errFeedbackPending = errors.New("answer delivery is not yet settled")

// Only use the action name from an incoming token to route the callback.
// Ownership, output, direction of the vote and validity come exclusively from
// the saved server-issued button pair for the exact Feishu message.
func feedbackPayload(token string) (quickControl, bool) {
	var p quickControl
	data, _, ok := strings.Cut(token, ".")
	if !ok || len(token) > 4096 {
		return p, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(data)
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return p, false
	}
	return p, p.Action == "feedback_useful" || p.Action == "feedback_useless"
}

func topElement(card core.Args, id string) core.Args {
	elements, _ := argsOf(card["body"])["elements"].([]any)
	for _, e := range elements {
		if item := argsOf(e); stringArg(item, "element_id") == id {
			return item
		}
	}
	return nil
}

// Both the action value and its position are checked in a stored, acknowledged
// card. Never use a message ID, room or output supplied inside a callback here.
func feedbackPair(card core.Args) (fc feedbackCard, ok bool) {
	if !replyCardDone(card) {
		return fc, false
	}
	columns, _ := topElement(card, "gateway_quick_fb")["columns"].([]any)
	if len(columns) != 2 {
		return fc, false
	}
	for i, col := range columns {
		buttons, _ := argsOf(col)["elements"].([]any)
		if len(buttons) != 1 {
			return fc, false
		}
		b := argsOf(buttons[0])
		behaviors, _ := b["behaviors"].([]any)
		if len(behaviors) != 1 {
			return fc, false
		}
		token := stringArg(argsOf(argsOf(behaviors[0])["value"]), "quick_control")
		p, ok := feedbackPayload(token)
		if !ok || p.Output == "" || p.Session == "" || p.Room == "" {
			return fc, false
		}
		if i == 0 {
			if p.Action != "feedback_useful" || stringArg(b, "element_id") != "gateway_quick_fb_yes" {
				return fc, false
			}
			fc.room, fc.session, fc.output, fc.yes = p.Room, p.Session, p.Output, token
		} else {
			if p.Action != "feedback_useless" || stringArg(b, "element_id") != "gateway_quick_fb_no" || p.Room != fc.room || p.Session != fc.session || p.Output != fc.output {
				return fc, false
			}
			fc.no = token
		}
	}
	fc.answer = stringArg(topElement(card, "reply_answer"), "content")
	return fc, true
}

func (g *Gateway) saveFeedbackCard(ctx context.Context, f feedbackCard) error {
	_, err := g.store.DB.ExecContext(ctx, `INSERT INTO feedback_cards(message,room,session,output,yes_token,no_token,question,answer,expires) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(message) DO NOTHING`,
		f.message, f.room, f.session, f.output, f.yes, f.no, cut(core.Redact(f.question, g.secrets), 4000), cut(core.Redact(f.answer, g.secrets), 2000), f.expires)
	return err
}

func (g *Gateway) rememberDeliveredFeedback(ctx context.Context, message string, card core.Args, o outgoing) {
	f, ok := feedbackPair(card)
	if !ok || f.room != o.Room || f.session != o.Session || f.output != o.ID || message == "" {
		return
	}
	f.message, f.question = message, g.feedbackQuestion(ctx, o.Room, o.Origins)
	if o.Text != "" {
		f.answer = o.Text
	}
	sentAt, err := g.feedbackSentAt(ctx, message)
	if err != nil {
		g.audit(o.Room, "feedback_binding_failed", core.Args{"output": o.ID})
		return
	}
	f.expires = sentAt + feedbackLifetime.Milliseconds()
	if err := g.saveFeedbackCard(ctx, f); err != nil {
		g.audit(o.Room, "feedback_binding_failed", core.Args{"output": o.ID})
	}
}

// first_attempt is from the acknowledged Feishu message send, including when
// the same streaming card was updated much later. Older transports can only
// supply the timestamp of the locally acknowledged output mapping.
func (g *Gateway) feedbackSentAt(ctx context.Context, message string) (int64, error) {
	var journal bool
	if err := g.store.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='feishu_deliveries')").Scan(&journal); err != nil {
		return 0, err
	}
	var at int64
	if journal {
		err := g.store.DB.QueryRowContext(ctx, "SELECT first_attempt FROM feishu_deliveries WHERE message=? AND step='message' AND state='confirmed' AND first_attempt>0 ORDER BY first_attempt LIMIT 1", message).Scan(&at)
		if !errors.Is(err, sql.ErrNoRows) {
			return at, err
		}
	}
	err := g.store.DB.QueryRowContext(ctx, "SELECT at FROM outputs WHERE id=?", message).Scan(&at)
	return at, err
}

func (f feedbackCard) buttonDeadline() int64 {
	return f.expires - (feedbackLifetime - buttonLifetime).Milliseconds()
}
func (f feedbackCard) platformDeadline() int64 {
	return f.expires - (feedbackLifetime - platformCardLifetime).Milliseconds()
}

func (g *Gateway) savedFeedbackCard(ctx context.Context, message string) (f feedbackCard, err error) {
	f.message = message
	err = g.store.DB.QueryRowContext(ctx, `SELECT room,session,output,yes_token,no_token,question,answer,expires FROM feedback_cards WHERE message=?`, message).Scan(&f.room, &f.session, &f.output, &f.yes, &f.no, &f.question, &f.answer, &f.expires)
	return
}

// Old gateways kept the acknowledged card and delivered message mapping for
// 30 days, but the full outbox only for seven. The final delivery audit
// supplies independent confirmation when the outbox has already been pruned.
func (g *Gateway) recoverFeedbackCard(ctx context.Context, message string) (feedbackCard, error) {
	var snapshot, room, session string
	err := g.store.DB.QueryRowContext(ctx, `SELECT c.snapshot,c.room,o.session FROM feishu_cards c JOIN outputs o ON o.id=c.message AND o.room=c.room WHERE c.message=?`, message).Scan(&snapshot, &room, &session)
	if err != nil {
		return feedbackCard{}, err
	}
	var card core.Args
	if json.Unmarshal([]byte(snapshot), &card) != nil {
		return feedbackCard{}, sql.ErrNoRows
	}
	f, ok := feedbackPair(card)
	if !ok || f.room != room || f.session != session {
		return feedbackCard{}, sql.ErrNoRows
	}
	f.message = message
	var receipt int64
	o, err := g.outputContext(ctx, f.output)
	switch {
	case err == nil:
		if o.Room != room || o.Session != session || o.Target != message || o.Kind != "reply" || !o.Success {
			return f, sql.ErrNoRows
		}
		if o.State != "done" {
			if o.State == "cancelled" || o.State == "acknowledged" {
				return f, sql.ErrNoRows
			}
			return f, errFeedbackPending
		}
		f.question = g.feedbackQuestion(ctx, room, o.Origins)
		if o.Text != "" {
			f.answer = o.Text
		}

	case errors.Is(err, sql.ErrNoRows):
		err = g.store.DB.QueryRowContext(ctx, `SELECT at FROM audit WHERE room=? AND event='turn_delivery' AND json_extract(detail,'$.output')=? AND json_extract(detail,'$.session')=? AND json_extract(detail,'$.outboxState')='done' ORDER BY seq DESC LIMIT 1`, room, f.output, session).Scan(&receipt)
	default:
		return f, err
	}
	if err != nil {
		return f, err
	}
	sentAt, err := g.feedbackSentAt(ctx, message)
	if err != nil {
		return f, err
	}
	f.expires = sentAt + feedbackLifetime.Milliseconds()
	if time.Now().UnixMilli() >= f.expires {
		return f, sql.ErrNoRows
	}
	if f.question == "" {
		err = g.store.DB.QueryRowContext(ctx, `SELECT question FROM feedback WHERE room=? AND session=? AND output=? AND question!='' ORDER BY at LIMIT 1`, room, session, f.output).Scan(&f.question)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return f, err
		}
	}
	if err = g.saveFeedbackCard(ctx, f); err != nil {
		return f, err
	}
	g.audit(room, "feedback_binding_recovered", core.Args{"message": message, "output": f.output})
	return g.savedFeedbackCard(ctx, message)
}

func (g *Gateway) feedbackForMessage(ctx context.Context, message string) (feedbackCard, error) {
	f, err := g.savedFeedbackCard(ctx, message)
	if errors.Is(err, sql.ErrNoRows) {
		return g.recoverFeedbackCard(ctx, message)
	}
	return f, err
}

func (g *Gateway) feedbackAction(ctx context.Context, a core.CardAction, token string) (string, error) {
	var owner string
	var retiring bool
	err := g.store.DB.QueryRowContext(ctx, `SELECT room,EXISTS(SELECT 1 FROM feedback_retirements WHERE message=?) FROM (SELECT room FROM feedback_cards WHERE message=? UNION ALL SELECT room FROM feishu_cards WHERE message=? LIMIT 1)`, a.MessageID, a.MessageID, a.MessageID).Scan(&owner, &retiring)
	if errors.Is(err, sql.ErrNoRows) {
		return "此回答的反馈已结束。", nil
	}
	if err != nil {
		return "", err
	}
	room, ok := g.roomFromKey(owner)
	if !ok || room.ChatID != a.ChatID || !AuthorizedAuthor(room, a.UserID) {
		return "", nil
	}
	if retiring {
		return feedbackButtonClosed, nil
	}
	f, err := g.feedbackForMessage(ctx, a.MessageID)
	if errors.Is(err, errFeedbackPending) {
		return "回答卡正在完成交付，请稍后再试。", nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "此回答的反馈已结束。", nil
	}
	if err != nil {
		return "", err
	}
	var value string
	switch token {
	case f.yes:
		value = "useful"
	case f.no:
		value = "useless"
	default:
		return "此回答的反馈按钮已更新。", nil
	}
	return g.acceptFeedback(ctx, room, f, a, value, true)
}

func (g *Gateway) recordQuotedFeedback(ctx context.Context, r core.Room, message, actor, value string) (string, error) {
	if !AuthorizedAuthor(r, actor) {
		return "", nil
	}
	var inRoom bool
	err := g.store.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feedback_cards WHERE message=? AND room=? UNION ALL SELECT 1 FROM feishu_cards WHERE message=? AND room=?)`, message, r.Key, message, r.Key).Scan(&inRoom)
	if err != nil {
		return "", err
	}
	if !inRoom {
		return "请引用本话题 30 天内已交付的机器人回答。", nil
	}
	f, err := g.feedbackForMessage(ctx, message)
	if errors.Is(err, sql.ErrNoRows) {
		return "请引用本话题 30 天内已交付的机器人回答。", nil
	}
	if errors.Is(err, errFeedbackPending) {
		return "回答卡正在完成交付，请稍后再试。", nil
	}
	if err != nil {
		return "", err
	}
	return g.acceptFeedback(ctx, r, f, core.CardAction{MessageID: message, ChatID: r.ChatID, UserID: actor}, value, false)
}

func (g *Gateway) acceptFeedback(ctx context.Context, r core.Room, f feedbackCard, a core.CardAction, value string, button bool) (string, error) {
	room, ok := g.roomFromKey(f.room)
	if !ok || room.Key != r.Key || room.ChatID != a.ChatID || f.message != a.MessageID || !AuthorizedAuthor(room, a.UserID) {
		return "", nil
	}
	if (value != "useful" && value != "useless") || !g.feedbackEnabled(room) || f.expires <= time.Now().UnixMilli() {
		return "此回答的反馈已结束。", nil
	}
	if button && f.buttonDeadline() <= time.Now().UnixMilli() {
		return feedbackButtonClosed, nil
	}
	if button && !g.quickRate(ctx, room, a.UserID) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "操作过于频繁，请稍后再试。", nil
	}
	return g.recordFeedback(ctx, room, f, a, value, button)
}

// Sweep confirmed CardKit answers in small pages. The in-process cursor is
// protected by feedbackSweepMu. Clicks can recover eligible old cards before
// the scanner reaches them; backfill only reads the provider's local receipts.
func (g *Gateway) reconcileFeedbackCards(ctx context.Context, now int64) {
	updater, ok := g.transport.(core.CardElementUpdater)
	if !ok || !g.feedbackSweepMu.TryLock() {
		return
	}
	defer g.feedbackSweepMu.Unlock()
	// Even an unresolved provider write cannot make a past-window card
	// editable. Preserve the original attempt in audit and release retention.
	_, err := g.store.DB.ExecContext(ctx, `UPDATE feedback_retirements SET state='platform_expired',updated=? WHERE message IN (SELECT message FROM feedback_retirements WHERE platform_until>0 AND platform_until<=? AND state IN ('retry','uncertain','rejected') LIMIT 32)`, now, now)
	if err != nil {
		return
	}
	rows, err := g.store.DB.QueryContext(ctx, `SELECT c.message,c.room FROM feishu_cards c LEFT JOIN feedback_retirements e ON e.message=c.message WHERE c.message>? AND (e.state IS NULL OR (e.state='retry' AND e.retry_after<=?)) AND instr(c.snapshot,'"gateway_quick_fb_yes"')>0 ORDER BY c.message LIMIT 32`, g.feedbackCursor, now)
	if err != nil {
		return
	}
	type item struct{ message, room string }
	var batch []item
	for rows.Next() {
		var v item
		if err = rows.Scan(&v.message, &v.room); err != nil {
			break
		}
		batch = append(batch, v)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return
	}
	if len(batch) == 0 {
		g.feedbackCursor = ""
		return
	}
	writes := 0
	for _, v := range batch {
		if ctx.Err() != nil {
			return
		}
		g.feedbackCursor = v.message
		r, allowed := g.roomFromKey(v.room)
		if !allowed {
			continue
		} // Revocation also removes permission to edit the card.
		f, err := g.feedbackForMessage(ctx, v.message)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err == nil && g.feedbackEnabled(r) && now < f.buttonDeadline() {
			continue
		}
		until := f.platformDeadline()
		if err != nil {
			sentAt, clockErr := g.feedbackSentAt(ctx, v.message)
			if clockErr != nil && !errors.Is(clockErr, sql.ErrNoRows) {
				continue
			}
			if clockErr != nil {
				until = 0
			} else {
				until = sentAt + platformCardLifetime.Milliseconds()
			}
		}
		if until > 0 && now >= until {
			_, err = g.store.DB.ExecContext(ctx, `INSERT INTO feedback_retirements(message,state,updated,retry_after) VALUES(?,'platform_expired',?,0) ON CONFLICT(message) DO UPDATE SET state='platform_expired',updated=excluded.updated WHERE state='retry'`, v.message, now)
			if err == nil {
				g.audit(v.room, "feedback_expiry_refresh", core.Args{"message": v.message, "state": "platform_expired"})
			}
			continue
		}
		g.retireFeedback(ctx, updater, v.room, v.message, now, until)
		writes++
		if writes >= 4 {
			break
		}
	}
}

func (g *Gateway) retireFeedback(ctx context.Context, updater core.CardElementUpdater, room, message string, now, until int64) {
	unlock := g.feedbackLocks.lock(message)
	defer unlock()
	// Claim before the provider write. If the process exits in this interval,
	// 'sending' preserves the unknown outcome and prevents implicit replay.
	pending, err := g.store.DB.ExecContext(ctx, `INSERT INTO feedback_retirements(message,state,updated,retry_after,platform_until) VALUES(?,'sending',?,0,?)
	ON CONFLICT(message) DO UPDATE SET state='sending',updated=excluded.updated WHERE state='retry' AND retry_after<=excluded.updated`, message, now, until)
	if err != nil {
		return
	}
	n, err := pending.RowsAffected()
	if err != nil || n != 1 {
		return
	}
	err = updater.UpdateElements(ctx, message, []core.CardElementUpdate{{ElementID: "gateway_quick_fb", Element: core.Args{"tag": "markdown", "element_id": "gateway_quick_fb", "content": feedbackButtonClosed}}})
	state := "confirmed"
	retryAfter := int64(0)
	detail := core.Args{"message": message}
	if err != nil {
		detail["error"] = core.Redact(err.Error(), g.secrets)
		var failure core.DeliveryFailure
		switch {
		case !errors.As(err, &failure) || failure.DeliveryUncertain():
			state = "uncertain"
		case failure.DeliveryRetryable():
			state = "retry"
			retryAfter = time.Now().Add(max(time.Minute, failure.DeliveryRetryAfter())).UnixMilli()
		default:
			state = "rejected"
		}
	}
	// Persist even when the provider consumed the callback's entire budget.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if _, e := g.store.DB.ExecContext(saveCtx, "UPDATE feedback_retirements SET state=?,updated=?,retry_after=? WHERE message=?", state, time.Now().UnixMilli(), retryAfter, message); e != nil {
		state = "sending"
	}
	detail["state"] = state
	g.audit(room, "feedback_expiry_refresh", detail)
}
