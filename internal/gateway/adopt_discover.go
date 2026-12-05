package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/store"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const holderDiscoveryTTL = 30 * time.Second

// liveHolder is a running interactive local terminal process (Claude Code or
// Antigravity) that owns an adopted native session.
type liveHolder struct {
	PID          int
	Started      int64
	Harness      string
	Socket       string
	Token        string
	AgyLSAddress string
	AgyCSRFToken string
}

// relay reports whether the discovered terminal can receive forwarded topic
// messages. A live terminal without a relay credential still owns the session:
// the gateway queues its input but must never start a second writer.
func (h liveHolder) relay() bool {
	if h.Harness == "codex" {
		return h.PID > 0
	}
	if h.Harness == "agy" {
		return h.AgyLSAddress != "" && h.AgyCSRFToken != ""
	}
	return h.Socket != "" && h.Token != ""
}

func (h liveHolder) endpoint(nativeID string) adoptEndpoint {
	if h.Harness == "codex" {
		return adoptEndpoint{Harness: "codex", Native: nativeID}
	}
	if h.Harness == "agy" {
		return adoptEndpoint{
			Harness:      "agy",
			AgyLSAddress: h.AgyLSAddress,
			AgyCSRFToken: h.AgyCSRFToken,
			Native:       nativeID,
		}
	}
	return adoptEndpoint{
		Harness: "claude",
		Socket:  h.Socket,
		Token:   h.Token,
		Native:  nativeID,
	}
}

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
	if ok && now.Sub(cached.at) < holderDiscoveryTTL && (!cached.found || g.holderAlive(store.AdoptedTopic{HolderPID: cached.holder.PID, HolderStarted: cached.holder.Started})) {
		return cached.holder, cached.found
	}
	var holder liveHolder
	var found bool
	if record.EffectiveHarness() == "codex" {
		entry, started, live := native.FindLivePaneEntry("", "codex", record.Native, 0, 0)
		if live {
			holder = liveHolder{PID: entry.PID, Started: started, Harness: "codex"}
			found = true
		}
	} else if record.EffectiveHarness() == "agy" {
		holder, found = discoverAgyHolder(record.Native)
	} else {
		holder, found = discoverLiveHolder(record.Native, readProcessEnvironment)
	}
	g.discoverMu.Lock()
	g.discoverCache[record.Native] = holderDiscovery{at: now, holder: holder, found: found}
	g.discoverMu.Unlock()
	return holder, found
}

// discoverAgyHolder looks for a live Antigravity (agy) terminal session in
// Pane Registry v1 matching nativeID.
func discoverAgyHolder(nativeID string) (liveHolder, bool) {
	entry, started, ok := native.FindLivePaneEntry("", "agy", nativeID, 0, 0)
	if !ok {
		return liveHolder{}, false
	}
	return liveHolder{
		PID:          entry.PID,
		Started:      started,
		Harness:      "agy",
		AgyLSAddress: strings.TrimSpace(entry.Native.LSAddress),
		AgyCSRFToken: strings.TrimSpace(entry.Native.CSRFToken),
	}, true
}

// discoverLiveHolder scans Claude Code's session registry and Pane Registry v1.
// It accepts only interactive CLI processes: gateway SDK workers appear in the
// same registry and must never be mistaken for the user's terminal.
func discoverLiveHolder(nativeID string, env func(int) map[string]string) (liveHolder, bool) {
	nonCLI := map[int]bool{}
	var best sessionRegistryEntry
	found := false
	if _, configDir, _, err := workspace.InheritedConfig(); err == nil {
		files, _ := filepath.Glob(filepath.Join(configDir, "sessions", "*.json"))
		for _, path := range files {
			data, err := os.ReadFile(path)
			if err != nil || len(data) > 64<<10 {
				continue
			}
			var entry sessionRegistryEntry
			if json.Unmarshal(data, &entry) != nil || entry.SessionID != nativeID || entry.PID <= 0 {
				continue
			}
			if entry.Entrypoint != "cli" {
				if entry.Status != "exited" && process.Alive(entry.PID) {
					nonCLI[entry.PID] = true
				}
				continue
			}
			if entry.Status == "exited" || !process.Alive(entry.PID) {
				continue
			}
			if !found || entry.UpdatedAt > best.UpdatedAt {
				best, found = entry, true
			}
		}
	}
	if !found {
		entry, started, ok := native.FindLivePaneEntry("", "claude", nativeID, 0, 0)
		if !ok || nonCLI[entry.PID] {
			return liveHolder{}, false
		}
		holder := liveHolder{PID: entry.PID, Started: started, Harness: "claude"}
		if sock, tok := strings.TrimSpace(entry.Native.MessagingSocket), strings.TrimSpace(entry.Native.MessagingToken); sock != "" && tok != "" {
			holder.Socket, holder.Token = sock, tok
		}
		return holder, true
	}
	started, _ := process.StartTime(best.PID)
	socket := strings.TrimSpace(best.MessagingSocket)
	token := ""
	if values := env(best.PID); values != nil {
		if value := strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_SOCKET"]); value != "" && (socket == "" || value == socket) {
			socket = value
			token = strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_TOKEN"])
		}
	}
	if socket == "" || token == "" {
		// Cross-platform fallback (especially Windows and macOS where /proc is
		// absent): recover relay credentials from Pane Registry v1 only for the
		// confirmed live interactive PID.
		if entry, _, ok := native.FindLivePaneEntry("", "claude", nativeID, best.PID, started); ok {
			regSock := strings.TrimSpace(entry.Native.MessagingSocket)
			regTok := strings.TrimSpace(entry.Native.MessagingToken)
			if regSock != "" && regTok != "" && (socket == "" || regSock == socket) {
				socket, token = regSock, regTok
			}
		}
	}
	holder := liveHolder{PID: best.PID, Started: started, Harness: "claude"}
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

// childProcesses lists direct children of pid from /proc. On Linux kernels with
// /proc/<pid>/task/*/children, it reads direct child PIDs without scanning all
// processes; otherwise it falls back to /proc/[0-9]*/stat.
func childProcesses(pid int) []int {
	if taskEntries, err := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid)); err == nil && len(taskEntries) > 0 {
		seen := map[int]struct{}{}
		children := []int{}
		readable := false
		for _, task := range taskEntries {
			data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "task", task.Name(), "children"))
			if err != nil {
				continue
			}
			readable = true
			for _, field := range strings.Fields(string(data)) {
				if child, err := strconv.Atoi(field); err == nil && child > 0 && child != pid {
					if _, dup := seen[child]; !dup {
						seen[child] = struct{}{}
						children = append(children, child)
					}
				}
			}
		}
		if readable {
			return children
		}
	}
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
		g.setAdoptEndpoint(roomKey, holder.endpoint(record.Native))
	}
	g.clearAdoptNotice(roomKey)
	g.audit(roomKey, "adopted_holder_discovered", map[string]any{"native": record.Native, "pid": holder.PID, "relay": holder.relay()})
	fresh, found, err := g.store.AdoptedTopicByRoom(roomKey)
	if err != nil || !found {
		return store.AdoptedTopic{}, false
	}
	return fresh, true
}
