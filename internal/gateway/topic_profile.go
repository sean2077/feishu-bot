package gateway

import (
	"errors"
	"os"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/store"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const unverifiedTerminalProfile = "unverified:terminal-profile"

// Legacy agy registrations may keep using their live relay. Only a local
// registration with a matching native profile may enable offline takeover.
func terminalLaunchProfile(harness, reported string) (string, bool, error) {
	if harness == "claude" {
		_, dir, override, err := workspace.InheritedConfig()
		return dir, override, err
	}
	if reported == "" {
		if harness == "agy" {
			return unverifiedTerminalProfile, false, nil
		}
		return "", false, errors.New("Codex 认领需要可核对的本机配置目录及终端 PID，离线交接请显式指定 --holder-pid 0")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false, err
	}
	dir, override, err := workspace.NativeProfile(harness, home)
	if err != nil {
		return "", false, err
	}
	physical, err := workspace.PhysicalDirectory(dir)
	if err != nil || !core.SamePath(physical, reported) {
		return "", false, errors.New("终端和网关使用的原生配置目录不一致")
	}
	return physical, override, nil
}

func (g *Gateway) upgradeTerminalRegistration(record store.AdoptedTopic, reported string) error {
	if record.EffectiveHarness() == "claude" || reported == "" {
		return nil
	}
	dir, override, err := terminalLaunchProfile(record.EffectiveHarness(), reported)
	if err != nil {
		return err
	}
	// Only these values were emitted by the previous agy relay-only code.
	_, legacy, _, _ := workspace.InheritedConfig()
	return g.store.ConfirmAdoptedProfile(record, dir, override, legacy, unverifiedTerminalProfile)
}

func (g *Gateway) allowsTerminalTakeover(room core.Room, current core.Session, record store.AdoptedTopic) bool {
	harness := record.EffectiveHarness()
	p, ok := g.config.Project(room.ProjectID)
	if !ok || !p.AllowsHarness(harness) || p.NativeConfig != "inherit" || current.Harness != harness || current.CCID != record.Native {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	dir, override, err := workspace.NativeProfile(harness, home)
	if err != nil {
		return false
	}
	physical, err := workspace.PhysicalDirectory(dir)
	if err != nil {
		return false
	}
	var savedDir, mode, work string
	var wasOverride bool
	err = g.store.DB.QueryRow("SELECT config_dir,native_config,work,config_override FROM session_launch_identity WHERE session=?", current.ID).Scan(&savedDir, &mode, &work, &wasOverride)
	return err == nil && mode == "inherit" && wasOverride == override && core.SamePath(work, room.WorkspaceCWD) && core.SamePath(savedDir, physical)
}
