package native

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
)

// A mock HTTP endpoint only controls model requests. The real agy process
// may also contact other services independently of its proxy configuration.
func loopbackOnly(interfaces []net.Interface) bool {
	hasLoopback := false
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback == 0 {
			return false
		}
		hasLoopback = true
	}
	return hasLoopback
}

func requireAgyTestNetwork(t *testing.T) {
	t.Helper()
	const guidance = "run the agy fixture in a Linux container with --network none or an isolated network namespace with only loopback up"
	if runtime.GOOS != "linux" {
		t.Skip(guidance)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Skipf("cannot verify network isolation: %v; %s", err, guidance)
	}
	if !loopbackOnly(interfaces) {
		t.Skip(guidance)
	}
}

func TestAgyFixtureLoopbackOnly(t *testing.T) {
	up := net.FlagUp
	loop := net.FlagLoopback
	for _, tc := range []struct {
		name  string
		flags []net.Flags
		want  bool
	}{
		{"loopback", []net.Flags{up | loop}, true},
		{"inactive external interface", []net.Flags{up | loop, net.FlagBroadcast}, true},
		{"active external interface", []net.Flags{up | loop, up | net.FlagPointToPoint}, false},
		{"loopback down", []net.Flags{loop}, false},
		{"only external", []net.Flags{up}, false},
		{"no interfaces", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ifaces []net.Interface
			for _, flags := range tc.flags {
				ifaces = append(ifaces, net.Interface{Flags: flags})
			}
			if got := loopbackOnly(ifaces); got != tc.want {
				t.Errorf("loopbackOnly(%v) = %v, want %v", tc.flags, got, tc.want)
			}
		})
	}
}

