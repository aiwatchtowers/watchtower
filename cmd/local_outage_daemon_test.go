package cmd

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/localonly"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// sendingSection is section with the choice to send.
func sendingSection(sources ...string) string {
	return section(true, sources...) + "    when_unavailable: cloud\n"
}

func stoppedOllama(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return "  ollama_url: " + srv.URL + "\n"
}

// The watch as the daemon gets it: the real settings, check and table.
func TestOutageWatch_CountsInTheDatabase(t *testing.T) {
	server := stoppedOllama(t)
	d, _ := aiLocalFixture(t, server+sendingSection("slack"))
	hubAt := t.TempDir()
	t.Setenv(hub.EnvHubDir, hubAt)
	w := newOutageWatch(d, log.New(testWriter{t}, "", 0))
	now := time.Date(2026, 3, 1, 14, 20, 0, 0, time.UTC)
	w.Now = func() time.Time { return now }
	look := func() (db.LocalOutage, bool) {
		w.Look(context.Background())
		o, ok, err := d.LocalOutage()
		require.NoError(t, err)
		return o, ok
	}

	since := now
	for range 30 {
		_, ok := look()
		require.True(t, ok)
		now = now.Add(time.Minute)
	}
	o, ok := look()
	require.True(t, ok)
	assert.True(t, o.Since.Equal(since))
	opens := func() bool { // for a process that reads its settings now
		ai, err := localOnlySettings()
		require.NoError(t, err)
		return localonly.Outage(o).Open(now, ai.OllamaURL, ai.LocalOnly.Model)
	}
	assert.True(t, opens())
	t.Run("another address in the environment", func(t *testing.T) {
		t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://localhost:1")
		assert.False(t, opens())
	})
	assert.True(t, opens())

	// A link that cannot be read may be the always-on host's.
	require.NoError(t, os.WriteFile(filepath.Join(hubAt, link.StateFileName), []byte("{"), 0o600))
	now = now.Add(time.Minute)
	_, ok = look()
	assert.False(t, ok, "counted on what may be the always-on host")
	require.NoError(t, os.Remove(filepath.Join(hubAt, link.StateFileName)))

	now = now.Add(time.Minute)
	o, ok = look()
	require.True(t, ok)
	assert.True(t, o.Since.Equal(now), "the count begins anew")

	writeAILocalConfig(t, server+section(true, "slack"))
	_, ok = look()
	assert.False(t, ok, "the choice is back to wait")
}

// The daemon looks once a minute and would not see a choice that is taken back
// and made again in between.
func TestAILocalSet_BeginsTheCountAnew(t *testing.T) {
	d, _ := aiLocalFixture(t, stoppedOllama(t)+sendingSection("slack"))
	t.Setenv(hub.EnvHubDir, t.TempDir())
	w := newOutageWatch(d, log.New(testWriter{t}, "", 0))
	now := time.Date(2026, 3, 1, 14, 20, 0, 0, time.UTC)
	w.Now = func() time.Time { return now }
	w.Look(context.Background())
	_, ok, err := d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)

	for _, choice := range []string{"wait", "cloud"} {
		require.True(t, aiLocalSet(t, "--when-unavailable", choice).Saved)
		_, ok, err = d.LocalOutage()
		require.NoError(t, err)
		assert.False(t, ok, choice)
	}
	now = now.Add(time.Minute)
	w.Look(context.Background())
	o, ok, err := d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, o.Since.Equal(now))
}

// The tower's socket and the hub start between the wiring and Daemon.Run.
func TestWireLocalOutage_ClearsAnOldCount(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	now := time.Now()
	require.NoError(t, d.SaveLocalOutage(db.LocalOutage{Since: now.Add(-time.Hour), Seen: now, Server: "http://localhost:1", Model: "qwen"}))
	wireLocalOutage(daemon.New(&config.Config{}), d, log.New(testWriter{t}, "", 0))
	_, ok, err := d.LocalOutage()
	require.NoError(t, err)
	assert.False(t, ok)
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(b []byte) (int, error) {
	w.t.Log(strings.TrimSpace(string(b)))
	return len(b), nil
}

func TestOutageHostWaits(t *testing.T) {
	dir := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, dir)
	assert.False(t, localHostWaits(), "the primary")
	path := filepath.Join(dir, link.StateFileName)
	buf, err := os.ReadFile(path)
	require.NoError(t, err)
	aoh := strings.Replace(string(buf), `"role":"`+link.RolePrimary+`"`, `"role":"`+link.RoleAOH+`"`, 1)
	require.NoError(t, os.WriteFile(path, []byte(aoh), 0o600))
	assert.True(t, localHostWaits(), "the always-on host")
	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	assert.True(t, localHostWaits(), "a link that cannot be read")
	t.Setenv(hub.EnvHubDir, t.TempDir())
	assert.False(t, localHostWaits(), "no link")
}

// Sending is allowed exactly where `ai local set` takes the choice and says
// that ticked data can leave.
func TestOutage_AllowedWhereTheCommandPromisesSending(t *testing.T) {
	const reserve = "  fallback: {provider: codex, enabled: true}\n"
	for name, tc := range map[string]struct {
		ai, env string
		allowed []any
		want    bool
	}{
		"nothing named":                     {"", "", nil, true},
		"file ollama":                       {"  provider: ollama\n", "", nil, false},
		"file ollama, env claude":           {"  provider: ollama\n", "claude", nil, false},
		"file claude, env ollama":           {"  provider: claude\n", "ollama", nil, false},
		"file claude, env codex":            {"  provider: claude\n", "codex", nil, true},
		"file nobody, env claude":           {"  provider: nobody\n", "claude", nil, false},
		"file forbidden, env allowed":       {"  provider: claude\n", "codex", []any{"ollama", "codex"}, false},
		"file allowed, env forbidden":       {"  provider: codex\n", "claude", []any{"ollama", "codex"}, false},
		"main forbidden, reserve on":        {reserve, "", []any{"ollama", "codex"}, false},
		"reserve forbidden":                 {reserve, "", []any{"ollama", "claude"}, true},
		"local AI forbidden":                {"", "", []any{"claude"}, false},
		"file ollama with a reserve, env":   {"  provider: ollama\n" + reserve, "claude", nil, false},
		"file claude, env ollama forbidden": {"  provider: claude\n", "ollama", []any{"claude"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai+section(true, "slack"))
			if tc.env != "" {
				t.Setenv("WATCHTOWER_AI_PROVIDER", tc.env)
			}
			if tc.allowed != nil {
				policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: tc.allowed})
			}
			out, err := runAILocal(t, "set", "--when-unavailable", "cloud")
			assert.Equal(t, tc.want, err == nil && strings.Contains(out, canLeave("Slack")), "the command")

			writeAILocalConfig(t, tc.ai+sendingSection("slack")) // also where the command refused
			ai, err := localOnlySettings()
			assert.Equal(t, tc.want, err == nil && localonly.SendingAllowed(ai), "the count")
		})
	}
}

// runSyncDaemon cannot run in a test, so its body is parsed.
func TestRunSyncDaemon_WiresTheOutageWatch(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	wired := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				id, ok := call.Fun.(*ast.Ident)
				wired = wired || (ok && id.Name == "wireLocalOutage")
			}
			return true
		})
	}
	assert.True(t, wired)
}
