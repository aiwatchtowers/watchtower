package simtest_test

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/ideas"
	"watchtower/internal/memory"
)

const keepBoth = "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: [slack, email]\n"

const llmRecipe = "---\nname: Night note\ntrigger:\n  schedule: \"0 3 * * *\"\nmissed: run_once\n" +
	"permissions:\n  - llm:light\noutputs: [inbox]\n---\nSums up the day.\n\n```js\nllm(\"sum up\", {input: \"raw mail\"})\n```\n"

// mailMarks says how far mail was read for ideas and memory.
type mailMarks struct {
	Digests, Streams, Transcripts int64
	Mail, Memory                  float64
}

func (w *localWorld) marks(n *simtest.Node) (m mailMarks) {
	w.t.Helper()
	var err error
	m.Digests, m.Streams, m.Transcripts, err = n.Store.GetIdeasFloors()
	require.NoError(w.t, err)
	require.NoError(w.t, n.DB.QueryRowContext(w.t.Context(),
		`SELECT ideas_email_floor, memory_gmail_last_extracted_ts FROM google_accounts WHERE id = 1`).Scan(&m.Mail, &m.Memory))
	return m
}

// seedMail gives both hosts the same mailbox, and the Mac a new mail in it, an
// idea that waits for the registry and a recipe with llm().
func (w *localWorld) seedMail() {
	w.t.Helper()
	at := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	for _, n := range []*simtest.Node{w.gate.mac, w.gate.pi} {
		exec(w.t, n.DB, `INSERT INTO google_accounts (id, email, label, gmail_enabled, gmail_last_internal_date, ideas_email_floor)
			VALUES (1, 'owner@example.com', 'Work', 1, ?, ?)`, at.Add(time.Hour).Unix(), at.Unix())
		_, err := accounts.VerifyOwn(w.t.Context(), n.DB)
		require.NoError(w.t, err)
	}
	require.True(w.t, w.gate.mac.Phase(func(*sql.DB) {
		d := w.gate.mac.Store
		require.NoError(w.t, d.EnsureWorkspaceRow())
		// The Inbox's first run: from here on the floors travel.
		exec(w.t, d.DB, `UPDATE workspace SET inbox_last_processed_ts = ?`, at.Unix())
		exec(w.t, d.DB, `INSERT INTO gmail_messages (account_id, id, thread_id, from_email, from_name, subject, body_text, internal_date)
			VALUES (1, 'm1', 't1', 'bob@example.com', 'Bob', 'release', 'raw mail', ?)`, at.Add(time.Minute).Format(time.RFC3339))
		_, err := d.InsertStreamDigest(db.StreamDigest{Source: "gmail", AccountID: 1, PeriodFrom: "p1", PeriodTo: "p2",
			TopicsJSON: `[{"title":"release","summary":"s","ideas":[{"text":"ship weekly","author":"Bob","ref":"gmail:1:t1"}]}]`})
		require.NoError(w.t, err)
		automationstest.SeedAutomation(w.t, d, llmRecipe, automationstest.SeedOptions{Slug: "night-note"})
	}))
	w.pass(w.gate.mac, w.gate.pi)
	require.Equal(w.t, "1", one(w.t, w.gate.pi.DB, `SELECT COUNT(*) FROM gmail_messages`), "the mail is on the Pi")
	require.Equal(w.t, "1", one(w.t, w.gate.pi.DB, `SELECT COUNT(*) FROM stream_digests`))
}

// mailWork is what one round of the mail work on a host ended with.
type mailWork struct {
	streams, ideas, memory error
	run                    db.AutomationRun
}

