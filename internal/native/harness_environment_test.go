package native

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestHarnessEnvironmentScopesProfilesAndCredentials(t *testing.T) {
	for _, name := range []string{"OPENAI_API_KEY", "GEMINI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "MY_LARK_KEY", "MY_CLAUDE_TOKEN", "MY_HEADER", "MY_ACTION_TOKEN", "UNRELATED_TOKEN", "CODEX_HOME"} {
		t.Setenv(name, "service-"+name)
	}
	w := core.Workspace{Home: t.TempDir(), ConfigDir: filepath.Join(t.TempDir(), ".codex"), NativeConfig: "inherit"}
	p := core.Project{EnvPassthrough: []string{"OPENAI_API_KEY", "GEMINI_API_KEY"}}
	c := core.Config{AppSecretEnv: "MY_LARK_KEY", Model: core.ModelConfig{TokenEnv: "MY_CLAUDE_TOKEN", ExtraHeaders: map[string]string{"X-Test": "env:MY_HEADER"}},
		Projects: []core.Project{{Actions: []core.ActionSpec{{Env: map[string]string{"TOKEN": "MY_ACTION_TOKEN"}}}}}}
	for _, h := range []string{"codex", "agy"} {
		e := map[string]string{}
		for _, v := range HarnessEnvironment(c, w, p, h) {
			k, v, _ := strings.Cut(v, "=")
			e[k] = v
		}
		if e["HOME"] != w.Home || e["USERPROFILE"] != w.Home {
			t.Fatal("wrong profile home")
		}
		for _, k := range []string{"MY_LARK_KEY", "MY_CLAUDE_TOKEN", "MY_HEADER", "MY_ACTION_TOKEN", "UNRELATED_TOKEN", "ANTHROPIC_AUTH_TOKEN"} {
			if _, exists := e[k]; exists {
				t.Fatalf("%s received %s", h, k)
			}
		}
		if h == "codex" && (e["GEMINI_API_KEY"] != "" || e["OPENAI_API_KEY"] == "" || e["CODEX_HOME"] != w.ConfigDir) {
			t.Fatal("wrong Codex credential boundary")
		}
		if h == "agy" && (e["OPENAI_API_KEY"] != "" || e["GEMINI_API_KEY"] == "" || e["CODEX_HOME"] != "") {
			t.Fatal("wrong agy credential boundary")
		}
	}
}
