package config

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeOnlyProjectNeedsNoClaudeEndpoint(t *testing.T) {
	for _, h := range []string{"codex", "agy"} {
		v := fixture(t)
		delete(v, "model")
		p := v["projects"].([]any)[0].(map[string]any)
		delete(p, "permissionMode")
		p["defaultHarness"] = h
		v["runtime"] = map[string]any{h + "Executable": "bin/runner"}
		data, _ := json.Marshal(v)
		base := t.TempDir()
		c, err := Parse(data, base)
		if err != nil {
			t.Fatal(err)
		}
		if c.UsesHarness("claude") || !c.UsesHarness(h) || c.Projects[0].PermissionMode != "default" ||
			c.Runtime.HarnessExecutable(h) != filepath.Join(base, "bin", "runner") {
			t.Fatalf("unexpected native settings for %s", h)
		}
	}
}

func TestHarnessSelectionRejectsUnsupportedPolicies(t *testing.T) {
	for _, tc := range []struct {
		setting string
		value   any
		want    string
	}{
		{"defaultHarness", "other", "defaultHarness"},
		{"allowedHarnesses", []string{}, "allowedHarnesses"},
		{"allowedHarnesses", []string{"codex", "codex"}, "allowedHarnesses"},
		{"allowedHarnesses", []string{"agy"}, "defaultHarness"},
		{"permissionMode", "bypassPermissions", "permissionMode"},
		{"allowedTools", []string{"Bash(git:*)"}, "allowedTools"},
		{"settingsFile", "policy.json", "settingsFile"},
		{"actions", []any{map[string]any{"id": "test"}}, "actions"},
	} {
		v := fixture(t)
		p := v["projects"].([]any)[0].(map[string]any)
		delete(p, "permissionMode")
		p["defaultHarness"] = "codex"
		p[tc.setting] = tc.value
		data, _ := json.Marshal(v)
		if _, err := Parse(data, t.TempDir()); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", tc.setting, err)
		}
	}
}

func TestMixedHarnessProjectRequiresClaudeModelAndRejectsCrossChatHistory(t *testing.T) {
	v := fixture(t)
	p := v["projects"].([]any)[0].(map[string]any)
	delete(p, "permissionMode")
	p["allowedHarnesses"] = []string{"claude", "codex", "agy"}
	data, _ := json.Marshal(v)
	c, err := Parse(data, t.TempDir())
	if err != nil || c.Projects[0].EffectiveDefaultHarness() != "claude" || !c.UsesHarness("codex") {
		t.Fatal(c, err)
	}
	delete(v, "model")
	data, _ = json.Marshal(v)
	if _, err := Parse(data, t.TempDir()); err == nil {
		t.Fatal("mixed project lost Claude gateway validation")
	}
	p["defaultHarness"] = "codex"
	delete(p, "allowedHarnesses")
	v["dms"].([]any)[0].(map[string]any)["historyChats"] = []any{map[string]any{"chatId": "oc_example_group", "name": "group"}}
	data, _ = json.Marshal(v)
	if _, err := Parse(data, t.TempDir()); err == nil || !strings.Contains(err.Error(), "historyChats") {
		t.Fatal(err)
	}
}

func TestNativeProjectUsesGatewayPreContext(t *testing.T) {
	v := preContextFixture(t, func(p map[string]any) {
		delete(p, "permissionMode")
		p["defaultHarness"] = "agy"
	})
	delete(v, "model")
	if _, err := Parse(mustJSON(t, v), t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestNativeProjectRequiresExplicitGroupMembership(t *testing.T) {
	v := fixture(t)
	p := projectConfig(v)
	delete(p, "permissionMode")
	p["allowedHarnesses"] = []string{"claude", "codex"}
	g := v["groups"].([]any)[0].(map[string]any)
	g["allowAllMembers"] = true
	if _, err := Parse(mustJSON(t, v), t.TempDir()); err == nil || !strings.Contains(err.Error(), "allowAllMembers") {
		t.Fatal(err)
	}
	g["allowAllMembers"] = false
	if _, err := Parse(mustJSON(t, v), t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
