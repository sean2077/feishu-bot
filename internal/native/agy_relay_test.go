package native

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

func fakeAgyRelay(args []string) int {
	if dump := os.Getenv("FEISHU_AGY_TEST_DUMP"); dump != "" {
		payload := map[string]any{
			"args": args,
			"env": map[string]string{
				"ANTIGRAVITY_LS_ADDRESS":      os.Getenv("ANTIGRAVITY_LS_ADDRESS"),
				"ANTIGRAVITY_CSRF_TOKEN":      os.Getenv("ANTIGRAVITY_CSRF_TOKEN"),
				"ANTIGRAVITY_CONVERSATION_ID": os.Getenv("ANTIGRAVITY_CONVERSATION_ID"),
				"ANTIGRAVITY_PROJECT_ID":      os.Getenv("ANTIGRAVITY_PROJECT_ID"),
				"ANTIGRAVITY_TRAJECTORY_ID":   os.Getenv("ANTIGRAVITY_TRAJECTORY_ID"),
				"ANTIGRAVITY_SOURCE_METADATA": os.Getenv("ANTIGRAVITY_SOURCE_METADATA"),
			},
		}
		data, _ := json.Marshal(payload)
		_ = os.WriteFile(dump, data, 0600)
	}
	switch os.Getenv("FEISHU_AGY_TEST_MODE") {
	case "fail":
		return 1
	case "sleep":
		time.Sleep(5 * time.Second)
		return 0
	default:
		return 0
	}
}

func TestSendAgyValidatesInputsAndRejectsScripts(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, bin, addr, token, conv, text string
	}{
		{"missing addr", os.Args[0], "", "tok", "conv-1", "hi"},
		{"missing token", os.Args[0], "127.0.0.1:9", "", "conv-1", "hi"},
		{"invalid conv", os.Args[0], "127.0.0.1:9", "tok", "../bad", "hi"},
		{"nul text", os.Args[0], "127.0.0.1:9", "tok", "conv-1", "a\x00b"},
		{"empty text", os.Args[0], "127.0.0.1:9", "tok", "conv-1", "   "},
		{"cmd script", filepath.Join(t.TempDir(), "agy.cmd"), "127.0.0.1:9", "tok", "conv-1", "hi"},
		{"bat script", filepath.Join(t.TempDir(), "agy.bat"), "127.0.0.1:9", "tok", "conv-1", "hi"},
		{"missing bin", filepath.Join(t.TempDir(), "no-such-agy"), "127.0.0.1:9", "tok", "conv-1", "hi"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome, err := sendAgy(ctx, os.Environ(), tc.bin, tc.addr, tc.token, tc.conv, tc.text)
			if outcome != InboxNotSent || err == nil {
				t.Fatalf("got outcome=%v err=%v, want InboxNotSent + error", outcome, err)
			}
			if tc.token != "" && strings.Contains(err.Error(), tc.token) {
				t.Fatalf("error leaked token: %v", err)
			}
		})
	}
}

func TestSendAgySuccessAndCleanEnv(t *testing.T) {
	dump := filepath.Join(t.TempDir(), "dump.json")
	t.Setenv("FEISHU_AGY_TEST_DUMP", dump)
	t.Setenv("FEISHU_AGY_TEST_MODE", "ok")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "stale-conv")
	t.Setenv("ANTIGRAVITY_PROJECT_ID", "stale-proj")
	t.Setenv("ANTIGRAVITY_TRAJECTORY_ID", "stale-traj")
	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", "stale-meta")

	outcome, err := sendAgy(context.Background(), os.Environ(), os.Args[0], "127.0.0.1:45678", "secret-csrf", "conv-target-1", "hello from feishu")
	if outcome != InboxSubmitted || err != nil {
		t.Fatalf("SendAgy = %v, %v", outcome, err)
	}
	data, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Args []string          `json:"args"`
		Env  map[string]string `json:"env"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"agentapi", "send-message", "--", "conv-target-1", "hello from feishu"}
	if strings.Join(got.Args, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("args = %#v, want %#v", got.Args, wantArgs)
	}
	if got.Env["ANTIGRAVITY_LS_ADDRESS"] != "127.0.0.1:45678" || got.Env["ANTIGRAVITY_CSRF_TOKEN"] != "secret-csrf" {
		t.Fatalf("relay env = %#v", got.Env)
	}
	for _, stripped := range []string{"ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_PROJECT_ID", "ANTIGRAVITY_TRAJECTORY_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		if got.Env[stripped] != "" {
			t.Fatalf("inherited %s was not stripped: %q", stripped, got.Env[stripped])
		}
	}
}

func TestSendAgyPostLaunchFailureAndTimeoutAreUncertain(t *testing.T) {
	t.Setenv("FEISHU_AGY_TEST_MODE", "fail")
	outcome, err := sendAgy(context.Background(), os.Environ(), os.Args[0], "127.0.0.1:45678", "secret-csrf-never-leak", "conv-1", "hi")
	if outcome != InboxUncertain || err == nil {
		t.Fatalf("non-zero exit = %v, %v; want InboxUncertain", outcome, err)
	}
	if strings.Contains(err.Error(), "secret-csrf-never-leak") {
		t.Fatalf("error leaked csrf token: %v", err)
	}

	t.Setenv("FEISHU_AGY_TEST_MODE", "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	outcome, err = sendAgy(ctx, os.Environ(), os.Args[0], "127.0.0.1:45678", "secret-csrf-never-leak", "conv-1", "hi")
	if outcome != InboxUncertain || err == nil {
		t.Fatalf("timeout = %v, %v; want InboxUncertain", outcome, err)
	}
}

func TestAgySenderDoesNotInheritServiceEnvironment(t *testing.T) {
	// The fixture exits unsuccessfully and writes a dump only when these
	// service credentials are present in its environment.
	dump := filepath.Join(t.TempDir(), "leaked.json")
	t.Setenv("FEISHU_AGY_TEST_MODE", "fail")
	t.Setenv("FEISHU_AGY_TEST_DUMP", dump)
	sender := NewAgySender(core.Config{AppSecretEnv: "FEISHU_AGY_TEST_MODE", Model: core.ModelConfig{TokenEnv: "FEISHU_AGY_TEST_DUMP"}})
	outcome, err := sender(context.Background(), os.Args[0], "127.0.0.1:45678", "test-token", "conv-1", "hello")
	if outcome != InboxSubmitted || err != nil {
		t.Fatal(outcome, err)
	}
	if _, err := os.Stat(dump); !os.IsNotExist(err) {
		t.Fatal("relay child received service credentials")
	}
}
