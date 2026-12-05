package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/sean2077/feishu-bot/internal/config"
	"github.com/sean2077/feishu-bot/internal/core"
)

func TestNativeOnlyDoctorAndDaemonCredentials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local CLI fixture uses a POSIX shell")
	}
	for _, h := range []string{"codex", "agy"} {
		c := config.Defaults()
		c.DataDir = t.TempDir()
		c.AppSecretEnv = "GATEWAY_ONLY_SECRET"
		c.AppID = "cli_deployed"
		c.TenantID = "tenant_deployed"
		c.Model.TokenEnv = "UNSET_CLAUDE_TOKEN"
		c.Projects = []core.Project{{ID: "p", Maintainers: []string{"owner"}, DefaultHarness: h}}
		c.DMs = []core.DM{{UserID: "owner", ProjectID: "p"}}
		bin := filepath.Join(c.DataDir, h)
		c.Runtime.CodexExecutable = bin
		c.Runtime.AgyExecutable = bin
		t.Setenv(c.AppSecretEnv, "gateway-credential")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ -z \"$GATEWAY_ONLY_SECRET\" ] && [ \"$2\" = --help ] && echo \"$1\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		r := RunDoctor(context.Background(), c, true, false)
		if !r.Ready || r.Native.Status != "not_configured" || r.Verification["nativeExecutable"] != "passed" || r.Verification["model"] != "not_applicable" {
			t.Fatalf("%s: %+v", h, r)
		}
		data, missing, err := buildEnvFile(c)
		if err != nil || len(missing) != 0 {
			t.Fatal(err, missing)
		}
		vals, err := parseEnvFile(data)
		if err != nil || vals[c.AppSecretEnv] == "" || vals[c.Model.TokenEnv] != "" {
			t.Fatal("wrong daemon credentials", err)
		}
	}
}
