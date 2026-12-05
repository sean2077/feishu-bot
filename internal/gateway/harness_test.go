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
	if f.status("second") != "queued" || f.status("supplement") != "cancelled" || f.status("compact") != "cancelled" || f.status("attached") != "cancelled" {
		t.Fatal("unsupported inputs or concurrent send", f.status("second"), f.status("supplement"), f.status("compact"), f.status("attached"))
	}
	f.finish(w, one, "first result")
	two := f.delivery(w)
	if two.Message.ID != "second" || two.SessionID != one.SessionID {
		t.Fatalf("second turn lost its origin or session: %+v", two)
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
