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
	// Mixed projects that also enable Claude may keep Claude-specific tool rules
	// and settings files; those apply only to Claude sessions. Pure Codex/agy
	// projects reject them upfront so administrators do not rely on unenforced
	// Claude-only policies.
	if p.AllowsHarness("claude") {
		return nil
	}
	var incompatible []string
	for _, f := range []struct {
		name       string
		configured bool
	}{
		{"allowedTools", len(p.AllowedTools) != 0},
		{"settingsFile", p.SettingsFile != ""},
		{"trustedConfigDir", p.TrustedConfigDir != ""},
		{"bash.rejectCwdPrefix", p.Bash.RejectCwdPrefix},
	} {
		if f.configured {
			incompatible = append(incompatible, f.name)
		}
	}
	if len(incompatible) > 0 {
		return fmt.Errorf("Codex/agy-only projects do not implement these Claude settings: %s", strings.Join(incompatible, ", "))
	}
	return nil
}
