package historybackfill

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
)

// slowModel answers after nine minutes, or stops with its context.
type slowModel struct{}

func (slowModel) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	select {
	case <-ctx.Done():
		return "", nil, "", ctx.Err()
	case <-time.After(9 * time.Minute):
		return "{}", nil, "", nil
	}
}

// localSource makes one local AI call per Process.
type localSource struct {
	fakeSource
	gen digest.Generator
}

func (s *localSource) Process(ctx context.Context, _, _ time.Time) (bool, error) {
	ctx = digest.WithSource(aiconsent.WithAdmitted(ctx, "phase:test"), "digest.channel")
	_, _, _, err := s.gen.Generate(ctx, "s", "u", "")
	return err == nil, err
}

// A local call goes on past the Step's budget. A cancel of the cycle must
// still stop it then.
func TestRunner_CancelAfterTheBudgetStopsALocalCall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	cfg.AI.LocalOnly = config.LocalOnlyConfig{Enabled: true, Model: "local-model", Sources: []string{config.LocalOnlySlack}}
	here := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
	}
	gen := localonly.Wrap(cfg, slowModel{}, localonly.Deps{
		Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		CheckLocal: here, CheckOnThisMac: here,
		NewLocal: func(string, string) digest.Generator { return slowModel{} },
	})
	synctest.Test(t, func(t *testing.T) {
		st := &fakeStore{rows: []db.HistoryBackfill{running(1, "slack", 1, 30*day, 0)}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(7*time.Minute, cancel) // the budget is five
		start := time.Now()
		err := newRunner(st, &localSource{fakeSource{kind: "slack", id: 1}, gen}).Step(ctx)
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 7*time.Minute, time.Since(start))
		assert.Zero(t, st.failures)
	})
}
