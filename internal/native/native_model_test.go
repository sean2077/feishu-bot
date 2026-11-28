package native

import (
	"strings"
	"testing"

	"github.com/sean2077/feishu-bot/internal/core"
)

func TestLaunchArgsInheritsTerminalConfigOnlyForNativeModelSessions(t *testing.T) {
	c := core.Config{Model: core.ModelConfig{Model: "gateway-model"}}
	inherit := core.Project{NativeConfig: "inherit"}
	isolated := core.Project{NativeConfig: "isolated"}

	native := core.Session{CCID: "native-id", NativeModel: true}
	if args := strings.Join(launchArgs(c, inherit, native, core.Workspace{NativeConfig: "inherit"}, ""), " "); strings.Contains(args, "--model") {
		t.Fatalf("native-model launch passed --model: %s", args)
	}

	// A recorded terminal launch replays its own settings file and model.
	recorded := core.Session{CCID: "native-id", NativeModel: true, NativeModelArg: "terminal-model"}
	args := strings.Join(launchArgs(c, inherit, recorded, core.Workspace{NativeConfig: "inherit"}, "/home/user/.claude/deepseek.json"), " ")
	if !strings.Contains(args, "--model terminal-model") || !strings.Contains(args, "--settings /home/user/.claude/deepseek.json") {
		t.Fatalf("recorded launch missing terminal arguments: %s", args)
	}

	regular := core.Session{CCID: "native-id"}
	if args := strings.Join(launchArgs(c, inherit, regular, core.Workspace{NativeConfig: "inherit"}, ""), " "); !strings.Contains(args, "--model gateway-model") {
		t.Fatalf("regular launch missing --model: %s", args)
	}

	// The flag only applies to inherited projects; anything else keeps the
	// deployment model so the gateway credential is always what runs.
	if args := strings.Join(launchArgs(c, isolated, native, core.Workspace{NativeConfig: "isolated"}, ""), " "); !strings.Contains(args, "--model gateway-model") {
		t.Fatalf("isolated project dropped --model: %s", args)
	}
}
