package simtest_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/simtest"
	"watchtower/internal/briefing"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/llmusage"
	"watchtower/internal/localonly"
)

// On This Mac Only with an always-on host: the Mac ticks a source, goes to
// sleep, and the Pi works with the setting the config record brought it.

const (
	localYAML = "active_workspace: acme\ndigest:\n  enabled: true\n  min_messages: 1\nbriefing:\n  enabled: true\n"
	keepSlack = "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: [slack]\n"
	keepEmail = "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: [email]\n"
	keepOff   = "ai:\n  local_only:\n    enabled: false\n    model: local-model\n    sources: [slack]\n"
)

const digestAnswer = `{"summary":"the release is on","topics":[{"title":"t","summary":"s","decisions":[],"action_items":[],"situations":[],"key_messages":[]}]}`

// tagGen answers every call of these tests and records the tags.
type tagGen struct{ tags []string }

func (g *tagGen) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	tag, _ := digest.SourceFromContext(ctx)
	g.tags = append(g.tags, tag)
	reply := briefingAnswer
	switch tag {
	case "digest.channel":
		reply = digestAnswer
	case "digest.channel_batch":
		reply = `[{"channel_id":"1:C1",` + digestAnswer[1:] + `]`
	case "ideas.digest_email":
		reply = `{"topics":[]}`
	case "ideas.consolidate":
		reply = `{"ops":[]}`
	case "memory.extract_email_episodes", "memory.extract_episodes":
		reply = `{"items":[]}`
	}
	return reply, &digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 1}}, "", nil
}

// localWorld is a gate whose hosts call their models through the guard.
type localWorld struct {
	*gate
	cloud, local map[string]*tagGen
	model        map[string]bool // host id → it has the local model
}

func newLocalWorld(t *testing.T, setting string) *localWorld {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	w := &localWorld{gate: newGate(t, time.Now().Add(-25*time.Hour)), model: map[string]bool{mac: true},
		cloud: map[string]*tagGen{mac: {}, pi: {}}, local: map[string]*tagGen{mac: {}, pi: {}}}
	w.settings(setting)
	require.NoError(t, os.WriteFile(w.cfg[pi], []byte("active_workspace: acme\n"+piYAML), 0o600))
	w.gate.mac.Tick()
	w.gate.pi.Tick()
	w.pass(w.gate.mac, w.gate.pi)
	require.True(t, w.gate.mac.Phase(func(*sql.DB) {
		d := w.gate.mac.DB
		exec(t, d, `INSERT INTO users (id, name) VALUES ('1:UA', 'owner'), ('1:UB', 'bob')`)
		exec(t, d, `INSERT INTO channels (id, name, type) VALUES ('1:C1', 'release', 'public')`)
		for i := range 6 {
			ts := fmt.Sprintf("%d.%06d", time.Now().Add(-time.Hour).Unix()+int64(i), i)
			exec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', ?, '1:UB', ?)`, ts, fmt.Sprintf("raw text %d", i))
		}
		exec(t, d, `INSERT INTO targets (text, period_start, period_end, status) VALUES ('ship it', ?, ?, 'todo')`, day1, day1)
	}))
	w.pass(w.gate.mac, w.gate.pi)
	return w
}

// settings writes the Mac's config.yaml.
func (w *localWorld) settings(localOnly string) {
	require.NoError(w.t, os.WriteFile(w.cfg[mac], []byte(localYAML+localOnly), 0o600))
}

// night puts the Mac to sleep until the Pi holds the lease.
func (w *localWorld) night() {
	w.pass(w.gate.pi)
	_, held := w.gate.pi.Host.HeldNow()
	require.True(w.t, held, "the Pi took the lease")
}

// morning wakes the Mac until it holds the lease again.
func (w *localWorld) morning() {
	w.pass(w.gate.pi, w.gate.mac)
	_, held := w.gate.mac.Host.HeldNow()
	require.True(w.t, held, "the Mac took the lease back")
}

// guarded is the host's models behind the guard, which reads the host's own
// config.yaml.
func (w *localWorld) guarded(cfg *config.Config, id string) digest.Generator {
	state := func(context.Context, string, string) (localserver.State, error) {
		has := w.model[id]
		return localserver.State{Reachable: has, Installed: has, OnThisMac: has, ContextTokens: 64_000}, nil
	}
	return localonly.Wrap(cfg, w.cloud[id], localonly.Deps{
		Settings: func() (config.AIConfig, error) {
			now, err := config.Load(w.cfg[id])
			if err != nil {
				return config.AIConfig{}, err
			}
			return now.AI, nil
		},
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		OnBattery:  func() (bool, error) { return false, nil },
		CheckLocal: state, CheckLoaded: state, CheckOnThisMac: state,
		NewLocal: func(string, string) digest.Generator { return w.local[id] },
	})
}

