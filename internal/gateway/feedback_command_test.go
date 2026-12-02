package gateway

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestQuotedFeedbackSharesOneVoteWithButtons(t *testing.T) {
	x := newFeedbackFixture(t, true, 100)
	message := x.f.message("quoted-vote", "/feedback 无用", "member")
	message.ReplyTo = "feedback-card"
	x.f.send(message)
	x.f.send(message)
	if got := x.click(t, "member", "feedback_useful"); !strings.Contains(got, "已反馈过：无用") {
		t.Fatalf("button vote after command: %q", got)
	}
	value, user, question, answer, _, count := x.feedback(t)
	if count != 1 || value != "useless" || user != "member" || question != "question text" || answer != "answer text" {
		t.Fatalf("recorded feedback: count=%d value=%q user=%q question=%q answer=%q", count, value, user, question, answer)
	}
	if x.f.starts.Load() != 0 {
		t.Fatal("feedback command dispatched to native worker")
	}
}

func TestQuotedFeedbackAfterButtonWindowUsesSingleMessageBudget(t *testing.T) {
	x := newFeedbackFixture(t, true, 1)
	// Twenty days after final delivery the buttons are retired. The retained
	// answer and its original author attribution are still available.
	if _, err := x.f.g.feedbackForMessage(context.Background(), "feedback-card"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.f.s.DB.Exec("UPDATE feedback_cards SET expires=? WHERE message='feedback-card'", time.Now().Add(10*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := x.f.s.DB.Exec("UPDATE sessions SET state='archived' WHERE id=?", x.session); err != nil {
		t.Fatal(err)
	}
	if _, err := x.f.s.DB.Exec("INSERT INTO feedback_retirements(message,state,updated,retry_after) VALUES('feedback-card','confirmed',?,0)", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	m := x.f.message("older-quote", "/feedback 有用", "member")
	m.ReplyTo = "feedback-card"
	x.f.send(m)
	value, _, _, _, _, count := x.feedback(t)
	if count != 1 || value != "useful" {
		t.Fatalf("older answer single-budget vote: count=%d value=%q", count, value)
	}
}

func TestQuotedFeedbackAfterRetentionWindow(t *testing.T) {
	x := newFeedbackFixture(t, true, 100)
	if _, err := x.f.g.feedbackForMessage(context.Background(), "feedback-card"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.f.s.DB.Exec("UPDATE feedback_cards SET expires=0 WHERE message='feedback-card'"); err != nil {
		t.Fatal(err)
	}
	m := x.f.message("expired-quote", "/feedback 无用", "member")
	m.ReplyTo = "feedback-card"
	x.f.send(m)
	if _, _, _, _, _, count := x.feedback(t); count != 0 {
		t.Fatalf("recorded %d votes past the retention window", count)
	}
}

func TestQuotedFeedbackRequiresHumanMentionAndExactSourceMessage(t *testing.T) {
	x := newFeedbackFixture(t, true, 100)
	for _, tc := range []struct {
		id, chat, quote, argument string
		mentioned, bot            bool
	}{
		{"free-text", "group", "", "有用 feedback-card", true, false},
		{"thread-only", "group", "", "有用", true, false},
		{"bad-argument", "group", "feedback-card", "无用 abc", true, false},
		{"other-chat", "other", "feedback-card", "有用", true, false},
		{"unmentioned", "group", "feedback-card", "有用", false, false},
		{"bot", "group", "feedback-card", "有用", true, true},
	} {
		m := x.f.message(tc.id, "/feedback "+tc.argument, "member")
		m.ChatID, m.ReplyTo, m.RootID = tc.chat, tc.quote, "feedback-card"
		m.Mentioned, m.SenderIsBot = tc.mentioned, tc.bot
		x.f.send(m)
	}
	if _, _, _, _, _, count := x.feedback(t); count != 0 {
		t.Fatalf("recorded %d votes without an authorized explicit reply", count)
	}
	if x.f.starts.Load() != 0 {
		t.Fatal("a rejected vote dispatched to native worker")
	}
}
