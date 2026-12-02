package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

func (g *Gateway) feedbackEnabled(r core.Room) bool {
	p, ok := g.config.Project(r.ProjectID)
	return ok && p.Feedback.Enabled
}

// feedbackControls are appended only to the final, delivered reply card. The
// tokens are bound to the original feedback message until expiry. CardKit limits
// element_id to 20 characters; longer IDs are truncated server-side and
// collide, which the API reports as code 300301 (duplicate element_id).
func (g *Gateway) feedbackControls(r core.Room, session, output, revision string) []any {
	if session == "" || output == "" || !g.feedbackEnabled(r) {
		return nil
	}
	counts, _ := g.feedbackCounts(context.Background(), output)
	columns := []any{
		core.Args{"tag": "column", "width": "auto", "elements": []any{g.feedbackButton(r, session, output, revision, "feedback_useful", "gateway_quick_fb_yes", feedbackLabel("有用", counts["useful"]))}},
		core.Args{"tag": "column", "width": "auto", "elements": []any{g.feedbackButton(r, session, output, revision, "feedback_useless", "gateway_quick_fb_no", feedbackLabel("无用", counts["useless"]))}},
	}
	return []any{
		core.Args{"tag": "hr", "element_id": "gateway_quick_fb_div"},
		core.Args{"tag": "column_set", "element_id": "gateway_quick_fb", "flex_mode": "none", "horizontal_spacing": "medium", "columns": columns},
	}
}

func (g *Gateway) feedbackButton(r core.Room, session, output, revision, action, elementID, label string) core.Args {
	p := quickControl{Room: r.Key, Session: session, Output: output, Revision: revision, Action: action}
	return feedbackTokenButton(g.signQuick(p), elementID, label)
}

func feedbackTokenButton(token, elementID, label string) core.Args {
	b := button(label, nil, "default")
	delete(b, "value")
	b["element_id"] = elementID
	b["behaviors"] = []any{core.Args{"type": "callback", "value": core.Args{"quick_control": token}}}
	return b
}

func feedbackLabel(base string, count int) string {
	if count > 0 {
		return fmt.Sprintf("%s · %d", base, count)
	}
	return base
}

func (g *Gateway) feedbackCounts(ctx context.Context, output string) (map[string]int, error) {
	counts := map[string]int{}
	rows, err := g.store.DB.QueryContext(ctx, "SELECT value,count(*) FROM feedback WHERE output=? GROUP BY value", output)
	if err != nil {
		return counts, err
	}
	defer rows.Close()
	for rows.Next() {
		var value string
		var count int
		if err = rows.Scan(&value, &count); err != nil {
			return counts, err
		}
		counts[value] = count
	}
	return counts, rows.Err()
}

// refreshFeedbackCounts updates only the two button elements. A gateway-side
// keyed lock serializes refreshes per card and reads the counts immediately
// before sending, so concurrent clicks converge on the latest values even when
// an earlier refresh finishes later.
func (g *Gateway) refreshFeedbackCounts(ctx context.Context, r core.Room, f feedbackCard, messageID string) {
	updater, ok := g.transport.(core.CardElementUpdater)
	if !ok {
		g.audit(r.Key, "feedback_count_refresh_skipped", core.Args{"output": f.output, "message": messageID, "reason": "unsupported_transport"})
		return
	}
	unlock := g.feedbackLocks.lock(messageID)
	defer unlock()
	var retiring bool
	if f.buttonDeadline() <= time.Now().UnixMilli() || g.store.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM feedback_retirements WHERE message=?)", messageID).Scan(&retiring) != nil || retiring {
		return
	}
	counts, err := g.feedbackCounts(ctx, f.output)
	if err != nil {
		g.audit(r.Key, "feedback_count_refresh_failed", core.Args{"output": f.output, "message": messageID, "error": core.Redact(err.Error(), g.secrets)})
		return
	}
	updates := []core.CardElementUpdate{
		{ElementID: "gateway_quick_fb_yes", Element: feedbackTokenButton(f.yes, "gateway_quick_fb_yes", feedbackLabel("有用", counts["useful"]))},
		{ElementID: "gateway_quick_fb_no", Element: feedbackTokenButton(f.no, "gateway_quick_fb_no", feedbackLabel("无用", counts["useless"]))},
	}
	if err = updater.UpdateElements(ctx, messageID, updates); err != nil {
		if errors.Is(err, core.ErrCardNotEntity) {
			g.audit(r.Key, "feedback_count_refresh_skipped", core.Args{"output": f.output, "message": messageID, "reason": "not_cardkit"})
			return
		}
		g.audit(r.Key, "feedback_count_refresh_failed", core.Args{"output": f.output, "message": messageID, "error": core.Redact(err.Error(), g.secrets)})
	}
}

