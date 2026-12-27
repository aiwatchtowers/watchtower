package automations_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
	"watchtower/internal/policy/policytest"
)

// openGuard is the guard of On This Mac Only with every source ticked, while
// the local model has been missing for long enough and the owner allowed
// sending. The model answers again once back is set.
type openGuard struct {
	digest.Generator
	back bool
	sent int
}

func newOpenGuard(t *testing.T) *openGuard {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	policytest.Set(t, nil)
	const server = "http://localhost:11434"
	cfg := &config.Config{ActiveWorkspace: "acme"}
	cfg.AI = config.AIConfig{
		Provider: "claude", OllamaURL: server, InFile: &config.AIConfig{Provider: "claude"},
		LocalOnly: config.LocalOnlyConfig{Enabled: true, Model: "local-model", WhenUnavailable: config.LocalOnlyCloud,
			Sources: []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}},
	}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	settings := func() (config.AIConfig, error) { return cfg.AI, nil }
	g := &openGuard{}
	check := func(ctx context.Context, url, model string) (localserver.State, error) {
		if g.back {
			return onThisMac(ctx, url, model)
		}
		return localserver.State{Reachable: true}, nil
	}
	cloud := genFunc(func(ctx context.Context) (string, *digest.Usage, error) {
		if err := localonly.CheckLeaving(ctx, settings, false); err != nil {
			return "", nil, err
		}
		digest.NoteProvider(ctx, "claude")
		if err := digest.CheckSend(ctx); err != nil {
			return "", nil, err
		}
		g.sent++
		return "cloud", nil, nil
	})
	g.Generator = localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings: settings, Schema: func(string) *jsonschema.Schema { return nil },
		Consent: func(context.Context) error { return nil }, Allowed: func() error { return nil },
		OnBattery:  func() (bool, error) { return false, nil },
		CheckLocal: check, CheckLoaded: check, CheckOnThisMac: check,
		NewLocal: func(string, string) digest.Generator {
			return genFunc(func(context.Context) (string, *digest.Usage, error) { return "local", nil, nil })
		},
		HostWaits: func() bool { return false },
		Outage: func(context.Context) (localonly.Outage, bool, error) {
			now := time.Now().Round(0)
			return localonly.Outage{Since: now.Add(-time.Hour), Seen: now, Server: server, Model: "local-model"}, true, nil
		},
		RecordSent: func(context.Context, localonly.SentEntry) error { return nil },
		Logf:       t.Logf,
	})
	return g
}

// llm() makes no plan for the cloud, so a model that is back answers it.
func TestLLM_RunsLocallyWhenTheModelIsBack(t *testing.T) {
	run := func(g *openGuard, want string) {
		t.Helper()
		mustReturn(t, `return llm("a")`, sdkCase{perms: []string{"llm:light"}, backends: &automations.Backends{Generator: g}}, want)
	}
	g := newOpenGuard(t)
	run(g, "cloud")
	g.back = true
	run(g, "local")
	assert.Equal(t, 1, g.sent)
}

// Sending covers the calls of the guard only: the agents of agent() and
// session() get no text of a kept source meanwhile.
func TestAgents_KeptTextStaysWhileSendingIsOpen(t *testing.T) {
	const read = `const s = llm("Sum up: " + JSON.stringify(tool("list_emails"))); `
	t.Run("session", func(t *testing.T) {
		g := newOpenGuard(t)
		d := db.OpenTestDB(t)
		wb, _ := newWorkbench(t, d)
		r, err := automations.ParseRecipe("review", []byte(sessRecipeText([]string{"session:start", "tool:list_emails", "llm:light"}, "",
			read+`return session({prompt: s}).status`)), sessWorkbenchScope(wb))
		require.NoError(t, err)
		reg := fakeTools()
		markRaw(reg)
		reg.Hidden = []string{"email"}
		rep, err := automations.DryRunInMemory(aiconsent.WithAdmitted(context.Background(), "test"), automations.Backends{
			DB: d, Registry: reg, Generator: g, Clock: automationstest.NewFakeClock(exStart),
			Workbench: automations.NewWorkbenchResolver(d, func() string { return "claude" }, func(string) bool { return false }),
		}, r, automations.DryRunOptions{})
		require.NoError(t, err)
		assert.Equal(t, 1, g.sent, "llm() was sent")
		assert.Equal(t, db.RunFailed, rep.Status)
		assert.True(t, strings.Contains(rep.Error, "session(): Email is kept on this Mac"), rep.Error)
	})
	// The runner refuses by what it is told (cmd's
	// TestAutomationAgent_RefusedWhileSendingIsOpen).
	t.Run("agent", func(t *testing.T) {
		g := newOpenGuard(t)
		agent := &automationstest.FakeAgent{}
		f := newExFixture(t, exOpts{backends: func(f *exFixture, b *automations.Backends) {
			rawToolBackends(agent)(f, b)
			b.Generator = g
		}})
		id := f.enqueue(t, f.seedText(t, "raw", rawToolRecipe(read+`agent(s); return 1`), false), db.TriggerManual)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
		assert.Equal(t, 1, g.sent, "llm() was sent")
		reqs := agent.Requests()
		require.Len(t, reqs, 1)
		assert.True(t, slices.Equal(reqs[0].RawSources, []string{"email"}), "%v", reqs[0].RawSources)
	})
}
