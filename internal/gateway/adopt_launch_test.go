package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeLaunchState(t *testing.T, configDir, pane string, record map[string]any) {
	t.Helper()
	dir := filepath.Join(configDir, "state", "wezterm-tabs", "sessions", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pane+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptLaunchReadsTerminalSettingsEffortAndModel(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".claude")
	settings := filepath.Join(configDir, "deepseek.json")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"env":{"ANTHROPIC_MODEL":"terminal-model"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeLaunchState(t, configDir, "0", map[string]any{
		"session_id": "native", "settings_path": settings, "effort": "max", "model": "terminal-model", "started_us": 10,
	})
	writeLaunchState(t, configDir, "1", map[string]any{
		"session_id": "native", "settings_path": "", "effort": "low", "model": "", "started_us": 20,
	})
	got := adoptLaunchFor(configDir, home, "native")
	// The newest launch wins: the session was restarted without a settings file.
	if got.SettingsPath != "" || got.Effort != "low" || got.Model != "" {
		t.Fatalf("newest launch = %+v", got)
	}

	// Removing the newer record leaves the settings-based launch.
	if err := os.Remove(filepath.Join(configDir, "state", "wezterm-tabs", "sessions", "fixture", "1.json")); err != nil {
		t.Fatal(err)
	}
	got = adoptLaunchFor(configDir, home, "native")
	// The stored path is the physical one; on Windows a temporary directory
	// may be reported as an 8.3 short name that EvalSymlinks expands.
	want, err := filepath.EvalSymlinks(settings)
	if err != nil {
		t.Fatal(err)
	}
	if got.SettingsPath != want || got.Effort != "max" || got.Model != "terminal-model" {
		t.Fatalf("settings-based launch = %+v", got)
	}

	if empty := adoptLaunchFor(configDir, home, "unknown"); empty != (adoptLaunchIdentity{}) {
		t.Fatalf("unknown session = %+v", empty)
	}
}

func TestAdoptLaunchRejectsPathsOutsideTheUserConfiguration(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".claude")
	outside := filepath.Join(t.TempDir(), "settings.json")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	writeLaunchState(t, configDir, "0", map[string]any{
		"session_id": "native", "settings_path": outside, "effort": "not an effort!", "model": "bad model", "started_us": 1,
	})
	got := adoptLaunchFor(configDir, home, "native")
	if got.SettingsPath != "" || got.Effort != "" || got.Model != "" {
		t.Fatalf("invalid launch accepted: %+v", got)
	}
}
