package gateway

import (
	"os"
	"strings"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestHarnessCommandsPreserveSessionAndNativeIdentity(t *testing.T) {
	available, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(c *core.Config) {
		c.Projects[0].AllowedHarnesses = []string{"claude", "codex", "agy"}
		c.Runtime.CodexExecutable = available
		c.Runtime.AgyExecutable = available
	})
	room := f.room()
	f.send(f.message("start", "work", "member"))
	w := f.worker()
	_ = f.delivery(w)
	first, err := f.s.Session(room.Key)
	if err != nil || first.Harness != "claude" || first.CCID == "" {
		t.Fatal(first, err)
	}
	f.send(f.message("denied", "/new codex", "member"))
	f.send(f.message("unknown", "/new typo", "owner"))
	f.send(f.message("unavailable", "/new agy", "owner"))
	preserved, err := f.s.Session(room.Key)
	if err != nil || preserved.ID != first.ID || w.stops.Load() != 0 {
		t.Fatal("failed selection interrupted the active task", preserved, err)
	}
	f.send(f.message("change", "/new codex", "owner"))
	second, err := f.s.Session(room.Key)
	if err != nil || second.Harness != "codex" || second.ID == first.ID || second.CCID != "" {
		t.Fatal(second, err)
	}
	view, err := f.g.statusView(room)
	if err != nil || view["harness"] != "codex" || view["profile"] != nil {
		t.Fatal(view, err)
	}
	f.send(f.message("restore", "/resume "+first.ID, "owner"))
	again, err := f.s.Session(room.Key)
	if err != nil || again.Harness != "claude" || again.CCID != first.CCID {
		t.Fatal(again, err)
	}
}

func TestHarnessProjectDefaultQueuesNextTurnAndRejectsUnsupportedInputs(t *testing.T) {
	f := newFixture(t, func(c *core.Config) { c.Projects[0].DefaultHarness = "agy" })
	f.send(f.message("first", "task one", "member"))
	w := f.worker()
	one := f.delivery(w)
	saved, err := f.s.Session(f.room().Key)
	if err != nil || saved.Harness != "agy" {
		t.Fatal(saved, err)
	}
	f.send(f.message("second", "task two", "second"))
	f.send(f.message("supplement", "/btw more", "owner"))
	f.send(f.message("compact", "/compact", "owner"))
	file := f.message("attached", "inspect this", "owner")
	file.Resources = []core.Resource{{Key: "managed-file", Kind: "file"}}
	f.send(file)
	if f.status("second") != "queued" || f.status("supplement") != "cancelled" || f.status("compact") != "queued" || f.status("attached") != "queued" {
		t.Fatal("unexpected agy admission statuses", f.status("second"), f.status("supplement"), f.status("compact"), f.status("attached"))
	}
	f.finish(w, one, "first result")
	two := f.delivery(w)
	if two.Message.ID != "second" || two.SessionID != one.SessionID {
		t.Fatalf("second turn lost its origin or session: %+v", two)
	}
	f.finish(w, two, "second result")
	three := f.delivery(w)
	if three.Command == nil || three.Command.Name != "compact" {
		t.Fatalf("compact command not delivered to agy: %+v", three)
	}
	f.finish(w, three, "compacted")
	four := f.delivery(w)
	if four.Message.ID != "attached" || len(four.Attachments) != 1 {
		t.Fatalf("attachment not delivered to agy: %+v", four)
	}
	page, err := f.g.sessionPage(f.room(), "")
	if err != nil || !strings.Contains(sessionPageText(page, true), "agy") {
		t.Fatal(page, err)
	}
}

