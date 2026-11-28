package gateway

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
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
		return map[string]string{"CLAUDE_CODE_MESSAGING_SOCKET": "/tmp/registry.sock", "CLAUDE_CODE_MESSAGING_TOKEN": "token"}
	}
	holder, ok := discoverLiveHolder("native", env)
	if !ok || holder.PID != os.Getpid() || holder.Socket != "/tmp/registry.sock" || holder.Token != "token" {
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

	// Without a relay credential the live terminal still owns the session; it
	// is discovered as the holder but cannot carry topic messages.
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": os.Getpid(), "sessionId": "native", "entrypoint": "cli", "status": "idle",
		"messagingSocketPath": "/tmp/registry.sock", "updatedAt": 3,
	})
	holder, ok = discoverLiveHolder("native", func(int) map[string]string { return nil })
	if !ok || holder.PID != os.Getpid() || holder.relay() {
		t.Fatalf("terminal without inbox credential = %+v %v; want holder without relay", holder, ok)
	}

	// A credential for another socket belongs to a nested session.
	holder, ok = discoverLiveHolder("native", func(int) map[string]string {
		return map[string]string{"CLAUDE_CODE_MESSAGING_SOCKET": "/tmp/other.sock", "CLAUDE_CODE_MESSAGING_TOKEN": "nested"}
	})
	if !ok || holder.relay() {
		t.Fatalf("nested credential was used: %+v %v", holder, ok)
	}

	if _, ok := discoverLiveHolder("other", env); ok {
		t.Fatal("another session matched")
	}
}

// Claude Code exports the relay variables to its children, not to its own
// environment. The credential is read from a direct child whose socket
// matches, never from an unrelated process.
func TestReadProcessEnvironmentFallsBackToChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("process environments are read from /proc")
	}
	cmd := exec.Command("sleep", "30")
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_MESSAGING_SOCKET=/tmp/child-relay.sock", "CLAUDE_CODE_MESSAGING_TOKEN=child-token")
	if err := cmd.Start(); err != nil {
		t.Skip("cannot start a child process:", err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	if os.Getenv("CLAUDE_CODE_MESSAGING_TOKEN") != "" {
		// Running inside a terminal session: the test process already carries a
		// credential for its own socket, which must win over the child.
		values := readProcessEnvironment(os.Getpid())
		if values["CLAUDE_CODE_MESSAGING_TOKEN"] == "child-token" {
			t.Fatal("child credential replaced the process's own credential")
		}
		return
	}
	values := map[string]string{}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if values = readProcessEnvironment(os.Getpid()); values["CLAUDE_CODE_MESSAGING_TOKEN"] != "" {
			break
		}
	}
	if values["CLAUDE_CODE_MESSAGING_SOCKET"] != "/tmp/child-relay.sock" || values["CLAUDE_CODE_MESSAGING_TOKEN"] != "child-token" {
		t.Fatalf("child relay environment = %v", values)
	}
}

// A live terminal found only through the registry, without a readable relay
// credential, still blocks the gateway from starting a second writer.
func TestDiscoveredHolderWithoutRelayQueuesWithoutStarting(t *testing.T) {
	f, work, native := adoptFixture(t)
	result := f.g.Attach(context.Background(), attachRequest(native, work))
	if !result.OK {
		t.Fatalf("attach failed: %+v", result)
	}
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	writeSessionRegistry(t, configDir, map[string]any{
		"pid": os.Getpid(), "sessionId": native, "entrypoint": "cli", "status": "idle",
		"messagingSocketPath": "/tmp/registry-only.sock", "updatedAt": 1,
	})
	room, ok := f.g.roomFromKey(result.Room)
	if !ok {
		t.Fatal("adopted room did not resolve")
	}
	msg := core.Message{ID: "om_norelay", ChatID: "oc_adopted", ChatType: "p2p", SenderID: "member", ThreadID: "omt_fixture", RootID: room.Thread, Text: "hello", Time: time.Now().UnixMilli(), Resources: []core.Resource{}}
	f.send(msg)
	if f.starts.Load() != 0 {
		t.Fatal("gateway started a second writer for a live terminal")
	}
	waitFor(t, "no-relay holder notice", func() bool {
		f.tr.mu.Lock()
		defer f.tr.mu.Unlock()
		for _, notice := range f.tr.notices {
			if strings.Contains(notice, "尚未登记转递") {
				return true
			}
		}
		return false
	})
	if f.status("om_norelay") != "queued" {
		t.Fatalf("input status = %q", f.status("om_norelay"))
	}
	record, _, _ := f.s.AdoptedTopicByNative(native)
	if record.HolderPID != os.Getpid() {
		t.Fatalf("discovered holder was not recorded: %d", record.HolderPID)
	}
	if endpoint, ok := f.g.endpointFor(record.Room); ok && endpoint.Socket == "/tmp/registry-only.sock" && endpoint.Token == "" {
		t.Fatal("endpoint registered without a token")
	}
}

// After one gateway turn the warm worker stays idle in the room. A terminal
// notify retires it and takes the holder instead of asking for /stop.
func TestNotifyRetiresIdleGatewayWorker(t *testing.T) {
	f, work, native := adoptFixture(t)
	result := f.g.Attach(context.Background(), attachRequest(native, work))
	if !result.OK {
		t.Fatalf("attach failed: %+v", result)
	}
	room, ok := f.g.roomFromKey(result.Room)
	if !ok {
		t.Fatal("adopted room did not resolve")
	}
	f.send(core.Message{ID: "om_turn", ChatID: "oc_adopted", ChatType: "p2p", SenderID: "member", ThreadID: "omt_fixture", RootID: room.Thread, Text: "hello", Time: time.Now().UnixMilli(), Resources: []core.Resource{}})
	worker := f.worker()
	f.finish(worker, f.delivery(worker), "done")
	eventually(t, func() bool { return f.status("om_turn") == "done" })
	s := f.g.getSlot(room.Key)
	eventually(t, func() bool { return s != nil && f.g.reclaimable(s) })

	req := notifyRequest(native, work, "terminal is back")
	req.HolderPID = os.Getpid()
	if started, ok := process.StartTime(req.HolderPID); ok {
		req.HolderStarted = started
	}
	req.MessagingSocket = "/tmp/terminal.sock"
	req.MessagingToken = "terminal-token"
	notified := f.g.Notify(context.Background(), req)
	if !notified.OK || strings.Contains(strings.Join(notified.Warnings, "\n"), "未登记本地转递") {
		t.Fatalf("notify after an idle gateway turn: %+v", notified)
	}
	if f.g.getSlot(room.Key) != nil {
		t.Fatal("idle gateway worker was not retired")
	}
	record, _, _ := f.s.AdoptedTopicByNative(native)
	if record.HolderPID != req.HolderPID {
		t.Fatalf("holder = %d, want %d", record.HolderPID, req.HolderPID)
	}
	if endpoint, ok := f.g.endpointFor(record.Room); !ok || endpoint.Socket != "/tmp/terminal.sock" {
		t.Fatalf("endpoint = %+v %v", endpoint, ok)
	}
}
