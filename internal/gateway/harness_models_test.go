package gateway

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

type modelTestWorker struct {
	*fakeWorker
	model   string
	changes int
	fail    bool
}

func (w *modelTestWorker) NativeModels(context.Context) (core.NativeModelOptions, error) {
	return core.NativeModelOptions{Current: w.model, IDs: []string{"native-one", "native-two"}}, nil
}
func (w *modelTestWorker) SelectNativeModel(_ context.Context, id string) error {
	w.changes++
	w.model = id
	if w.fail {
		return errors.New("native reply lost after model changed")
	}
	return nil
}
func modelFixture(t *testing.T, h string) (*fixture, chan *modelTestWorker) {
	t.Helper()
	f := newFixture(t, func(c *core.Config) { c.Projects[0].DefaultHarness = h })
	created := make(chan *modelTestWorker, 4)
	start := f.g.factory
	f.g.factory = func(ctx context.Context, r core.Room, s core.Session, ws core.Workspace, emit func(core.WorkerEvent)) (core.Worker, error) {
		worker, err := start(ctx, r, s, ws, emit)
		if err != nil {
			return nil, err
		}
		model := s.HarnessModel
		if model == "" {
			model = "native-one"
		}
		w := &modelTestWorker{fakeWorker: worker.(*fakeWorker), model: model}
		created <- w
		return w, nil
	}
	return f, created
}

func TestNativeModelCommandUsesCurrentAccountAndIdleManager(t *testing.T) {
	for _, h := range []string{"agy", "codex"} {
		t.Run(h, func(t *testing.T) {
			f, created := modelFixture(t, h)
			f.send(f.message("cold", "/model --json", "member"))
			eventually(t, func() bool { return noticeContains(f, `"ready": false`) })
			if f.starts.Load() != 0 {
				t.Fatal("cold read started worker or did not report unavailable")
			}
			f.send(f.message("turn", "work", "member"))
			w := f.worker()
			d := f.delivery(w)
			model := <-created
			f.send(f.message("during", "/model native-two", "owner"))
			eventually(t, func() bool { return noticeContains(f, "请等本轮结束") })
			if w.stops.Load() != 0 || model.changes != 0 {
				t.Fatal("busy selection changed running task")
			}
			f.finish(w, d, "done")
			eventually(t, func() bool { return f.tr.receiptDone("turn") })
			f.send(f.message("list", "/model --json", "member"))
			eventually(t, func() bool { return noticeContains(f, `"current": "native-one"`) && noticeContains(f, `"native-two"`) })
			f.send(f.message("nonmanager", "/model native-two", "member"))
			f.send(f.message("foreign", "/model claude-profile", "owner"))
			eventually(t, func() bool {
				return noticeContains(f, "需要会话管理权限") && noticeContains(f, "没有提供这个模型")
			})
			if model.changes != 0 {
				t.Fatal("authorization or model ID boundary missing")
			}
			f.send(f.message("select", "/model native-two", "owner"))
			saved, err := f.s.Session(f.room().Key)
			if err != nil || saved.ID != d.SessionID || saved.HarnessModel != "native-two" || model.changes != 1 || model.model != "native-two" || w.stops.Load() != 0 {
				t.Fatal("selection lost identity, persistence, or worker", saved, err, model.changes)
			}
			view, err := f.g.statusView(f.room())
			if err != nil || view["harnessModel"] != "native-two" {
				t.Fatal(view, err)
			}
			page, err := f.g.sessionPage(f.room(), "")
			if err != nil || !strings.Contains(sessionPageText(page, true), "native-two") {
				t.Fatal(page, err)
			}
			f.send(f.message("pin", "/model native-two", "owner"))
			if model.changes != 1 {
				t.Fatal("re-selecting current model sent a needless change")
			}
			// Regression: tool activity during a turn must not permanently pin
			// background != 0 or block /model and idle reclamation afterward.
			f.send(f.message("toolturn", "run a tool", "member"))
			d2 := f.delivery(w)
			w.emit(core.WorkerEvent{Type: "activity", Phase: "tool_start", Tool: "commandExecution", ToolUseID: "t1"})
			w.emit(core.WorkerEvent{Type: "activity", Phase: "tool_end", Tool: "commandExecution", ToolUseID: "t1"})
			zero := 0
			w.emit(core.WorkerEvent{Type: "activity", State: "idle", Background: &zero})
			f.finish(w, d2, "tool done")
			eventually(t, func() bool { return f.tr.receiptDone("toolturn") })
			if s := f.g.getSlot(f.room().Key); s == nil || !f.g.reclaimable(s) {
				t.Fatal("worker remained non-reclaimable after tool turn finished")
			}
			f.send(f.message("aftertool", "/model native-one", "owner"))
			if model.changes != 2 || model.model != "native-one" {
				t.Fatalf("model switch after tool turn failed: changes=%d model=%s", model.changes, model.model)
			}
		})
	}
}

func TestNativeModelFailureRestoresSameSessionAndPriorModel(t *testing.T) {
	for _, stage := range []string{"CLI acknowledgment lost", "database write failed"} {
		t.Run(stage, func(t *testing.T) {
			f, created := modelFixture(t, "agy")
			f.send(f.message("first", "hello", "member"))
			w := f.worker()
			first := f.delivery(w)
			model := <-created
			f.finish(w, first, "done")
			eventually(t, func() bool { return f.tr.receiptDone("first") })
			before, err := f.s.Session(f.room().Key)
			if err != nil || before.CCID == "" {
				t.Fatal(before, err)
			}
			if stage == "CLI acknowledgment lost" {
				model.fail = true
			} else if _, err := f.s.DB.Exec(`CREATE TRIGGER fail_new_native_model BEFORE UPDATE OF harness_model ON sessions WHEN NEW.harness_model='native-two' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
				t.Fatal(err)
			}
			f.send(f.message("change", "/model native-two", "owner"))
			eventually(t, func() bool { return noticeContains(f, "已停止这次原生进程") })
			if w.stops.Load() != 1 || model.model != "native-two" {
				t.Fatal("uncertain model was allowed to process another input")
			}
			f.send(f.message("again", "continue", "owner"))
			next := f.worker()
			d := f.delivery(next)
			newModel := <-created
			after, err := f.s.Session(f.room().Key)
			if err != nil || after.ID != before.ID || after.CCID != before.CCID || after.HarnessModel != "native-one" || newModel.model != "native-one" || d.Message.ID != "again" {
				t.Fatal("same native session did not restart with previous known model", after, d, err, newModel.model)
			}
		})
	}
}