// work runs the digest and the briefing on n, with its own config.yaml and
// its own models, and returns their errors.
func (w *localWorld) work(n *simtest.Node, id string) (digestErr, briefingErr error) {
	w.t.Helper()
	cfg, err := config.Load(w.cfg[id])
	require.NoError(w.t, err)
	gen := w.guarded(cfg, id)
	require.True(w.t, n.Phase(func(*sql.DB) {
		_, _, digestErr = digest.New(n.Store, cfg, gen, w.logger).RunChannelDigestsOnly(w.t.Context())
		_, briefingErr = briefing.New(n.Store, cfg, gen, w.logger).RunForDate(w.t.Context(), day1)
	}), "%s holds the lease", id)
	n.Tick()
	return digestErr, briefingErr
}

func (w *localWorld) made(n *simtest.Node) (digests, briefings string) {
	return one(w.t, n.DB, `SELECT COUNT(*) FROM digests WHERE type = 'channel'`), one(w.t, n.DB, `SELECT COUNT(*) FROM briefings`)
}

// The Pi has no local model: the work on ticked text waits there, and nothing
// it hands back tells the Mac that the work is done.
func TestAOHLocalOnly_HostWithoutTheModelLeavesTheWorkToTheMac(t *testing.T) {
	w := newLocalWorld(t, keepSlack)
	before := state(t, w.gate.mac.DB, stateVerbatim)
	w.night()
	for range 4 { // more often than any limit of attempts
		digestErr, briefingErr := w.work(w.gate.pi, pi)
		assert.True(t, digest.ProviderDeferred(digestErr), "%v", digestErr)
		assert.True(t, digest.ProviderDeferred(briefingErr), "%v", briefingErr)
	}
	assert.Empty(t, w.cloud[pi].tags, "no cloud model saw the text")
	digests, briefings := w.made(w.gate.pi)
	assert.Equal(t, []string{"0", "0"}, []string{digests, briefings})
	assert.Equal(t, "0", one(t, w.gate.pi.DB, `SELECT COUNT(*) FROM ai_local_state WHERE kind <> 'waiting'`), "no attempt is spent")

	w.morning()
	assert.Equal(t, before, state(t, w.gate.mac.DB, stateVerbatim), "the journal brought no progress")
	digestErr, briefingErr := w.work(w.gate.mac, mac)
	require.NoError(t, digestErr)
	require.NoError(t, briefingErr)
	digests, briefings = w.made(w.gate.mac)
	assert.Equal(t, []string{"1", "1"}, []string{digests, briefings}, "the Mac did the work")
	assert.Empty(t, w.cloud[mac].tags)
}

// A Pi with its own Ollama does the work, and the Mac does not repeat it.
func TestAOHLocalOnly_HostWithTheModelWorksLocally(t *testing.T) {
	w := newLocalWorld(t, keepSlack)
	w.model[pi] = true
	w.night()
	digestErr, briefingErr := w.work(w.gate.pi, pi)
	require.NoError(t, digestErr)
	require.NoError(t, briefingErr)
	assert.Empty(t, w.cloud[pi].tags)
	assert.Len(t, w.local[pi].tags, 2)

	w.morning()
	digests, briefings := w.made(w.gate.mac)
	assert.Equal(t, []string{"1", "1"}, []string{digests, briefings})
	_, _ = w.work(w.gate.mac, mac)
	assert.Empty(t, w.local[mac].tags, "nothing is left to do")
}

// A source that is not ticked works on the Pi as before.
func TestAOHLocalOnly_HostDoesUntickedWork(t *testing.T) {
	w := newLocalWorld(t, keepEmail)
	w.night()
	digestErr, briefingErr := w.work(w.gate.pi, pi)
	require.NoError(t, digestErr)
	assert.True(t, digest.ProviderDeferred(briefingErr), "the briefing may quote mail: %v", briefingErr)
	require.Len(t, w.cloud[pi].tags, 1)
	assert.Contains(t, w.cloud[pi].tags[0], "digest.channel")
}

func TestAOHLocalOnly_SwitchingOffReachesTheHost(t *testing.T) {
	w := newLocalWorld(t, keepSlack)
	w.settings(keepOff)
	w.pass(w.gate.mac, w.gate.pi)
	w.night()
	digestErr, briefingErr := w.work(w.gate.pi, pi)
	require.NoError(t, digestErr)
	require.NoError(t, briefingErr)
	assert.Len(t, w.cloud[pi].tags, 2)
}
