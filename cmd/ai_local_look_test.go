package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// slowOllama holds the model "qwen" and does not answer at the paths in
// silent. It returns the paths asked for.
func slowOllama(t *testing.T, silent ...string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if slices.Contains(silent, r.URL.Path) {
			<-release
			return
		}
		_, _ = io.WriteString(w, map[string]string{
			"/api/tags": `{"models":[{"name":"qwen:latest","model":"qwen:latest"}]}`,
			"/api/show": `{"model_info":{"a":1}}`,
			"/api/ps":   `{"models":[]}`,
		}[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paths)
	}
}

func TestAILocalStatus_ReadsTheModelListOnce(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	asked := slowOllama(t)
	st := aiLocalStatus(t)
	assert.Equal(t, "ready", st.State)
	assert.Equal(t, []string{"qwen:latest"}, st.Models)
	assert.Equal(t, []string{"/api/tags", "/api/show", "/api/ps"}, asked())
}

// The guard waits longer than a look, so running out of time says nothing
// about whether work runs.
func TestAILocalStatus_ASlowServerIsNotAStoppedOne(t *testing.T) {
	const slow = "Local server is slow to answer"
	for name, tc := range map[string]struct {
		ai, silent, state, text string
		models                  int
	}{
		"while the model is described": {section(true, "slack"), "/api/show", "server_slow", slow, 1},
		"at the first question":        {section(true, "slack"), "/api/tags", "server_slow", slow, 0},
		"off, no model":                {"", "/api/tags", "off", "Set up a local model to turn this on", 0},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, tc.ai)
			slowOllama(t, tc.silent)
			aiLocalLookLimit = time.Second
			if tc.ai != "" {
				require.NoError(t, d.MarkLocalWaiting("digest.channel", "", time.Now()))
			}
			st := aiLocalStatus(t)
			assert.Equal(t, tc.state, st.State)
			assert.Equal(t, tc.text, st.Text, "no claim that work waits for the server")
			assert.Len(t, st.Models, tc.models)
		})
	}
}

// Policy and battery hold work back whatever the server does.
func TestAILocalStatus_ASlowServerHidesNoOtherReason(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	slowOllama(t, "/api/tags")
	aiLocalLookLimit = 50 * time.Millisecond
	aiLocalDeps.OnBattery = func() (bool, error) { return true, nil }
	assert.Equal(t, "on_battery", aiLocalStatus(t).State)
}

func TestAILocalStatus_TheDatabaseTakesNoTimeFromTheServer(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	slowOllama(t)
	aiLocalLookLimit = time.Second
	aiLocalNow = func() time.Time { // asked for while the database is read
		time.Sleep(1200 * time.Millisecond)
		return time.Now()
	}
	assert.Equal(t, "ready", aiLocalStatus(t).State)
}

// Every control the advice names repairs the file, as the Desktop sends it.
func TestAILocal_AnyChangeRepairsDamagedSettings(t *testing.T) {
	const damaged = "  local_only:\n    enabled: true\n    model: qwen\n    sources: [slack, jira]\n"
	for _, args := range [][]string{
		{"--model", "other"}, {"--server", "http://127.0.0.1:1"}, {"--add-source", "email"},
		{"--remove-source", "slack"}, {"--on-battery=true"}, {"--on-battery=false"},
	} {
		aiLocalFixture(t, damaged)
		localOllama(t, "OK")
		require.Equal(t, "settings_unread", aiLocalStatus(t).State)
		require.True(t, aiLocalSet(t, append([]string{"--enabled=true"}, args...)...).Saved, "%v", args)
		assert.NotEqual(t, "settings_unread", aiLocalStatus(t).State, "%v", args)
		assert.True(t, savedLocalOnly(t).Enabled)
	}
}

func TestAILocalStatus_AdviceForDamagedSettings(t *testing.T) {
	const unread, held = "Watchtower's settings can't be read. ", " All sources stay on this Mac."
	forbid := map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}
	for name, tc := range map[string]struct {
		ai     string
		policy map[string]any
		want   string
	}{
		"a model named": {"  local_only:\n    enabled: true\n    model: qwen\n    sources: [jira]\n", nil,
			unread + "Change any setting below the switch to repair them." + held},
		"no model": {"  local_only:\n    enabled: true\n    sources: [slack]\n", nil,
			unread + "Choose a model to repair them, or turn the switch off." + held},
		"forbidden, so no control repairs them": {"  local_only:\n    enabled: true\n    model: qwen\n    sources: [jira]\n", forbid,
			unread + "Local AI is turned off by your organization." + held},
		"lost, a model named": {"  local_only:\n    model: qwen\n    sources: [slack]\n", nil,
			unread + "Change any setting below the switch to repair them." + held},
		"lost, no model": {"", nil,
			unread + "Choose a model to repair them, or turn the switch off." + held},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			localOllama(t, "OK")
			policytest.Set(t, tc.policy)
			markOn(t)
			st := aiLocalStatus(t)
			assert.Equal(t, "settings_unread", st.State)
			assert.Equal(t, tc.want, st.Text)
		})
	}
}

func TestAILocalStatus_DamagedWithoutAModelNamesTheReason(t *testing.T) {
	const choose = "Watchtower's settings can't be read. Choose a model to repair them, or turn the switch off. "
	aiLocalFixture(t, "  local_only:\n    enabled: true\n    sources: [slack]\n")
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1")
	assert.Equal(t, choose+"Local server isn't running. All sources stay on this Mac.", aiLocalStatus(t).Text)
	hangingServer(t)
	aiLocalLookLimit = 50 * time.Millisecond
	assert.Equal(t, choose+"Local server is slow to answer. All sources stay on this Mac.", aiLocalStatus(t).Text)
}
