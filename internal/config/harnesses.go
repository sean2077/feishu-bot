package config

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sean2077/feishu-bot/internal/core"
)

func validateHarnesses(p core.Project) error {
	valid := func(h string) bool { return h == "claude" || h == "codex" || h == "agy" }
	if !valid(p.EffectiveDefaultHarness()) {
		return errors.New("defaultHarness must be claude, codex or agy")
	}
	seen := map[string]bool{}
	for _, h := range p.AllowedHarnesses {
		if !valid(h) || seen[h] {
			return errors.New("allowedHarnesses contains an unknown or repeated harness")
		}
		seen[h] = true
	}
	if !p.AllowsHarness(p.EffectiveDefaultHarness()) {
		return errors.New("defaultHarness must be present in allowedHarnesses")
	}
	if !p.AllowsHarness("codex") && !p.AllowsHarness("agy") {
		return nil
	}

	// The native protocols cannot enforce Claude tool rules, inject a Claude
	// settings file, or serve the gateway's fixed-action MCP tools.
	hasAgentActions := false
	for _, action := range p.Actions {
		if p.PreContext == nil || action.ID != p.PreContext.Action || !action.ReadOnly {
			hasAgentActions = true
		}
	}
	var incompatible []string
	for _, f := range []struct {
		name       string
		configured bool
	}{
		{"allowedTools", len(p.AllowedTools) != 0},
		{"actions", hasAgentActions},
		{"settingsFile", p.SettingsFile != ""}, {"trustedConfigDir", p.TrustedConfigDir != ""},
		{"permissionMode (select default)", p.PermissionMode != "default"},
		{"bash.rejectCwdPrefix", p.Bash.RejectCwdPrefix},
	} {
		if f.configured {
			incompatible = append(incompatible, f.name)
		}
	}
	if len(incompatible) > 0 {
		return fmt.Errorf("Codex/agy do not implement these Claude project settings: %s", strings.Join(incompatible, ", "))
	}
	return nil
}
