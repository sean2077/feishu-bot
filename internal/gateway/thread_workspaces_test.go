package gateway

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestTopicWorkspaceBindingReachesWorkerWithoutChangingRoomIdentity(t *testing.T) {
	bound := t.TempDir()
	f := newFixture(t, func(c *core.Config) {
		c.Groups[0].SessionScope = core.SessionScopeThread
		c.Groups[0].ThreadWorkspaces = map[string]string{"om_bound": bound}
	})
	workspaces := make(chan core.Workspace, 2)
	factory := f.g.factory
	f.g.factory = func(ctx context.Context, r core.Room, s core.Session, w core.Workspace, emit func(core.WorkerEvent)) (core.Worker, error) {
		workspaces <- w
		return factory(ctx, r, s, w, emit)
	}
	f.send(f.message("om_bound", "edit feature", "member"))
	w1 := f.worker()
	d1 := f.delivery(w1)
	first := <-workspaces
	f.send(f.message("om_shared", "read shared notes", "second"))
	w2 := f.worker()
	d2 := f.delivery(w2)
	second := <-workspaces
	want, err := filepath.EvalSymlinks(bound)
	if err != nil {
		t.Fatal(err)
	}
	if first.Work != want || second.Work != filepath.Join(first.Root, "workspace") || first.Home != second.Home || first.Inbound == second.Inbound {
		t.Fatalf("wrong directories at native launch: bound=%+v shared=%+v", first, second)
	}
	if d1.RoomKey != f.topic("om_bound").Key || d2.RoomKey != f.topic("om_shared").Key || d1.SessionID == d2.SessionID {
		t.Fatal("workspace binding changed topic routing or merged sessions")
	}
	var savedWork string
	if err := f.s.DB.QueryRow("SELECT work FROM session_launch_identity WHERE session=?", d1.SessionID).Scan(&savedWork); err != nil || savedWork != first.Work {
		t.Fatal("bound directory not persisted in the launch identity", savedWork, err)
	}
	view, err := f.g.statusView(f.topic("om_bound"))
	if err != nil || view["threadRoot"] != "om_bound" || view["workspaceBinding"] != bound {
		t.Fatal("status does not identify the configured topic binding", view, err)
	}
}

func TestTopicWorkspaceRebindingRequiresNewSessionAfterRestart(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "recorded identity"
		if legacy {
			name = "legacy native session without identity"
		}
		t.Run(name, func(t *testing.T) {
			f := topicFixture(t)
			f.send(f.message("om_root", "start shared work", "member"))
			w := f.worker()
			d := f.delivery(w)
			f.finish(w, d, "done")
			eventually(t, func() bool { return f.status("om_root") == "done" })
			before := f.openSession(d.RoomKey)
			if before.CCID == "" {
				t.Fatal("native session was not saved")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := f.g.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if legacy {
				if _, err := f.s.DB.Exec("DELETE FROM session_launch_identity WHERE session=?", before.ID); err != nil {
					t.Fatal(err)
				}
			}
			bound := t.TempDir()
			f.c.Groups[0].ThreadWorkspaces = map[string]string{"om_root": bound}
			factory := f.g.factory
			f.g = New(f.c, f.s, f.tr, factory, nil)
			f.send(inTopic(f.message("om_rebound", "continue in new directory", "member"), "om_root", "omt_root"))
			eventually(t, func() bool { return launchWaitCards(f) == 1 })
			if f.starts.Load() != 1 {
				t.Fatal("existing native session launched in a different directory")
			}
			after := f.openSession(d.RoomKey)
			if after.ID != before.ID || after.CCID != before.CCID {
				t.Fatal("refused rebinding rotated the native session")
			}
			if legacy {
				pending, err := f.s.Pending(d.RoomKey)
				if err != nil || len(pending) != 1 {
					t.Fatalf("unexpected pending inputs: %d, %v", len(pending), err)
				}
				if _, err := f.g.cancelInput(ctx, f.topic("om_root"), pending[0].UUID, "member"); err != nil {
					t.Fatal(err)
				}
				if f.status("om_rebound") != "cancelled" {
					t.Fatal("owner could not cancel the only blocked input")
				}
				f.send(inTopic(f.message("om_after_cancel", "try again", "member"), "om_root", "omt_root"))
				eventually(t, func() bool { return launchWaitCards(f) == 2 })
			}
			f.send(inTopic(f.message("om_new", "/new", "owner"), "om_root", "omt_root"))
			f.send(inTopic(f.message("om_fresh", "start explicitly", "member"), "om_root", "omt_root"))
			freshWorker := f.worker()
			fresh := f.delivery(freshWorker)
			if fresh.SessionID == before.ID || fresh.RoomKey != before.RoomKey {
				t.Fatal("explicit /new did not keep the topic and replace only its session")
			}
			var savedWork string
			want, _ := filepath.EvalSymlinks(bound)
			if err := f.s.DB.QueryRow("SELECT work FROM session_launch_identity WHERE session=?", fresh.SessionID).Scan(&savedWork); err != nil || savedWork != want {
				t.Fatal("explicit new session did not use the bound workspace", savedWork, err)
			}
		})
	}
}