// Set CODEX_NATIVE_PATH or AGY_NATIVE_PATH to opt in. Both the CLI profile
// and the model endpoint are test-owned: a user account is never needed.
func TestRealManagedHarnessContract(t *testing.T) {
	for _, harness := range []string{"codex", "agy"} {
		t.Run(harness, func(t *testing.T) {
			executable := os.Getenv(strings.ToUpper(harness) + "_NATIVE_PATH")
			if executable == "" {
				t.Skip("native executable path is not configured")
			}
			if harness == "agy" {
				requireAgyTestNetwork(t)
			}
			f := newFixture(t)
			f.session.Harness = harness
			f.config.Runtime.CodexExecutable = executable
			f.config.Runtime.AgyExecutable = executable
			f.workspace.ConfigDir = filepath.Join(f.workspace.Home, ".codex")
			if harness == "agy" {
				f.workspace.ConfigDir = filepath.Join(f.workspace.Home, ".gemini", "antigravity-cli")
			}
			if err := os.MkdirAll(f.workspace.ConfigDir, 0700); err != nil {
				t.Fatal(err)
			}
			var gotPrompt, gotHistory, gotModel atomic.Bool
			var expectedModel atomic.Value
			expectedModel.Store("")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
				if err != nil {
					t.Error(err)
				}
				if expected := expectedModel.Load().(string); expected != "" {
					var request struct{ Model string }
					_ = json.Unmarshal(body, &request)
					if request.Model == expected || strings.Contains(r.URL.Path, "/models/"+expected+":") {
						gotModel.Store(true)
					}
				}
				if strings.Contains(string(body), "managed protocol fixture") {
					gotPrompt.Store(true)
				}
				// On a fresh CLI process, the second model request must contain
				// the prior response or the provider's explicit continuation ID.
				if strings.Contains(string(body), "after resume") && (strings.Contains(string(body), "fixture response") || strings.Contains(string(body), "resp-fixture")) {
					gotHistory.Store(true)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch {
				case strings.HasSuffix(r.URL.Path, "/responses"):
					answer := "fixture response"
					msg := args{"type": "message", "id": "msg-fixture", "role": "assistant", "phase": "final_answer", "content": []args{{"type": "output_text", "text": answer}}}
					for _, event := range []args{
						{"type": "response.created", "response": args{"id": "resp-fixture"}},
						{"type": "response.output_item.added", "item": args{"type": "message", "id": "msg-fixture", "role": "assistant", "content": []args{}}},
						{"type": "response.output_text.delta", "delta": answer, "item_id": "msg-fixture", "output_index": 0, "content_index": 0},
						{"type": "response.output_item.done", "item": msg},
						{"type": "response.completed", "response": args{"id": "resp-fixture", "status": "completed", "output": []args{msg}, "usage": args{"input_tokens": 20, "output_tokens": 2, "total_tokens": 22}}},
					} {
						data, _ := json.Marshal(event)
						fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
					}
				case strings.Contains(r.URL.Path, ":streamGenerateContent"):
					fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"fixture response\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":2,\"totalTokenCount\":22}}\n\n")
				default:
					t.Logf("unhandled offline provider endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			f.config.Projects[0].Env = map[string]string{"HTTP_PROXY": "http://127.0.0.1:1", "HTTPS_PROXY": "http://127.0.0.1:1", "ALL_PROXY": "http://127.0.0.1:1", "NO_PROXY": "127.0.0.1,localhost"}
			if harness == "codex" {
				// This fixture has no project instructions or commands. Avoid
				// starting an instruction-discovery filesystem sandbox merely to
				// read an empty directory inside a containerized CI runner.
				body := "project_doc_max_bytes = 0\nmodel_provider = \"fixture\"\nmodel = \"gpt-5.4\"\n[analytics]\nenabled = false\n[model_providers.fixture]\nname = \"Local fixture\"\nbase_url = \"" + server.URL + "/v1\"\nwire_api = \"responses\"\n"
				if err := os.WriteFile(filepath.Join(f.workspace.ConfigDir, "config.toml"), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(f.workspace.ConfigDir, "settings.json"), []byte(`{"modelProvider":"gemini","agentMode":"accept-edits","telemetryEnabled":false}`), 0600); err != nil {
					t.Fatal(err)
				}
				f.config.Projects[0].Env["GEMINI_API_KEY"] = "offline-test-placeholder"
				f.config.Projects[0].Env["GOOGLE_GEMINI_BASE_URL"] = server.URL
			}
			start := func() {
				if harness == "agy" {
					requireAgyTestNetwork(t)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				t.Cleanup(cancel)
				w, err := NewHarnessWorker(ctx, f.config, core.Room{ProjectID: "p"}, f.session, f.workspace, func(ev core.WorkerEvent) {
					f.mu.Lock()
					f.all = append(f.all, ev)
					f.mu.Unlock()
					f.events <- ev
				})
				if err != nil {
					t.Fatal(err)
				}
				f.worker = w
			}
			start()
			first := f.event("ready")
			selector := f.worker.(core.NativeModelSelector)
			options, err := selector.NativeModels(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			chosen := ""
			for _, id := range options.IDs {
				if id != options.Current {
					chosen = id
					break
				}
			}
			if chosen == "" || options.Current == "" {
				t.Fatalf("native CLI did not offer an alternate model: %+v", options)
			}
			if err := selector.SelectNativeModel(context.Background(), chosen); err != nil {
				t.Fatal(err)
			}
			selected, err := selector.NativeModels(context.Background())
			if err != nil || selected.Current != chosen {
				t.Fatalf("model selection %q: %+v %v", chosen, selected, err)
			}
			expectedModel.Store(chosen)
			d := f.send("managed protocol fixture")
			f.event("accepted")
			idle := f.wait(func(e core.WorkerEvent) bool { return e.Type == "activity" && e.State == "idle" })
			if idle.Background == nil || *idle.Background != 0 {
				t.Fatal("completed text-only turn did not report a reclaimable idle boundary")
			}
			result := f.event("result")
			if !gotModel.Load() || !gotPrompt.Load() || result.UUID != d.UUID || !result.Success || !strings.Contains(result.Text, "fixture response") {
				t.Fatalf("selected model %q arrived=%v, prompt=%v, result=%+v", chosen, gotModel.Load(), gotPrompt.Load(), result)
			}
			if err := f.worker.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := f.worker.(core.WorkerEvents).WaitEvents(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.session.CCID = first.CCID
			f.session.HarnessModel = chosen
			gotModel.Store(false)
			start()
			if resumed := f.event("ready"); resumed.CCID != first.CCID {
				t.Fatalf("resume changed ID %q to %q", first.CCID, resumed.CCID)
			}
			d = f.send("managed protocol fixture after resume")
			result = f.event("result")
			if !gotModel.Load() || !result.Success || !gotHistory.Load() || result.UUID != d.UUID || !strings.Contains(result.Text, "fixture response") {
				t.Fatalf("resumed turn (prior history=%v model=%v): %+v", gotHistory.Load(), gotModel.Load(), result)
			}
		})
	}
}
