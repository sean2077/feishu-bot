package gateway

import (
	"errors"
	"fmt"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/native"
)

var errHarnessDisabled = errors.New("原会话后端未在本项目启用")

func (g *Gateway) defaultHarness(r core.Room) string {
	p, _ := g.config.Project(r.ProjectID)
	return p.EffectiveDefaultHarness()
}

// Management reads must not create a session just to discover its capabilities.
func (g *Gateway) roomHarness(r core.Room) (string, error) {
	s, exists, err := g.store.CurrentSession(r.Key)
	if err != nil || exists {
		return s.Harness, err
	}
	return g.defaultHarness(r), nil
}

func harnessInputIssue(h string, m core.Message, cmd string) string {
	caps := core.HarnessCapabilitiesFor(h)
	switch {
	case (cmd == "/btw" || cmd == "/ps") && !caps.MidTurnSteer:
		return h + " 暂不支持运行中补充。普通消息会在当前轮结束后按顺序处理。"
	case cmd == "/compact" && !caps.ManualCompact:
		return h + " 尚未接入手动上下文压缩。"
	case len(m.Resources) != 0 && !caps.Attachments:
		return h + " 当前仅接收文本。含附件的这条消息未提交，请发送完整的文本请求。"
	case otherBot(m) && !caps.OtherBots:
		return h + " 当前仅接收获准用户的消息。"
	default:
		return ""
	}
}

func (g *Gateway) checkHarness(r core.Room, harness string, checkExecutable bool) error {
	p, _ := g.config.Project(r.ProjectID)
	if !p.AllowsHarness(harness) {
		return fmt.Errorf("%w (%s)", errHarnessDisabled, harness)
	}
	if checkExecutable {
		if core.HarnessCapabilitiesFor(harness).NativeModelCatalog {
			return native.CheckHarnessProtocol(g.ctx, g.config, harness)
		}
		_, err := native.HarnessExecutable(g.config, harness)
		return err
	}
	return nil
}
