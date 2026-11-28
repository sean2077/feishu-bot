package gateway

import (
	"context"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

// An adopted topic is the terminal session on another surface: unless the user
// explicitly selects a gateway model profile, its launch inherits the terminal's
// Claude Code configuration instead of the deployment model.
func TestAdoptedTopicResumesWithNativeTerminalConfig(t *testing.T) {
	f, work, native := adoptFixtureWith(t, func(c *core.Config) {
		c.Model.Model = "gateway-model"
	})
	result := f.g.Attach(context.Background(), attachRequest(native, work))
	if !result.OK {
		t.Fatalf("attach: %+v", result)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("attach warnings = %v", result.Warnings)
	}
	record, _, _ := f.s.AdoptedTopicByNative(native)
	room, ok := f.g.roomFromKey(record.Room)
	if !ok {
		t.Fatal("adopted room did not resolve")
	}
	project, _ := f.g.config.Project(room.ProjectID)
	if model, source := f.g.roomModelSelection(room, project, record.Session, ""); model != "test-model" || source != "transcript" {
		t.Fatalf("selection = %q %q", model, source)
	}

	view, err := f.g.statusView(room)
	if err != nil {
		t.Fatal(err)
	}
	adoption := argsOf(view["adoption"])
	if stringArg(adoption, "model") != "test-model" || stringArg(adoption, "modelSource") != "transcript" {
		t.Fatalf("adopted status model: %+v", adoption)
	}

	if err := f.s.SetAdoptionLaunch(native, "/home/user/.claude/deepseek.json", "max", "terminal-model"); err != nil {
		t.Fatal(err)
	}
	slot, err := f.g.reserve(room)
	if err != nil || slot == nil {
		t.Fatalf("reserve: %+v %v", slot, err)
	}
	if !slot.session.NativeModel {
		t.Fatal("adopted session did not inherit the native model configuration")
	}
	if slot.session.NativeSettings != "/home/user/.claude/deepseek.json" || slot.session.NativeEffort != "max" || slot.session.NativeModelArg != "terminal-model" {
		t.Fatalf("reserved native launch = %q %q %q", slot.session.NativeSettings, slot.session.NativeEffort, slot.session.NativeModelArg)
	}
	slot.cancel()
	f.g.mu.Lock()
	delete(f.g.slots, room.Key)
	f.g.mu.Unlock()

	// An explicit gateway profile wins; the session then uses the deployment
	// model like any other room.
	applyTestProfile(t, f, room.Key, record.Session, "default")
	if _, ok := f.g.adoptedTranscriptModel(room, record.Session, "default"); ok {
		t.Fatal("explicit profile still used the transcript model")
	}
	if model, source := f.g.roomModelSelection(room, project, record.Session, "default"); model != "gateway-model" || source == "transcript" {
		t.Fatalf("explicit profile selection = %q %q", model, source)
	}
	slot, err = f.g.reserve(room)
	if err != nil || slot == nil {
		t.Fatalf("reserve after profile: %+v %v", slot, err)
	}
	if slot.session.NativeModel {
		t.Fatal("explicit profile kept the native model configuration")
	}
	slot.cancel()
	f.g.mu.Lock()
	delete(f.g.slots, room.Key)
	f.g.mu.Unlock()

	// `/new` rotates the native session, so it must not inherit the terminal.
	if _, err = f.s.NewSession(room.Key); err != nil {
		t.Fatal(err)
	}
	current, found, err := f.s.CurrentSession(room.Key)
	if err != nil || !found || current.ID == record.Session {
		t.Fatalf("new session: %+v %v %v", current, found, err)
	}
	if _, ok := f.g.adoptedTranscriptModel(room, current.ID, ""); ok {
		t.Fatal("new session inherited the terminal model")
	}
}
