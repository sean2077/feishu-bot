package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestHarnessProfileIdentityAcrossIsolatedAndInheritedRooms(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "missing-claude"))
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	c := core.Config{DataDir: t.TempDir()}
	room := core.Room{Key: "room"}
	unique := map[string]bool{}
	for _, h := range []string{"claude", "codex", "agy"} {
		w, err := Prepare(c, room, core.Session{Harness: h}, core.Project{})
		if err != nil || unique[w.Home] || !core.Inside(w.Home, w.ConfigDir) {
			t.Fatal(h, w, err)
		}
		unique[w.Home] = true
	}
	for h, dir := range map[string]string{"codex": os.Getenv("CODEX_HOME"), "agy": filepath.Join(home, ".gemini", "antigravity-cli")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		w, err := Prepare(c, room, core.Session{Harness: h}, core.Project{NativeConfig: "inherit"})
		physicalDir, _ := filepath.EvalSymlinks(dir)
		if err != nil || w.ConfigDir != physicalDir || w.ConfigDirOverride != (h == "codex") {
			t.Fatal(h, w, err)
		}
	}
	// Verify ANTIGRAVITY_APP_DATA_DIR override is respected consistently by NativeProfile.
	customAgy := filepath.Join(home, "custom-agy-data")
	if err := os.MkdirAll(customAgy, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", customAgy)
	w, err := Prepare(c, room, core.Session{Harness: "agy"}, core.Project{NativeConfig: "inherit"})
	physicalAgy, _ := filepath.EvalSymlinks(customAgy)
	if err != nil || w.ConfigDir != physicalAgy || !w.ConfigDirOverride {
		t.Fatalf("agy override = %+v %v", w, err)
	}
}
