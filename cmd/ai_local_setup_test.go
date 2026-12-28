package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// otherOllama holds the model "other" and answers its chats. It returns the
// bodies of the requests so far.
func otherOllama(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.URL.Path+" "+string(body))
		mu.Unlock()
		if r.URL.Path == "/api/show" && !strings.Contains(string(body), `"other"`) {
			noSuchModel(w)
			return
		}
		_, _ = io.WriteString(w, map[string]string{
			"/api/tags":     `{"models":[{"name":"other:latest","model":"other:latest"}]}`,
			"/api/show":     `{"details":{"format":"gguf"},"model_info":{"other.context_length":131072}}`,
			"/api/generate": `{"done":true,"done_reason":"load"}`,
			"/api/ps":       `{"models":[{"name":"other:latest","model":"other:latest","context_length":65536}]}`,
			"/v1/chat/completions": `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		}[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

func testLocalModel(t *testing.T, args ...string) aiLocalTestJSON {
	t.Helper()
	out, err := runAILocal(t, append([]string{"test", "--json"}, args...)...)
	require.NoError(t, err)
	var got aiLocalTestJSON
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

func TestAILocalTest_ModelFlagSavesNothing(t *testing.T) {
	for name, ai := range map[string]string{
		"another model saved": section(true, "slack"),
		"switch off":          section(false),
		"no model saved":      "",
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, ai)
			asked := otherOllama(t)
			before := configText(t)
			got := testLocalModel(t, "--model", " other ")
			assert.True(t, got.OK, got.Text)
			assert.Equal(t, 65536, got.ContextTokens)
			assert.Equal(t, before, configText(t))
			assert.Equal(t, name == "another model saved", config.LocalOnlyMarked(flagConfig), "only a saved switch that is on has the marker")

			chats := slices.DeleteFunc(asked(), func(b string) bool { return !strings.HasPrefix(b, "/v1/chat/completions ") })
			require.Len(t, chats, 1)
			assert.Contains(t, chats[0], `"model":"other"`)
			assert.NotContains(t, strings.Join(asked(), "\n"), "qwen")
		})
	}
	t.Run("the next test is of the saved model again", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		otherOllama(t)
		require.True(t, testLocalModel(t, "--model", "other").OK)
		assert.Equal(t, "Model isn't installed", testLocalModel(t).Text)
	})
	t.Run("an empty name is no model", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		asked := otherOllama(t)
		assert.Equal(t, "Choose a local model first", testLocalModel(t, "--model", "").Text)
		assert.Empty(t, asked())
	})
}

// The flag names a model and nothing else: the other rules are the saved ones.
func TestAILocalTest_ModelFlagKeepsTheOtherRules(t *testing.T) {
	t.Run("battery", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		asked := otherOllama(t)
		aiLocalDeps.OnBattery = func() (bool, error) { return true, nil }
		assert.Equal(t, "Waiting for power", testLocalModel(t, "--model", "other").Text)
		assert.Empty(t, asked())
		writeAILocalConfig(t, section(true, "slack")+"    on_battery: true\n")
		assert.True(t, testLocalModel(t, "--model", "other").OK)
	})
	t.Run("policy", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		asked := otherOllama(t)
		policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}})
		assert.Equal(t, aiLocalTestJSON{Text: "Local AI is turned off by your organization", Reason: "policy"}, testLocalModel(t, "--model", "other"))
		assert.Empty(t, asked())
	})
	t.Run("a server elsewhere", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack")+"  ollama_url: http://192.0.2.1:11434\n")
		assert.Equal(t, aiLocalTestJSON{Text: "Server or model isn't on this Mac", Reason: "not_this_mac"}, testLocalModel(t, "--model", "other"))
	})
	t.Run("a model in the cloud", func(t *testing.T) {
		aiLocalFixture(t, section(true, "slack"))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/tags", r.URL.Path)
			_, _ = io.WriteString(w, `{"models":[{"name":"big:cloud","model":"big:cloud"}]}`)
		}))
		t.Cleanup(srv.Close)
		t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
		assert.Equal(t, "Server or model isn't on this Mac", testLocalModel(t, "--model", "big:cloud").Text)
	})
}

// holdModelLock takes a lock of the local model as another call does.
func holdModelLock(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Dir((&config.Config{ActiveWorkspace: "acme"}).WorkspaceDir())
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, name))
	require.NoError(t, err)
	require.True(t, ok)
	t.Cleanup(unlock)
}

func TestAILocalTest_Reason(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*testing.T)
		want    aiLocalTestJSON
	}{
		"battery": {func(t *testing.T) {
			localOllama(t, "OK")
			aiLocalDeps.OnBattery = func() (bool, error) { return true, nil }
		}, aiLocalTestJSON{Text: "Waiting for power", Reason: "on_battery"}},
		"context too small": {func(t *testing.T) {
			localOllama(t, "OK")
			aiLocalDeps.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 8192}, nil
			}
		}, aiLocalTestJSON{Text: "Local model's context is too small", ContextTokens: 8192, Reason: "context_too_small"}},
		"no answer in time": {func(t *testing.T) {
			slowOllama(t, "/api/generate")
			aiLocalTestLimit = 200 * time.Millisecond
		}, aiLocalTestJSON{Text: "The test took too long and was stopped", Reason: "timed_out"}},
		"behind a running call": {func(t *testing.T) {
			localOllama(t, "OK")
			holdModelLock(t, "ai-local.lock")
			aiLocalTestLimit = 200 * time.Millisecond
		}, aiLocalTestJSON{Text: "The local model is busy", ContextTokens: 131072, Reason: "busy"}},
		"behind another button": {func(t *testing.T) {
			localOllama(t, "OK")
			holdModelLock(t, "ai-local-owner.lock")
			aiLocalTestLimit = 200 * time.Millisecond
		}, aiLocalTestJSON{Text: "The local model is busy", Reason: "busy"}},
		"no answer to the prompt": {func(t *testing.T) {
			aiLocalDeps.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 65536}, nil
			}
			slowOllama(t, "/v1/chat/completions")
			aiLocalTestLimit = 200 * time.Millisecond
		}, aiLocalTestJSON{Text: "The test took too long and was stopped", ContextTokens: 65536, Reason: "timed_out"}},
		"server refused": {func(t *testing.T) {
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1")
		}, aiLocalTestJSON{Text: "Local server isn't running", Reason: "server_down"}},
		"settings can't be read": {func(t *testing.T) {
			writeAILocalConfig(t, section(true, "jira"))
		}, aiLocalTestJSON{Text: "Watchtower's settings can't be read", Reason: "settings_unread"}},
		"passed": {func(t *testing.T) { localOllama(t, "OK") },
			aiLocalTestJSON{OK: true, Text: "Ready", ContextTokens: 131072}},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(true, "slack"))
			tc.prepare(t)
			assert.Equal(t, tc.want, testLocalModel(t, "--model", "qwen"))
		})
	}
}

func TestAILocalStatus_NoModelYet(t *testing.T) {
	const setUp, choose = "Set up a local model to turn this on", "Choose a local model to turn this on"
	noModel := strings.Replace(section(true, "slack"), "    model: qwen\n", "", 1)
	for name, tc := range map[string]struct {
		ai          string
		server      func(*testing.T)
		forbidden   bool
		state, text string
	}{
		"Ollama lists nothing":       {"", func(t *testing.T) { pullOllama(t, "", "") }, false, "off", setUp},
		"Ollama does not run":        {"", func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }, false, "off", setUp},
		"only a cloud model":         {"", func(t *testing.T) { pullOllama(t, "", `{"name":"big:cloud"}`) }, false, "off", setUp},
		"models to choose from":      {"", func(t *testing.T) { localOllama(t, "OK") }, false, "off", choose},
		"a model chosen":             {section(false), func(t *testing.T) { emptyOllama(t) }, false, "off", ""},
		"the organization forbids":   {"", func(t *testing.T) { localOllama(t, "OK") }, true, "managed", "Managed by your organization"},
		"on, a model chosen":         {section(true, "slack"), func(t *testing.T) { emptyOllama(t) }, false, "server_invalid", "Local server gives no valid answer"},
		"on without a model, broken": {noModel, func(t *testing.T) { emptyOllama(t) }, false, "settings_unread", "Watchtower's settings can't be read. Choose a model to repair them, or turn the switch off. Local server gives no valid answer. All sources stay on this Mac."},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			tc.server(t)
			if tc.forbidden {
				policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}})
			}
			st := aiLocalStatus(t)
			assert.Equal(t, tc.state, st.State)
			assert.Equal(t, tc.text, st.Text)
		})
	}
}

func TestAILocalStatus_Download(t *testing.T) {
	const id = "0123456789abcdef"
	pull := func(state, message, kind string) string {
		return `{"id":"` + id + `","model":"` + museTag + `","state":"` + state + `","done":8000000000,"total":19000000000,` +
			`"error":"` + message + `","error_kind":"` + kind + `"}`
	}
	shown := func(state, message, kind string) string {
		return `{"id":"` + id + `","model":"` + museTag + `","name":"Muse Glimmer 1.5","state":"` + state +
			`","done":8000000000,"total":19000000000,"error":"` + message + `","error_kind":"` + kind + `"}`
	}
	for name, tc := range map[string]struct {
		file string // "" is none
		live bool
		want string
	}{
		"none":                  {"", false, "null"},
		"running":               {pull("running", "", ""), true, shown("running", "", "")},
		"stopped":               {pull("running", "", ""), false, shown("stopped", "", "")},
		"failed":                {pull("failed", "no space left on device", "other"), false, shown("failed", "no space left on device", "other")},
		"done":                  {pull("done", "", ""), false, "null"},
		"cancelled":             {pull("cancelled", "", ""), false, "null"},
		"damaged":               {`{"id":`, false, "null"},
		"no longer in the list": {strings.Replace(pull("running", "", ""), museTag, "gone:1b", 1), false, strings.NewReplacer(museTag, "gone:1b", "Muse Glimmer 1.5", "gone:1b").Replace(shown("stopped", "", ""))},
		"more than all": {strings.Replace(pull("running", "", ""), "8000000000", "20000000000", 1), false,
			strings.Replace(shown("stopped", "", ""), "8000000000", "19000000000", 1)},
		"all not known": {strings.Replace(pull("running", "", ""), "19000000000", "0", 1), false,
			strings.Replace(shown("stopped", "", ""), "19000000000", "0", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(true, "slack"))
			localOllama(t, "OK")
			dir := filepath.Dir(flagConfig)
			if tc.file != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ai-local-pull.json"), []byte(tc.file), 0o600))
			}
			if tc.live {
				unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, "ai-local-pull.lock"))
				require.NoError(t, err)
				require.True(t, ok)
				t.Cleanup(unlock)
			}
			out, err := runAILocal(t, "status", "--json")
			require.NoError(t, err)
			var wire map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(out), &wire))
			require.Contains(t, wire, "download")
			assert.JSONEq(t, tc.want, string(wire["download"]))
			assert.JSONEq(t, `"ready"`, string(wire["state"]), "a download changes nothing for the saved model")
		})
	}
}

