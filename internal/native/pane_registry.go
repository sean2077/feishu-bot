package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/process"
)

const paneRegistryFileLimit = 64 << 10

// PaneNative holds harness-specific live relay metadata recorded in Pane
// Registry v1. Credentials are read strictly in memory and never logged or
// persisted to SQLite or audit rows.
type PaneNative struct {
	MessagingSocket string `json:"messaging_socket"`
	MessagingToken  string `json:"messaging_token"`
	LSAddress       string `json:"ls_address"`
	CSRFToken       string `json:"csrf_token"`
	ConversationID  string `json:"conversation_id"`
}

// PaneTimestamp accepts integer/float Unix seconds or milliseconds as well as
// RFC3339 strings so entries from any Pane Registry v1 writer compare cleanly.
type PaneTimestamp int64

func (t *PaneTimestamp) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		*t = 0
		return nil
	}
	if strings.HasPrefix(raw, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*t = 0
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			*t = PaneTimestamp(parsed.UnixMilli())
			return nil
		}
		if parsed, err := strconv.ParseFloat(s, 64); err == nil {
			*t = normalizeUnixTimestamp(parsed)
			return nil
		}
		*t = 0
		return nil
	}
	var num float64
	if err := json.Unmarshal(data, &num); err != nil {
		return err
	}
	*t = normalizeUnixTimestamp(num)
	return nil
}

func normalizeUnixTimestamp(v float64) PaneTimestamp {
	if v <= 0 {
		return 0
	}
	// Values below 1e11 represent Unix seconds; normalize to milliseconds.
	if v < 1e11 {
		return PaneTimestamp(v * 1000)
	}
	return PaneTimestamp(v)
}

// PaneEntry is one Pane Registry v1 record (<root>/<instance_key>/<pane_id>.json
// or <root>/_nosock/<safe_session_id>.json).
type PaneEntry struct {
	Version        int             `json:"version"`
	Harness        string          `json:"harness"`
	PaneID         json.RawMessage `json:"pane_id"`
	WezTermSocket  string          `json:"wezterm_socket"`
	PID            int             `json:"pid"`
	CWD            string          `json:"cwd"`
	SessionID      string          `json:"session_id"`
	SessionName    string          `json:"session_name"`
	TranscriptPath string          `json:"transcript_path"`
	UpdatedAt      PaneTimestamp   `json:"updated_at"`
	Native         PaneNative      `json:"native"`
}

// PaneRegistryDir returns the local Pane Registry v1 root directory for the
// host platform, honoring AGENT_PANES_DIR when set.
func PaneRegistryDir() string {
	if override := strings.TrimSpace(os.Getenv("AGENT_PANES_DIR")); override != "" {
		return override
	}
	switch runtime.GOOS {
	case "windows":
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			return filepath.Join(localAppData, "agent-panes")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "AppData", "Local", "agent-panes")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Caches", "agent-panes")
		}
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
			return filepath.Join(xdg, "agent-panes")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".local", "state", "agent-panes")
		}
	}
	return ""
}

// FindLivePaneEntry scans Pane Registry v1 files under root (defaulting to
// PaneRegistryDir) for the newest live entry matching harness and sessionID.
// When expectedPID > 0, only entries with that exact PID match. When
// expectedStarted != 0 and the OS reports a process start time, a mismatch
// rejects PID reuse.
func FindLivePaneEntry(root, harness, sessionID string, expectedPID int, expectedStarted int64) (PaneEntry, int64, bool) {
	harness = strings.ToLower(strings.TrimSpace(harness))
	sessionID = strings.TrimSpace(sessionID)
	if harness == "" || sessionID == "" {
		return PaneEntry{}, 0, false
	}
	if strings.TrimSpace(root) == "" {
		root = PaneRegistryDir()
	}
	if root == "" {
		return PaneEntry{}, 0, false
	}
	subdirs, err := os.ReadDir(root)
	if err != nil {
		return PaneEntry{}, 0, false
	}
	var (
		best        PaneEntry
		bestStarted int64
		bestMtime   int64
		found       bool
	)
	for _, sub := range subdirs {
		if !sub.IsDir() || sub.Type()&os.ModeSymlink != 0 {
			continue
		}
		subPath := filepath.Join(root, sub.Name())
		files, err := os.ReadDir(subPath)
		if err != nil {
			continue
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") || file.Type()&os.ModeSymlink != 0 {
				continue
			}
			fullPath := filepath.Join(subPath, file.Name())
			info, err := os.Lstat(fullPath)
			if err != nil || !info.Mode().IsRegular() || info.Size() > paneRegistryFileLimit {
				continue
			}
			data, err := os.ReadFile(fullPath)
			if err != nil || len(data) > paneRegistryFileLimit {
				continue
			}
			var entry PaneEntry
			if json.Unmarshal(data, &entry) != nil {
				continue
			}
			if entry.Version != 1 || strings.ToLower(strings.TrimSpace(entry.Harness)) != harness || entry.PID <= 0 {
				continue
			}
			if !paneMatchesSession(harness, entry, sessionID) {
				continue
			}
			if expectedPID > 0 && entry.PID != expectedPID {
				continue
			}
			if !process.Alive(entry.PID) {
				continue
			}
			started, hasStart := process.StartTime(entry.PID)
			if expectedStarted != 0 && hasStart && started != expectedStarted {
				continue
			}
			mtime := info.ModTime().UnixMilli()
			if !found || entry.UpdatedAt > best.UpdatedAt || (entry.UpdatedAt == best.UpdatedAt && mtime > bestMtime) {
				best = entry
				bestStarted = started
				bestMtime = mtime
				found = true
			}
		}
	}
	return best, bestStarted, found
}

func paneMatchesSession(harness string, entry PaneEntry, sessionID string) bool {
	if strings.TrimSpace(entry.SessionID) == sessionID {
		return true
	}
	if harness == "agy" && strings.TrimSpace(entry.Native.ConversationID) == sessionID {
		return true
	}
	return false
}
