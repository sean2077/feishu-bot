package native

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/process"
)

// HarnessEnvironment builds the Codex/agy environment. Inheriting the native
// profile supplies the service user's login files and OS keyring; it does not
// grant the CLI a copy of the service environment or Claude model credentials.
func HarnessEnvironment(c core.Config, w core.Workspace, p core.Project, harness string) []string {
	env := map[string]string{}
	copyKeys := func(keys ...string) {
		for _, key := range keys {
			if v, ok := os.LookupEnv(key); ok {
				env[key] = v
			}
		}
	}
	copyKeys("PATH", "SystemRoot", "WINDIR", "COMSPEC", "PATHEXT", "LANG", "LC_ALL", "TZ",
		"TEMP", "TMP", "TMPDIR", "TERM", "COLORTERM", "NO_COLOR",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE")
	if runtime.GOOS == "windows" {
		copyKeys("SystemDrive", "ProgramFiles", "ProgramFiles(x86)", "ProgramData", "OS", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS")
	} else {
		copyKeys("USER", "LOGNAME")
	}
	if w.NativeConfig == "inherit" {
		copyKeys("APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
			"XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS")
	} else if runtime.GOOS == "windows" {
		env["APPDATA"] = filepath.Join(w.Home, "AppData", "Roaming")
		env["LOCALAPPDATA"] = filepath.Join(w.Home, "AppData", "Local")
	}
	applyProjectEnvironment(env, p, runtime.GOOS == "windows")
	env["HOME"] = w.Home
	env["USERPROFILE"] = w.Home
	if harness == "codex" && w.ConfigDir != "" {
		env["CODEX_HOME"] = w.ConfigDir
	}
	if harness == "agy" && w.ConfigDirOverride && w.ConfigDir != "" {
		env["ANTIGRAVITY_APP_DATA_DIR"] = w.ConfigDir
	}
	// Service credentials may have deployment-specific names, including names
	// otherwise allowlisted above. Never forward them through implicit inheritance.
	denied := map[string]bool{strings.ToUpper(c.AppSecretEnv): true, strings.ToUpper(c.Model.TokenEnv): true}
	for _, source := range c.Model.ExtraHeaders {
		if key, ok := strings.CutPrefix(source, "env:"); ok {
			denied[strings.ToUpper(key)] = true
		}
	}
	for _, project := range c.Projects {
		for _, action := range project.Actions {
			for _, source := range action.Env {
				denied[strings.ToUpper(source)] = true
			}
		}
	}
	for k := range env {
		key := strings.ToUpper(k)
		if denied[key] || key == "CLAUDECODE" || strings.HasPrefix(key, "ANTHROPIC_") ||
			strings.HasPrefix(key, "CLAUDE_") || strings.HasPrefix(key, "FEISHU_ACTION_") ||
			strings.HasPrefix(key, "FEISHU_REQUEST_") ||
			(harness == "agy" && (strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_"))) ||
			(harness == "codex" && (strings.HasPrefix(key, "GEMINI_") || strings.HasPrefix(key, "AGY_") || strings.HasPrefix(key, "GOOGLE_"))) {
			delete(env, k)
		}
	}
	return environmentList(env)
}

// CheckHarnessProtocol verifies the CLI entry point before stopping a room's
// existing session. It never starts an agent conversation or requests a login.
func CheckHarnessProtocol(ctx context.Context, c core.Config, h string) error {
	command := "acp"
	if h == "codex" {
		command = "app-server"
	} else if h != "agy" {
		return fmt.Errorf("unsupported protocol check for %q", h)
	}
	program, err := HarnessExecutable(c, h)
	if err != nil {
		return fmt.Errorf("install %s or check runtime.%sExecutable", h, h)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	env := HarnessEnvironment(c, core.Workspace{Home: home, NativeConfig: "inherit"}, core.Project{}, h)
	help, err := process.CheckCommand(ctx, env, program, command, "--help")
	if err != nil || !strings.Contains(strings.ToLower(help), command) {
		return fmt.Errorf("install a %s executable supporting %s and check runtime.%sExecutable", h, command, h)
	}
	return nil
}