// Settings that cannot be read hide neither the download nor the names.
func TestAILocalStatus_SetupFieldsWithUnreadableSettings(t *testing.T) {
	aiLocalFixture(t, "  local_only:\n    enabled: true\n    model: qwen\n    sources: [jira]\n")
	localOllama(t, "OK")
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(flagConfig), "ai-local-pull.json"),
		[]byte(`{"id":"0123456789abcdef","model":"`+museTag+`","state":"running"}`), 0o600))
	st := aiLocalStatus(t)
	assert.Equal(t, "settings_unread", st.State)
	require.NotNil(t, st.Download)
	assert.Equal(t, "stopped", st.Download.State)
	assert.NotEmpty(t, st.ModelNames)
}

func TestAILocalStatus_FieldsForTheApp(t *testing.T) {
	aiLocalFixture(t, "")
	localOllama(t, "OK")
	out, err := runAILocal(t, "status", "--json")
	require.NoError(t, err)
	var wire map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &wire))
	for _, field := range []string{"state", "text", "waiting_since", "waiting_text", "held_images", "skipped_week", "models",
		"enabled", "sources", "model", "server", "on_battery", "allowed", "work_error", "download", "model_names",
		"when_unavailable", "cloud_allowed", "cloud_capable", "cloud_from", "sending", "sent_week", "host_waits"} {
		assert.Contains(t, wire, field)
	}
	assert.JSONEq(t, `{"muse-glimmer-1.5:30b":"Muse Glimmer 1.5","qwen4:35b-a3b-nvfp4":"Qwen 4 35B"}`, string(wire["model_names"]))
}