func TestDisabledHarnessPausesDispatchAndKeepsOriginalInput(t *testing.T) {
	f := newFixture(t, nil)
	room := f.room()
	old, err := f.s.NewHarnessSession(room.Key, "codex")
	if err != nil {
		t.Fatal(err)
	}
	f.send(f.message("saved", "continue work", "owner"))
	eventually(t, func() bool {
		view, err := f.g.statusView(room)
		return err == nil && view["phase"] == "harness_disabled"
	})
	if f.status("saved") != "queued" || f.starts.Load() != 0 {
		t.Fatal("disabled harness executed or discarded the input")
	}
	f.g.kick(room)
	f.send(f.message("replace", "/new", "owner"))
	f.send(f.message("work", "new task", "owner"))
	w := f.worker()
	d := f.delivery(w)
	if d.Message.ID != "work" || d.SessionID == old.ID {
		t.Fatal("explicit new did not release the old harness block", d)
	}
}

func TestAdoptedExternalProfileFromLegacyClaudeDoesNotFenceInput(t *testing.T) {
	f := newFixture(t, func(c *core.Config) { c.Projects[0].DefaultHarness = "agy" })
	room := f.room()
	session, err := f.s.NewHarnessSession(room.Key, "agy")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.RequestProfile(room.Key, session.ID, "removed-before-upgrade"); err != nil {
		t.Fatal(err)
	}
	f.send(f.message("recover", "continue the agy discussion", "owner"))
	w := f.worker()
	d := f.delivery(w)
	if d.SessionID != session.ID || d.Message.ID != "recover" {
		t.Fatal(d)
	}
	view, err := f.g.statusView(room)
	if err != nil || view["requestedProfile"] != nil {
		t.Fatal(view, err)
	}
}

func TestCodexSupportsSteerCompactAttachmentsAndActiveModelDisplay(t *testing.T) {
	f := newFixture(t, func(c *core.Config) { c.Projects[0].DefaultHarness = "codex" })
	f.send(f.message("m1", "start codex", "owner"))
	w := f.worker()
	first := f.delivery(w)
	saved, err := f.s.Session(f.room().Key)
	if err != nil || saved.CCID == "" {
		t.Fatal(saved, err)
	}
	// Report active model on ready for the same native session identity.
	w.emit(core.WorkerEvent{Type: "ready", CCID: saved.CCID, Model: "gpt-5.4"})
	// Mid-turn /btw supplement is admitted and delivered to Codex while first turn runs.
	f.send(f.message("m2", "/btw add detail", "owner"))
	steer := f.delivery(w)
	if steer.SupplementTo != first.UUID || steer.Message.Text != "add detail" {
		t.Fatalf("codex mid-turn supplement = %+v", steer)
	}
	w.emit(core.WorkerEvent{Type: "accepted", UUID: steer.UUID})
	w.emit(core.WorkerEvent{Type: "consumed", UUID: steer.UUID})
	w.emit(core.WorkerEvent{Type: "result", UUID: first.UUID, UUIDs: []string{first.UUID, steer.UUID}, ReplyToUUID: first.UUID, Source: "foreground", Success: true, Text: "done both", ResultID: first.UUID})
	zero := 0
	w.emit(core.WorkerEvent{Type: "activity", State: "idle", Background: &zero})
	eventually(t, func() bool { return f.tr.receiptDone("m1") })
	// Compact and attachment messages are admitted on Codex.
	f.send(f.message("m3", "/compact", "owner"))
	cmp := f.delivery(w)
	if cmp.Command == nil || cmp.Command.Name != "compact" {
		t.Fatalf("codex compact = %+v", cmp)
	}
	f.finish(w, cmp, "compacted")
	att := f.message("m4", "see image", "owner")
	att.Resources = []core.Resource{{Key: "img-key", Kind: "image", Name: "pic.png"}}
	f.send(att)
	dAtt := f.delivery(w)
	if len(dAtt.Attachments) != 1 {
		t.Fatalf("codex attachment = %+v", dAtt)
	}
	f.finish(w, dAtt, "saw image")
	// Active model reported by ready is retained on the slot before manual /model.
	s := f.g.getSlot(f.room().Key)
	s.mu.Lock()
	gotActive := s.activeModel
	s.mu.Unlock()
	if gotActive != "gpt-5.4" {
		t.Fatalf("activeModel = %q, want gpt-5.4", gotActive)
	}
}