func launchWaitCards(f *fixture) int {
	f.tr.mu.Lock()
	defer f.tr.mu.Unlock()
	count := 0
	for _, card := range f.tr.cards {
		if strings.Contains(jsonText(card.card), "会话等待恢复") {
			count++
		}
	}
	return count
}

func TestLaunchIdentityWaitResumesOriginalInputAfterRestoringConfig(t *testing.T) {
	f := topicFixture(t)
	r := f.topic("om_root")
	restart := func(c core.Config) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := f.g.Close(ctx); err != nil {
			t.Fatal(err)
		}
		f.g = New(c, f.s, f.tr, f.g.factory, nil)
		if err := f.g.Recover(ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.send(f.message("om_root", "establish session", "member"))
	worker := f.worker()
	first := f.delivery(worker)
	f.finish(worker, first, "done")
	eventually(t, func() bool { return f.status("om_root") == "done" })
	saved := f.openSession(r.Key)

	changed := f.c
	changed.Groups = append([]core.Group(nil), f.c.Groups...)
	changed.Groups[0].ThreadWorkspaces = map[string]string{"om_root": t.TempDir()}
	restart(changed)
	f.send(inTopic(f.message("pending", "follow-up", "member"), "om_root", "omt_root"))
	waitPaused := func() {
		t.Helper()
		eventually(t, func() bool {
			view, err := f.g.statusView(r)
			return err == nil && view["phase"] == "launch_identity" && launchWaitCards(f) == 1
		})
	}
	waitPaused()
	text, err := f.g.inputsView(context.Background(), r, "member", true)
	if err != nil || !strings.Contains(text, phases["launch_identity"]) {
		t.Fatalf("missing pending input reason: %s, %v", text, err)
	}
	failed := func() int {
		t.Helper()
		var n int
		if err := f.s.DB.QueryRow("SELECT count(*) FROM audit WHERE room=? AND event='dispatch_failed' AND json_extract(detail,'$.reason')='launch_identity'", r.Key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	eventually(t, func() bool { return failed() == 1 })
	f.send(inTopic(f.message("select-model", "/model default", "owner"), "om_root", "omt_root"))
	for i := 0; i < 3; i++ {
		f.g.Sweep(context.Background(), time.Now().UnixMilli())
	}
	if failed() != 1 || f.status("pending") != "queued" {
		t.Fatal("periodic maintenance or model selection retried a permanent launch failure")
	}
	restart(changed)
	waitPaused()
	eventually(t, func() bool { return failed() == 2 })
	if f.starts.Load() != 1 || f.status("pending") != "queued" {
		t.Fatal("unchanged restart launched or discarded the pending input")
	}
	restart(f.c)
	resumed := f.worker()
	d := f.delivery(resumed)
	if d.SessionID != saved.ID || f.openSession(r.Key).CCID != saved.CCID || d.Message.ID != "pending" || d.Message.Text != "follow-up" {
		t.Fatalf("recovery lost the original delivery or native context: %+v", d)
	}
	f.finish(resumed, d, "done")
	eventually(t, func() bool { return f.status("pending") == "done" })
	if launchWaitCards(f) != 1 || f.starts.Load() != 2 {
		t.Fatal("recovery produced a duplicate notice or worker")
	}
}

func TestTemporaryWorkspaceFailureRetriesWithoutRepeatedNotices(t *testing.T) {
	bound := filepath.Join(t.TempDir(), "temporarily-missing")
	f := newFixture(t, func(c *core.Config) {
		c.Groups[0].SessionScope = core.SessionScopeThread
		c.Groups[0].ThreadWorkspaces = map[string]string{"om_root": bound}
	})
	r := f.topic("om_root")
	f.send(f.message("om_root", "request", "member"))
	failed := func() int {
		t.Helper()
		var n int
		if err := f.s.DB.QueryRow("SELECT count(*) FROM audit WHERE room=? AND event='dispatch_failed'", r.Key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	eventually(t, func() bool { return failed() >= 1 && noticeContains(f, "启动或交付失败") })
	for i := 0; i < 3; i++ {
		before := failed()
		f.g.kickWaiting()
		eventually(t, func() bool { return failed() > before })
	}
	if err := os.Mkdir(bound, 0700); err != nil {
		t.Fatal(err)
	}
	f.g.kickWaiting()
	worker := f.worker()
	d := f.delivery(worker)
	if d.Message.ID != "om_root" {
		t.Fatal("wrong input after workspace recovery", d.Message.ID)
	}
	f.finish(worker, d, "done")
	eventually(t, func() bool { return f.status("om_root") == "done" })
	f.tr.mu.Lock()
	defer f.tr.mu.Unlock()
	n := 0
	for _, notice := range f.tr.notices {
		if strings.Contains(notice, "启动或交付失败") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("got %d failure notices for the same input", n)
	}
}
