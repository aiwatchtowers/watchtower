package cmd

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

const (
	slackTicked = "ai:\n  local_only:\n    enabled: true\n    on_battery: true\n    model: local-model\n    sources: [slack]\n"
	switchOff   = "ai:\n  local_only:\n    enabled: false\n    model: local-model\n    sources: [slack]\n"
)

// localOnlyConfig writes yaml as this process's config file, in a home of its
// own, and returns the loaded config and a function that rewrites the file.
func localOnlyConfig(t *testing.T, yaml string) (*config.Config, func(yaml string)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	flagConfig = filepath.Join(home, "config.yaml")
	write := func(yaml string) {
		require.NoError(t, os.WriteFile(flagConfig, []byte("active_workspace: acme\n"+yaml), 0o600))
	}
	write(yaml)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	return cfg, write
}

// slackCall is an owner's call that sees Slack text.
func slackCall() context.Context {
	return digest.WithSource(aiconsent.WithOwnerStarted(context.Background()), "digest.channel")
}

// emptyOllama is a server without models that counts its requests, set in the
// environment as the Ollama address.
func emptyOllama(t *testing.T) *atomic.Int64 {
	t.Helper()
	requests := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return requests
}

// localOllama is a server that holds the model "qwen" on this Mac and answers
// every chat with reply. It returns the number of chats.
func localOllama(t *testing.T, reply string) *atomic.Int64 {
	t.Helper()
	content, err := json.Marshal(reply)
	require.NoError(t, err)
	answers := map[string]string{
		"/api/tags":     `{"models":[{"name":"qwen:latest","model":"qwen:latest"}]}`,
		"/api/show":     `{"details":{"format":"gguf"},"model_info":{"qwen.context_length":131072}}`,
		"/api/generate": `{"done":true,"done_reason":"load"}`,
		"/api/ps":       `{"models":[{"name":"qwen:latest","model":"qwen:latest","context_length":131072}]}`,
		"/v1/chat/completions": `{"choices":[{"message":{"role":"assistant","content":` + string(content) +
			`},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
	}
	chats := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			chats.Add(1)
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return chats
}

func requireLocalWait(t *testing.T, err error) {
	t.Helper()
	var w *localonly.Waiting
	require.ErrorAs(t, err, &w)
	assert.True(t, digest.ProviderDeferred(err))
}

// requireCloud and requireHeld make one call that holds Slack text.
func requireCloud(t *testing.T, gen digest.Generator) {
	t.Helper()
	text, _, _, err := gen.Generate(slackCall(), "s", "u", "")
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)
}

func requireHeld(t *testing.T, gen digest.Generator) {
	t.Helper()
	text, _, _, err := gen.Generate(slackCall(), "s", "u", "")
	requireLocalWait(t, err)
	assert.Empty(t, text)
}

func TestLocalOnlyGenerator_StartedWithTheSwitchOff(t *testing.T) {
	cfg, write := localOnlyConfig(t, switchOff)
	requests := emptyOllama(t)
	gen := digest.ResolveGenerator(context.Background(), routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0))
	requireCloud(t, gen)
	assert.Zero(t, requests.Load())

	write(slackTicked)
	requireHeld(t, gen)
	write(switchOff)
	requireCloud(t, gen)

	// The file was there: once it is gone, nothing says that the switch is off.
	require.NoError(t, os.Remove(flagConfig))
	requireHeld(t, gen)
}

func TestLocalOnlyGenerator_StartedWithoutAConfigFile(t *testing.T) {
	cfg, write := localOnlyConfig(t, switchOff)
	emptyOllama(t)
	flagConfig = filepath.Join(filepath.Dir(flagConfig), "later.yaml")
	gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
	requireCloud(t, gen) // no file is the defaults, as today

	write(slackTicked)
	requireHeld(t, gen)
	require.NoError(t, os.Remove(flagConfig))
	requireHeld(t, gen)
}

// What the guard adds to each cloud call that may hold raw text.
func BenchmarkLocalOnlySettings(b *testing.B) {
	old := flagConfig
	b.Cleanup(func() { flagConfig = old })
	b.Setenv("HOME", b.TempDir())
	flagConfig = filepath.Join(b.TempDir(), "config.yaml")
	if err := os.WriteFile(flagConfig, []byte("active_workspace: acme\n"+slackTicked), 0o600); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := localOnlySettings(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestLocalOnlyGenerator_EveryFactoryIsGuarded(t *testing.T) {
	cfg, _ := localOnlyConfig(t, slackTicked)
	requests := emptyOllama(t) // set after the start: the address is read at the call
	routing := newDaemonRouting(cfg)
	t.Cleanup(routing.pool.Close)
	pooled, closePool := cliPooledGenerator(cfg)
	t.Cleanup(closePool)
	for name, gen := range map[string]digest.Generator{
		"one-off": cliGenerator(cfg), "bounded": cliBoundedGenerator(cfg), "pooled": pooled,
		"daemon": routing, "daemon job": digest.ResolveGenerator(routing.bind(context.Background()), routing),
	} {
		before := requests.Load()
		_, _, _, err := gen.Generate(slackCall(), "s", "u", "")
		requireLocalWait(t, err)
		assert.Greater(t, requests.Load(), before, "%s asks the server the environment names", name)
	}
}

func TestLocalOnlyGenerator_SettingIsReadFromTheFile(t *testing.T) {
	cfg, write := localOnlyConfig(t, slackTicked)
	emptyOllama(t)
	g := localGuard(cfg, &reloadGenerator{provider: "cloud"})
	call := func() (string, error) {
		text, _, _, err := g.Generate(slackCall(), "s", "u", "")
		return text, err
	}
	_, err := call()
	requireLocalWait(t, err)

	write(switchOff)
	text, err := call()
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)

	write("ai: [broken\n")
	_, err = call()
	requireLocalWait(t, err)

	require.NoError(t, os.Remove(flagConfig))
	_, err = call()
	requireLocalWait(t, err)
}

func TestLocalOnlyRouting_RunningJobIsGuardedOnceTheSwitchIsOn(t *testing.T) {
	off, write := localOnlyConfig(t, switchOff)
	emptyOllama(t)
	r := newDaemonRouting(off)
	t.Cleanup(r.pool.Close)
	r.build = func(c *config.Config) digest.Generator {
		return routedGenerator(c, &reloadGenerator{provider: "cloud"}, r.pool, 0)
	}
	r.publish(off)
	job := r.bind(slackCall())
	early := digest.ResolveGenerator(job, r)
	text, _, _, err := r.Generate(job, "s", "u", "")
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)

	write(slackTicked)
	on, err := config.Load(flagConfig)
	require.NoError(t, err)
	r.publish(on)
	for _, gen := range []digest.Generator{r, early} {
		_, _, _, err = gen.Generate(job, "s", "u", "")
		requireLocalWait(t, err)
	}
}

func TestLocalReplySchemas_ReactionCommandBringsItsOwn(t *testing.T) {
	assert.NotContains(t, localCallSchemas(), prompts.ReactionCommand)
	assert.Contains(t, localCallSchemas(), "digest.channel")
}

func TestLocalOnlyMedia_HidesTickedImages(t *testing.T) {
	cfg, write := localOnlyConfig(t, switchOff)
	p := newMediaPipeline(cfg, nil, &reloadGenerator{}, log.New(io.Discard, "", 0))
	assert.Empty(t, p.HiddenParentKinds())

	write(slackTicked)
	slackOnly := p.HiddenParentKinds()
	assert.Contains(t, slackOnly, "slack")

	write("ai: [broken\n")
	assert.Greater(t, len(p.HiddenParentKinds()), len(slackOnly), "an unreadable setting hides every raw kind")
}
