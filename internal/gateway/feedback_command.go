package gateway

import (
	"context"

	"github.com/sean2077/feishu-bot/internal/core"
)

func (g *Gateway) quotedFeedbackCommand(ctx context.Context, room core.Room, m core.Message, argument string) error {
	if m.SenderIsBot || m.SenderIsSelf || m.InteractionMessageID != "" ||
		!AuthorizedAuthor(room, m.SenderID) || (room.DMUser == "" && !m.Mentioned) {
		return nil
	}
	const usage = "请引用原回答卡，再发送 /feedback 有用 或 /feedback 无用；在群内请明确 @ 我。"
	text := usage
	var value string
	switch argument {
	case "有用":
		value = "useful"
	case "无用":
		value = "useless"
	}
	if value != "" && m.ReplyTo != "" {
		// ReplyTo is the parent reported by Feishu. Ordinary topic membership
		// and IDs written in the message do not identify a vote target.
		result, err := g.recordQuotedFeedback(ctx, room, m.ReplyTo, m.SenderID, value)
		if err != nil {
			return err
		}
		text = result
	}
	// A redelivery after a crash can safely reach the vote again: card and
	// command share the unique (output,user) key. Mark this input only after
	// processing so a failed write is never acknowledged as a completed vote.
	if _, err := g.store.Insert(room.Key, m, "done"); err != nil {
		return err
	}
	if text != "" {
		g.notify(room, text, &m)
	}
	return nil
}
