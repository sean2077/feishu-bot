package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeSessionRegistry(t *testing.T, configDir string, entry map[string]any) {
	t.Helper()
	dir := filepath.Join(configDir, "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "current.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverLiveHolderFindsRestartedTerminal(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": os.Getpid(), "sessionId": "native", "entrypoint": "cli", "status": "idle",
		"messagingSocketPath": "/tmp/registry.sock", "updatedAt": 1,
	})
	env := func(int) map[string]string {
		return map[string]string{"CLAUDE_CODE_MESSAGING_SOCKET": "/proc/sock", "CLAUDE_CODE_MESSAGING_TOKEN": "token"}
	}
	holder, ok := discoverLiveHolder("native", env)
	if !ok || holder.PID != os.Getpid() || holder.Socket != "/proc/sock" || holder.Token != "token" {
		t.Fatalf("discovered holder = %+v %v", holder, ok)
	}

	// A gateway SDK worker shares the registry but is not the user's terminal.
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": os.Getpid(), "sessionId": "native", "entrypoint": "sdk-go", "status": "busy",
		"messagingSocketPath": "/tmp/registry.sock", "updatedAt": 2,
	})
	if _, ok := discoverLiveHolder("native", env); ok {
		t.Fatal("SDK worker was discovered as a terminal")
	}

	// Without a relay credential the process cannot carry topic messages.
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": os.Getpid(), "sessionId": "native", "entrypoint": "cli", "status": "idle", "updatedAt": 3,
	})
	if _, ok := discoverLiveHolder("native", func(int) map[string]string { return nil }); ok {
		t.Fatal("terminal without inbox credential was discovered")
	}

	if _, ok := discoverLiveHolder("other", env); ok {
		t.Fatal("another session matched")
	}
}
