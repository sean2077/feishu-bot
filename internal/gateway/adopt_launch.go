package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

var effortValue = regexp.MustCompile(`^[a-z]{1,8}$`)

// adoptLaunchIdentity is how the terminal started the session: the settings
// file, effort and explicit model it passed. A takeover replays these so the
// topic behaves exactly like the local session instead of the gateway model.
type adoptLaunchIdentity struct {
	SettingsPath string
	Effort       string
	Model        string
}

type launchStateFile struct {
	SessionID    string `json:"session_id"`
	SettingsPath string `json:"settings_path"`
	Effort       string `json:"effort"`
	Model        string `json:"model"`
	StartedUS    int64  `json:"started_us"`
}

// adoptLaunchFor reads the newest launch identity the local harness recorded
// for this native session. A missing or unreadable state tree is not an error:
// the takeover then uses the user's default configuration.
func adoptLaunchFor(configDir, home, native string) adoptLaunchIdentity {
	if native == "" {
		return adoptLaunchIdentity{}
	}
	files, _ := filepath.Glob(filepath.Join(configDir, "state", "wezterm-tabs", "sessions", "*", "*.json"))
	var newest launchStateFile
	found := false
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil || len(data) > 64<<10 {
			continue
		}
		var record launchStateFile
		if json.Unmarshal(data, &record) != nil || record.SessionID != native {
			continue
		}
		if !found || record.StartedUS > newest.StartedUS {
			newest, found = record, true
		}
	}
	if !found {
		return adoptLaunchIdentity{}
	}
	identity := adoptLaunchIdentity{SettingsPath: validSettingsPath(newest.SettingsPath, home, configDir)}
	if effortValue.MatchString(newest.Effort) {
		identity.Effort = newest.Effort
	}
	if core.ValidModelIdentifier(newest.Model) {
		identity.Model = strings.TrimSpace(newest.Model)
	}
	return identity
}

// validSettingsPath accepts only an existing regular file below the user's
// home or the Claude configuration directory. The value comes from local state
// files, so a stray or tampered entry must not point the native process at an
// arbitrary file.
func validSettingsPath(path, home, configDir string) string {
	path = strings.TrimSpace(path)
	if path == "" || len(path) > 1024 || !filepath.IsAbs(path) || strings.ContainsAny(path, "\r\n\x00") {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	for _, root := range []string{home, configDir} {
		if root == "" {
			continue
		}
		if physical, err := filepath.EvalSymlinks(root); err == nil && core.Inside(physical, resolved) {
			return resolved
		}
	}
	return ""
}

// recordAdoptLaunch stores the terminal launch identity with the adoption so a
// later takeover does not depend on the state tree still being present.
func (g *Gateway) recordAdoptLaunch(native string) {
	home, configDir, _, err := workspace.InheritedConfig()
	if err != nil {
		return
	}
	identity := adoptLaunchFor(configDir, home, native)
	if err := g.store.SetAdoptionLaunch(native, identity.SettingsPath, identity.Effort, identity.Model); err != nil && g.logger != nil {
		g.logger("adopt_launch_write_failed", core.Args{"error": core.Redact(err.Error(), g.secrets)})
	}
}
