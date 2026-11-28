package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/store"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const holderDiscoveryTTL = 30 * time.Second

// liveHolder is a running interactive Claude Code process that resumes an
// adopted native session but never re-registered after restarting.
type liveHolder struct {
	PID     int
	Started int64
	Socket  string
	Token   string
}

// relay reports whether the discovered terminal can receive forwarded topic
// messages. A live terminal without a relay credential still owns the session:
// the gateway queues its input but must never start a second writer.
func (h liveHolder) relay() bool { return h.Socket != "" && h.Token != "" }

type holderDiscovery struct {
	at     time.Time
	holder liveHolder
	found  bool
}

type sessionRegistryEntry struct {
	PID             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	Entrypoint      string `json:"entrypoint"`
	Status          string `json:"status"`
	UpdatedAt       int64  `json:"updatedAt"`
	MessagingSocket string `json:"messagingSocketPath"`
}

// discoverAdoptedHolder looks for a live terminal that resumed this session
// without calling attach/notify again. It runs only when the stored holder is
// missing or dead, and caches both outcomes so ordinary messages do not repeat
// the filesystem scan.
func (g *Gateway) discoverAdoptedHolder(record store.AdoptedTopic) (liveHolder, bool) {
	if record.Native == "" {
		return liveHolder{}, false
	}
	now := time.Now()
	g.discoverMu.Lock()
	cached, ok := g.discoverCache[record.Native]
	g.discoverMu.Unlock()
	if ok && now.Sub(cached.at) < holderDiscoveryTTL {
		return cached.holder, cached.found
	}
	holder, found := discoverLiveHolder(record.Native, readProcessEnvironment)
	g.discoverMu.Lock()
	g.discoverCache[record.Native] = holderDiscovery{at: now, holder: holder, found: found}
	g.discoverMu.Unlock()
	return holder, found
}

// discoverLiveHolder scans Claude Code's session registry. It accepts only
// interactive CLI processes: gateway SDK workers appear in the same registry
// and must never be mistaken for the user's terminal.
func discoverLiveHolder(native string, env func(int) map[string]string) (liveHolder, bool) {
	_, configDir, _, err := workspace.InheritedConfig()
	if err != nil {
		return liveHolder{}, false
	}
	files, _ := filepath.Glob(filepath.Join(configDir, "sessions", "*.json"))
	var best sessionRegistryEntry
	found := false
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 64<<10 {
			continue
		}
		var entry sessionRegistryEntry
		if json.Unmarshal(data, &entry) != nil || entry.SessionID != native || entry.PID <= 0 {
			continue
		}
		if entry.Entrypoint != "cli" || entry.Status == "exited" || !process.Alive(entry.PID) {
			continue
		}
		if !found || entry.UpdatedAt > best.UpdatedAt {
			best, found = entry, true
		}
	}
	if !found {
		return liveHolder{}, false
	}
	socket := strings.TrimSpace(best.MessagingSocket)
	token := ""
	if values := env(best.PID); values != nil {
		if value := strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_SOCKET"]); value != "" && (socket == "" || value == socket) {
			socket = value
			token = strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_TOKEN"])
		}
	}
	started, _ := process.StartTime(best.PID)
	holder := liveHolder{PID: best.PID, Started: started}
	if socket != "" && token != "" {
		holder.Socket, holder.Token = socket, token
	}
	// The process is alive, interactive and resumes this native session. It is
	// the holder whether or not its relay credential could be read.
	return holder, true
}

// readProcessEnvironment returns the relay variables of a terminal on Linux,
// where the gateway and the terminal run as the same user. Claude Code exports
// them to its children rather than to its own environment, so a value missing
// from the process itself is read from a direct child whose socket matches;
// a child with another socket belongs to a nested session and is ignored.
// Other platforms yield no values, which leaves the holder without a relay.
func readProcessEnvironment(pid int) map[string]string {
	values := relayEnvironment(pid)
	if values["CLAUDE_CODE_MESSAGING_TOKEN"] != "" {
		return values
	}
	for _, child := range childProcesses(pid) {
		found := relayEnvironment(child)
		if found["CLAUDE_CODE_MESSAGING_TOKEN"] == "" || found["CLAUDE_CODE_MESSAGING_SOCKET"] == "" {
			continue
		}
		if socket := values["CLAUDE_CODE_MESSAGING_SOCKET"]; socket != "" && socket != found["CLAUDE_CODE_MESSAGING_SOCKET"] {
			continue
		}
		return found
	}
	return values
}

func relayEnvironment(pid int) map[string]string {
	values := map[string]string{}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return values
	}
	for _, entry := range strings.Split(string(data), "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if ok && (name == "CLAUDE_CODE_MESSAGING_SOCKET" || name == "CLAUDE_CODE_MESSAGING_TOKEN") {
			values[name] = value
		}
	}
	return values
}

// childProcesses lists direct children of pid from /proc. The parent PID is
// the field after the parenthesised command name, which may itself contain
// spaces or parentheses.
func childProcesses(pid int) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := []int{}
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil || child == pid {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		end := strings.LastIndexByte(string(data), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(data)[end+1:])
		if len(fields) < 2 {
			continue
		}
		if parent, err := strconv.Atoi(fields[1]); err == nil && parent == pid {
			children = append(children, child)
		}
	}
	return children
}

// adoptDiscoveredHolder records a discovered terminal as the holder and
// restores its relay endpoint, so the next message is forwarded instead of
// starting a gateway worker. The caller must hold the room input lock.
func (g *Gateway) adoptDiscoveredHolder(roomKey string, record store.AdoptedTopic, holder liveHolder) (store.AdoptedTopic, bool) {
	if err := g.store.UpdateAdoptionHolder(record.Native, holder.PID, holder.Started); err != nil {
		return store.AdoptedTopic{}, false
	}
	if holder.relay() {
		g.setAdoptEndpoint(roomKey, adoptEndpoint{Socket: holder.Socket, Token: holder.Token, Native: record.Native})
	}
	g.clearAdoptNotice(roomKey)
	g.audit(roomKey, "adopted_holder_discovered", map[string]any{"native": record.Native, "pid": holder.PID, "relay": holder.relay()})
	fresh, found, err := g.store.AdoptedTopicByRoom(roomKey)
	if err != nil || !found {
		return store.AdoptedTopic{}, false
	}
	return fresh, true
}
