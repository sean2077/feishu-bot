package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

// Native model IDs belong to one CLI account and session. A read never
// starts a worker; a selection is applied only to a confirmed idle worker.
func (g *Gateway) nativeModelCommand(r core.Room, actor, harness, arg string) (string, error) {
	selecting := arg != "" && arg != "--json"
	if selecting && !canManage(r, actor) {
		return "切换本聊天使用的模型需要会话管理权限。", nil
	}
	if selecting && !core.ValidModelIdentifier(arg) {
		return "请用 /model 查看可选模型，再输入列表中的完整模型 ID。", nil
	}

	ctx, cancel := context.WithTimeout(g.ctx, 8*time.Second)
	defer cancel()
	unlock, err := g.dispatchLocks.lockContext(ctx, r.Key)
	if err != nil {
		return "会话正在处理输入，请稍后重试。", nil
	}
	defer unlock()
	saved, found, err := g.store.CurrentSession(r.Key)
	if err != nil {
		return "", err
	}
	s := g.getSlot(r.Key)
	inactive := func() (string, error) {
		if arg == "--json" {
			return jsonPretty(core.Args{"harness": harness, "source": "native", "ready": false, "saved": nullString(saved.HarnessModel), "current": nil, "models": []string{}}), nil
		}
		text := harness + " 的原生进程尚未就绪。请先发送一条普通消息，等回复完成后用 /model 获取当前账户的模型列表。"
		if saved.HarnessModel != "" {
			text += "\n本会话已保存的模型：" + saved.HarnessModel
		}
		return text, nil
	}
	if !found || s == nil {
		return inactive()
	}
	// Exclude another dispatch or idle reclamation while the CLI and the
	// durable preference change. Never take the global worker-pool lock.
	s.events.Lock()
	s.mu.Lock()
	selector, supported := s.worker.(core.NativeModelSelector)
	worker := s.worker
	ready := s.live && s.ctx.Err() == nil && !s.stopUnconfirmed && s.session.ID == saved.ID && s.session.Harness == harness && supported
	busy := s.busy || s.pinned || s.background != 0 || s.activeRequests != 0 || len(s.deliveries) != 0
	if ready {
		s.activeRequests++
	}
	s.mu.Unlock()
	s.events.Unlock()
	if ready {
		defer func() {
			s.mu.Lock()
			s.activeRequests--
			s.mu.Unlock()
			g.kickWaiting()
		}()
	}
	if !ready {
		return inactive()
	}
	if selecting {
		pending, err := g.store.CountPending(r.Key)
		if err != nil {
			return "", err
		}
		if busy || pending != 0 || g.approvalCount(saved.ID) != 0 {
			return "本会话仍有任务、排队输入或审批。请等本轮结束后再切换模型。", nil
		}
	}
	options, err := selector.NativeModels(ctx)
	if err != nil {
		if arg == "--json" {
			return jsonPretty(core.Args{"harness": harness, "source": "native", "ready": true, "saved": nullString(saved.HarnessModel), "current": nil, "models": nil, "error": "native_models_unavailable"}), nil
		}
		return "当前无法读取 " + harness + " 的原生模型列表，请稍后重试。", nil
	}
	if !selecting {
		if arg == "--json" {
			return jsonPretty(core.Args{"harness": harness, "source": "native", "ready": true, "saved": nullString(saved.HarnessModel), "current": nullString(options.Current), "models": options.IDs}), nil
		}
		current := options.Current
		if current == "" {
			current = "原生 CLI 尚未报告"
		}
		return fmt.Sprintf("**%s 会话模型**\n当前：%s\n可选：%s\n空闲时使用 /model 完整模型ID 切换。", harness, current, strings.Join(options.IDs, "、")), nil
	}
	if !contains(options.IDs, arg) {
		return "该原生会话没有提供这个模型。请用 /model 查看实际可选 ID。", nil
	}
	if arg == options.Current {
		err = g.store.SetHarnessModel(r.Key, saved.ID, harness, arg)
		if err == nil {
			s.mu.Lock()
			s.session.HarnessModel = arg
			s.activeModel = arg
			s.mu.Unlock()
		}
		if err != nil {
			return "当前模型已在使用，但保存失败。请检查服务存储后重试。", nil
		}
		return "当前会话已选择 " + arg + "，恢复时将继续使用。", nil
	}
	// Pin the observed previous model before the first change. If the native
	// operation commits but the reply or database write is lost, a restarted
	// worker must restore this known ID, even if the CLI persisted the change.
	if saved.HarnessModel == "" {
		if !core.ValidModelIdentifier(options.Current) {
			return "原生 CLI 尚未报告当前模型，暂时无法可靠恢复选项。请先完成一轮对话后重试。", nil
		}
		if err := g.store.SetHarnessModel(r.Key, saved.ID, harness, options.Current); err != nil {
			return "无法保存原模型，切换未执行。请检查服务存储后重试。", nil
		}
	}
	if err = selector.SelectNativeModel(ctx, arg); err == nil {
		err = g.store.SetHarnessModel(r.Key, saved.ID, harness, arg)
	}
	if err == nil {
		s.mu.Lock()
		s.session.HarnessModel = arg
		s.activeModel = arg
		s.mu.Unlock()
		return "已切换至 " + arg + "。下一轮和重启后的原会话都将使用这个模型。", nil
	}
	s.mu.Lock()
	setWorkerStopReason(worker, "profile_switch")
	s.live = false
	s.cancel()
	s.mu.Unlock()
	stopCtx, stopCancel := context.WithTimeout(g.ctx, 10*time.Second)
	defer stopCancel()
	if stopErr := stopWorkerReason(stopCtx, worker, "profile_switch"); stopErr != nil {
		s.mu.Lock()
		s.stopUnconfirmed = true
		s.mu.Unlock()
		g.audit(r.Key, "native_model_stop_unconfirmed", core.Args{"session": saved.ID})
		return "切换未确认，原生进程退出也尚未确认。请检查服务诊断后恢复会话。", nil
	}
	if clearErr := g.clearUnsentLaunch(s); clearErr != nil {
		g.retryExitedRelease(s)
		return "", errors.Join(err, clearErr)
	}
	g.removeSlot(s)
	g.audit(r.Key, "native_model_switch_failed", core.Args{"session": saved.ID, "harness": harness})
	return "切换未确认，已停止这次原生进程。下一条消息将按照先前保存的模型恢复原会话。", nil
}