// replyCardDone matches the visibly completed status row only. Intermediate,
// failed, cancelled and file-pending cards keep their other status text. The
// expected content comes from cards.go so a wording change cannot silently
// drop the feedback controls.
func replyCardDone(card core.Args) bool {
	elements, _ := argsOf(card["body"])["elements"].([]any)
	for i, value := range elements {
		element := argsOf(value)
		if stringArg(element, "element_id") != "reply_status" && !(i == 0 && legacyReplyStatusRow(element)) {
			continue
		}
		columns, _ := element["columns"].([]any)
		if len(columns) != 2 {
			continue
		}
		right, _ := argsOf(columns[1])["elements"].([]any)
		if len(right) != 1 {
			continue
		}
		content := stringArg(argsOf(argsOf(right[0])["text"]), "content")
		return content == replyStatusContent(replyDoneText) || content == legacyReplyStatusContent(replyDoneText)
	}
	return false
}

func (g *Gateway) recordFeedback(ctx context.Context, r core.Room, f feedbackCard, a core.CardAction, value string, button bool) (string, error) {
	var native sql.NullString
	_ = g.store.DB.QueryRowContext(ctx, "SELECT cc FROM sessions WHERE id=?", f.session).Scan(&native)
	result, err := g.store.DB.ExecContext(ctx, `INSERT INTO feedback(id,room,project,session,native_session,output,message,user,value,question,answer_summary,at)
SELECT ?,?,?,?,?,?,?,?,?,?,?,? FROM feedback_cards fc WHERE fc.message=? AND fc.expires>unixepoch('subsec')*1000 AND (?=0 OR (fc.expires-?>unixepoch('subsec')*1000 AND NOT EXISTS(SELECT 1 FROM feedback_retirements r WHERE r.message=fc.message)))
ON CONFLICT(output,user) DO NOTHING`,
		core.NewID(), r.Key, r.ProjectID, f.session, nullString(native.String), f.output, a.MessageID, a.UserID, value, f.question, f.answer, time.Now().UnixMilli(), f.message, button, (feedbackLifetime - buttonLifetime).Milliseconds())
	if err != nil {
		g.audit(r.Key, "feedback_store_failed", core.Args{"output": f.output, "error": core.Redact(err.Error(), g.secrets)})
		return "反馈记录失败，请稍后再试。", nil
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		g.audit(r.Key, "feedback_store_failed", core.Args{"output": f.output, "error": core.Redact(err.Error(), g.secrets)})
		return "反馈记录失败，请稍后再试。", nil
	}
	if inserted == 0 {
		var existing string
		_ = g.store.DB.QueryRowContext(ctx, "SELECT value FROM feedback WHERE output=? AND user=?", f.output, a.UserID).Scan(&existing)
		label := "已反馈过"
		if existing == "useful" {
			label = "有用"
		} else if existing == "useless" {
			label = "无用"
		}
		if existing == "" {
			if button {
				return feedbackButtonClosed, nil
			}
			return "此回答的反馈已结束。", nil
		}
		return "你已反馈过：" + label + "（每人只能反馈一次）", nil
	}
	g.audit(r.Key, "feedback_recorded", core.Args{"session": f.session, "output": f.output, "value": value})
	g.task(func() { g.refreshFeedbackCounts(g.ctx, r, f, a.MessageID) })
	if value == "useful" {
		return "已记录：有用", nil
	}
	return "已记录：无用", nil
}

// feedbackQuestion reads the triggering inbox body if it has not been cleared
// by retention. Missing or cleaned origins leave the question empty.
func (g *Gateway) feedbackQuestion(ctx context.Context, room string, origins []core.Origin) string {
	for _, origin := range origins {
		var raw string
		if err := g.store.DB.QueryRowContext(ctx, "SELECT message FROM inbox WHERE room=? AND id=?", room, origin.ID).Scan(&raw); err != nil {
			continue
		}
		var message core.Message
		if json.Unmarshal([]byte(raw), &message) == nil && strings.TrimSpace(message.Text) != "" {
			return message.Text
		}
	}
	return ""
}