func (w *localWorld) workMail(n *simtest.Node, id string) (out mailWork) {
	w.t.Helper()
	cfg, err := config.Load(w.cfg[id])
	require.NoError(w.t, err)
	cfg.Ideas.Enabled = true
	require.NoError(w.t, os.MkdirAll(cfg.WorkspaceDir(), 0o700)) // the local model's lock is in it
	gen := w.guarded(cfg, id)
	vault, err := memory.OpenVault(w.t.TempDir())
	require.NoError(w.t, err)
	mem := memory.NewPipeline(n.Store, vault, gen, config.MemoryConfig{Enabled: true, MaxChunkMessages: 2000, SeedMinMessages: 1,
		MaxEpisodesPerWindow: 5, MaxWindowMessages: 200, BatchMaxChannels: 1, BatchMaxMessages: 1500,
		Sources: config.MemorySourcesConfig{Gmail: true}}, w.t.Logf)
	exe := automations.NewExecutor(n.Store, automations.Backends{DB: n.Store, Generator: gen,
		Registry: &automationstest.FakeRegistry{}, Clock: automations.RealClock{}}, automations.ExecutorOptions{Logger: w.logger})
	require.True(w.t, n.Phase(func(*sql.DB) {
		p := ideas.New(n.Store, cfg, gen, w.logger)
		_, out.ideas = p.Run(w.t.Context())
		out.streams = p.RunStreamDigests(w.t.Context())
		stats, err := mem.Run(w.t.Context())
		require.NoError(w.t, err)
		out.memory = stats.Waits

		a, err := n.Store.GetAutomationBySlug("personal", 0, "night-note")
		require.NoError(w.t, err)
		_, _, err = n.Store.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: a.ID, Trigger: db.TriggerManual, Now: time.Now()})
		require.NoError(w.t, err)
		started, err := exe.Step(w.t.Context())
		require.NoError(w.t, err)
		require.Equal(w.t, 1, started)
		exe.Wait()
		runs, err := n.Store.ListAutomationRuns(a.ID, 1)
		require.NoError(w.t, err)
		require.Len(w.t, runs, 1)
		out.run = runs[0]
	}), "%s holds the lease", id)
	n.Tick()
	return out
}

// Mail for ideas and for memory waits on a Pi without the local model, and a
// recipe's llm() fails there rather than ask the cloud. (The daemon runs no
// memory phase on an always-on host; the guard holds without that too.)
func TestAOHLocalOnly_HostWithoutTheModelSendsNoMail(t *testing.T) {
	w := newLocalWorld(t, keepBoth)
	w.seedMail()
	piBefore, macBefore := w.marks(w.gate.pi), w.marks(w.gate.mac)
	w.night()
	for range 4 { // more often than any limit of attempts
		got := w.workMail(w.gate.pi, pi)
		assert.True(t, digest.ProviderDeferred(got.streams), "%v", got.streams)
		assert.True(t, digest.ProviderDeferred(got.ideas), "%v", got.ideas)
		assert.True(t, digest.ProviderDeferred(got.memory), "%v", got.memory)
		assert.Equal(t, db.RunFailed, got.run.Status)
		assert.Contains(t, got.run.Error, "isn't on this Mac", "for want of the model, and for nothing else")
	}
	assert.Empty(t, w.cloud[pi].tags, "no cloud model saw the text")
	assert.Equal(t, piBefore, w.marks(w.gate.pi))
	assert.Equal(t, "0", one(t, w.gate.pi.DB, `SELECT COUNT(*) FROM ai_local_state WHERE kind <> 'waiting'`), "no attempt is spent")

	w.morning()
	assert.Equal(t, macBefore, w.marks(w.gate.mac), "the journal brought no progress")
	got := w.workMail(w.gate.mac, mac)
	require.NoError(t, got.streams)
	require.NoError(t, got.ideas)
	require.NoError(t, got.memory)
	assert.Equal(t, db.RunSucceeded, got.run.Status, got.run.Error)
	assert.Empty(t, w.cloud[mac].tags)
	for _, tag := range []string{"ideas.consolidate", "ideas.digest_email", "memory.extract_email_episodes", "automation.llm"} {
		assert.Contains(t, w.local[mac].tags, tag)
	}
	after := w.marks(w.gate.mac)
	assert.Greater(t, after.Streams, macBefore.Streams)
	assert.Greater(t, after.Mail, macBefore.Mail)
	assert.Greater(t, after.Memory, macBefore.Memory)
}
