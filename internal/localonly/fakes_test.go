package localonly

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/llmusage"
	"watchtower/internal/providerrouting"
)

// fakeGen is a generator that records the tag of each call. on, when set,
// answers instead of reply.
type fakeGen struct {
	mu    sync.Mutex
	calls []string
	ctxs  []context.Context
	reply string
	on    func(ctx context.Context, n int, user string) (string, error)
}

func (g *fakeGen) Generate(ctx context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	tag, _ := digest.SourceFromContext(ctx)
	g.mu.Lock()
	g.calls = append(g.calls, tag)
	g.ctxs = append(g.ctxs, ctx)
	n := len(g.calls)
	g.mu.Unlock()
	usage := &digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 1}}
	if g.on == nil {
		return g.reply, usage, "", nil
	}
	text, err := g.on(ctx, n, user)
	return text, usage, "", err
}

func (g *fakeGen) tags() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

// cloudGen also takes images.
type cloudGen struct{ fakeGen }

func (g *cloudGen) GenerateWithImage(ctx context.Context, s, u, _, _ string) (string, *digest.Usage, error) {
	text, usage, _, err := g.Generate(ctx, s, u, "")
	return text, usage, err
}

// routedCloud has the quota router's preflight; wait makes both the preflight
// and the call defer.
type routedCloud struct {
	cloudGen
	wait       error
	preflights int
}

func newRoutedCloud(outOfQuota bool) *routedCloud {
	c := &routedCloud{}
	c.reply = "cloud"
	if outOfQuota {
		c.wait = &providerrouting.Deferred{Provider: "claude"}
		c.on = func(context.Context, int, string) (string, error) { return "", c.wait }
	}
	return c
}

func (c *routedCloud) RoutingPreflight(context.Context) error {
	c.preflights++
	return c.wait
}

// rig is a guard with fakes on both sides; everything works until a test
// changes it.
type rig struct {
	t       *testing.T
	cfg     *config.Config
	setting config.AIConfig // what the next call reads
	readErr error
	state   localserver.State
	local   *fakeGen
	cloud   *cloudGen
	d       Deps
	checks  recorder // CheckLocal and CheckOnThisMac calls, in order
}

func newRig(t *testing.T, ticked ...string) *rig {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	r := &rig{t: t, cfg: &config.Config{ActiveWorkspace: "acme"},
		state: localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000},
		local: &fakeGen{reply: `{"text":"local"}`}, cloud: &cloudGen{fakeGen{reply: "cloud"}}}
	require.NoError(t, os.MkdirAll(r.cfg.WorkspaceDir(), 0o700))
	r.cfg.AI.OllamaURL = "http://localhost:11434"
	r.cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: true, Sources: ticked, Model: "local-model"}
	r.setting = r.cfg.AI
	check := func(name string) func(context.Context, string, string) (localserver.State, error) {
		return func(context.Context, string, string) (localserver.State, error) {
			r.checks.add(name)
			return r.state, nil
		}
	}
	r.d = Deps{
		Settings:       func() (config.AIConfig, error) { return r.setting, r.readErr },
		Schema:         func(string) *jsonschema.Schema { return textSchema() },
		Consent:        func(context.Context) error { return nil },
		Allowed:        func() error { return nil },
		OnBattery:      func() (bool, error) { return false, nil },
		CheckLocal:     check("load"),
		CheckLoaded:    check("look"),
		CheckOnThisMac: check("light"),
		NewLocal:       func(string, string) digest.Generator { return r.local },
		Logf:           t.Logf,
	}
	return r
}

func textSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Required: []string{"text"},
		Properties: map[string]*jsonschema.Schema{"text": {Type: "string"}}}
}

func (r *rig) wrap() digest.Generator { return Wrap(r.cfg, r.cloud, r.d) }

// lockPath is where every workspace finds the lock.
func (r *rig) lockPath(name string) string {
	return filepath.Join(filepath.Dir(r.cfg.WorkspaceDir()), name)
}

// background is a context of admitted background work, tagged tag.
func background(tag string) context.Context {
	return digest.WithSource(aiconsent.WithAdmitted(context.Background(), "phase:test"), tag)
}

func button(tag string) context.Context {
	return digest.WithSource(aiconsent.WithOwnerStarted(context.Background()), tag)
}

func call(ctx context.Context, g digest.Generator) (string, error) {
	text, _, _, err := g.Generate(ctx, "system", "user", "")
	return text, err
}
