package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	values := env(best.PID)
	socket := strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_SOCKET"])
	if socket == "" {
		socket = strings.TrimSpace(best.MessagingSocket)
	}
	token := strings.TrimSpace(values["CLAUDE_CODE_MESSAGING_TOKEN"])
	if socket == "" || token == "" {
		// Without both values the gateway cannot deliver, so a discovered
		// process is not a usable relay.
		return liveHolder{}, false
	}
	started, _ := process.StartTime(best.PID)
	return liveHolder{PID: best.PID, Started: started, Socket: socket, Token: token}, true
}

// readProcessEnvironment returns the process environment on Linux, where the
// gateway and the terminal run as the same user. Other platforms yield no
// values; discovery then falls back to the stored holder.
func readProcessEnvironment(pid int) map[string]string {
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

// adoptDiscoveredHolder records a discovered terminal as the holder and
// restores its relay endpoint, so the next message is forwarded instead of
// starting a gateway worker. The caller must hold the room input lock.
func (g *Gateway) adoptDiscoveredHolder(roomKey string, record store.AdoptedTopic, holder liveHolder) (store.AdoptedTopic, bool) {
	if err := g.store.UpdateAdoptionHolder(record.Native, holder.PID, holder.Started); err != nil {
		return store.AdoptedTopic{}, false
	}
	g.setAdoptEndpoint(roomKey, adoptEndpoint{Socket: holder.Socket, Token: holder.Token, Native: record.Native})
	g.clearAdoptNotice(roomKey)
	g.audit(roomKey, "adopted_holder_discovered", map[string]any{"native": record.Native, "pid": holder.PID})
	fresh, found, err := g.store.AdoptedTopicByRoom(roomKey)
	if err != nil || !found {
		return store.AdoptedTopic{}, false
	}
	return fresh, true
}
