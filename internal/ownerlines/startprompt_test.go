package ownerlines

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

// Who started the session, as its rows say it; "" = the owner.
var startedBy = map[string]string{
	"an agent":      `UPDATE terminal_sessions SET parent_session_id = 8 WHERE id = 7`,
	"an automation": `UPDATE terminal_sessions SET automation_run_id = 1 WHERE id = 7`,
	"Watchman":      `INSERT INTO watchman_starts (target_id, cause, session_id, started_at) VALUES (1, 'drive', 7, '2026-12-31T09:00:00Z')`,
}

func (f *fixture) startedBy(who string) {
	f.t.Helper()
	f.session(8)
	f.exec(`INSERT INTO targets (id, text, level, period_start, period_end, source_type, project_id) VALUES (1, 'Inbox', 'day', '2026-12-31', '2026-12-31', 'chat', 1)`)
	f.exec(`INSERT INTO automations (id, slug, scope, path) VALUES (1, 'nightly', 'personal', '/tmp/acme/nightly.js')`)
	f.exec(`INSERT INTO automation_runs (id, automation_id, trigger) VALUES (1, 1, 'manual')`)
	if q := startedBy[who]; q != "" {
		f.exec(q)
	}
}

// The first prompt of a session somebody else started, with no hash of it kept
// (a start from before the hash): it is kept as one that may not be the
// owner's; the same words typed later are his.
func TestSession_FirstPromptOfAStartNotHis(t *testing.T) {
	const prompt = "add the filters, do not merge"
	for who := range startedBy {
		t.Run(who, func(t *testing.T) {
			both(t, func(t *testing.T, f *fixture) {
				f.startedBy(who)
				f.open(convA)
				f.turn(convA, prompt)
				want := marked(prompt)
				assert.Equal(t, want, f.lines())
				f.turn(convA, prompt)
				want = append(want, prompt)
				assert.Equal(t, want, f.lines(), "read on")

				// The same conversation again, then a new one after a /clear.
				f.open(convA)
				f.turn(convA, "go on")
				want = append(want, "go on")
				assert.Equal(t, want, f.lines(), "a restart in the same conversation")
				f.open(convB)
				f.turn(convB, "wait")
				want = append(want, "wait")
				assert.Equal(t, want, f.lines(), "after a /clear")

				// Handed over from earlier: every conversation is read from its start.
				f.handOver(handedOver.Add(-time.Minute))
				assert.Equal(t, want, f.lines(), "read anew")
			})
		})
	}
}

func TestSession_FirstPromptOfHisOwnStart(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.startedBy("the owner")
		f.open(convA)
		f.turn(convA, "add the filters, do not merge")
		assert.Equal(t, []string{"add the filters, do not merge"}, f.lines())
	})
}

// Behind a prompt that is known to be Watchtower's, nothing is in doubt.
func TestSession_HisWordsAfterAKnownFirstPrompt(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.startedBy("Watchman")
		f.open(convA)
		f.turn(convA, sessionfeed.WatchmanPrefix+"pick up from the branch's state.")
		f.turn(convA, "wait")
		assert.Equal(t, []string{"wait"}, f.lines())
	})
}

// A transcript that was empty at the first read: its first line, read on from
// there, is not doubled by a read from the start.
func TestSession_FirstPromptAfterAnEmptyRead(t *testing.T) {
	f := newFixture(t, "claude")
	f.startedBy("an agent")
	f.open(convA)
	f.append(convA, "{\"type\":\"summary\",\"summary\":\"x\"}\n")
	require.Empty(t, f.lines())
	f.turn(convA, "add the filters")
	require.Len(t, f.lines(), 1)
	f.handOver(handedOver.Add(-time.Minute))
	assert.Len(t, f.lines(), 1)
}

// startedWith records the hash of the prompt somebody else started the session
// with.
func (f *fixture) startedWith(prompt string) {
	f.t.Helper()
	f.exec(`UPDATE terminal_sessions SET start_prompt_sha256 = ? WHERE id = 7`, sessionfeed.PromptHash(prompt))
}

// A first prompt whose hash the start kept is no line, whoever started the
// session; the same words typed later are the owner's.
func TestSession_FirstPromptWithItsHash(t *testing.T) {
	const prompt = "add the filters, do not merge"
	// The Watchman chat starts a session that no other row tells of.
	for _, who := range []string{"an agent", "an automation", "Watchman", "the Watchman chat"} {
		t.Run(who, func(t *testing.T) {
			both(t, func(t *testing.T, f *fixture) {
				f.startedBy(who)
				f.startedWith(prompt)
				f.open(convA)
				f.turn(convA, prompt)
				assert.Empty(t, f.lines())
				f.turn(convA, prompt)
				want := []string{prompt}
				assert.Equal(t, want, f.lines(), "the same text as a second message")
				f.open(convB)
				f.turn(convB, prompt)
				want = append(want, prompt)
				assert.Equal(t, want, f.lines(), "after a /clear")
				f.handOver(handedOver.Add(-time.Minute))
				assert.Equal(t, want, f.lines(), "read anew")
			})
		})
	}
}

// A first read that found no turn yet leaves the first prompt to the next one.
func TestSession_FirstPromptAfterAReadOfMetadata(t *testing.T) {
	const prompt = "add the filters, do not merge"
	for name, tc := range map[string]struct {
		hash string
		want []string
	}{"its hash is known": {prompt, []string{}}, "no hash": {"", marked(prompt)}} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "claude")
			f.startedBy("an agent")
			if tc.hash != "" {
				f.startedWith(tc.hash)
			}
			f.open(convA)
			f.append(convA, "{\"type\":\"summary\",\"summary\":\"x\"}\n")
			require.Empty(t, f.lines())
			f.append(convA, "{\"type\":\"summary\",\"summary\":\"y\"}\n")
			require.Empty(t, f.lines(), "still no turn")
			f.turn(convA, prompt)
			assert.Equal(t, tc.want, f.lines())
			f.turn(convA, prompt)
			want := append(tc.want, prompt)
			assert.Equal(t, want, f.lines(), "the same words typed again")
			f.handOver(handedOver.Add(-time.Minute))
			assert.Equal(t, want, f.lines(), "read anew")
		})
	}
}

// Any other first text is not known to be the prompt: in doubt, never dropped.
func TestSession_FirstLineWithAnotherHash(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.startedBy("the Watchman chat")
		f.startedWith("add the filters")
		f.open(convA)
		f.turn(convA, "add the filters, do not merge")
		f.turn(convA, "add the filters")
		assert.Equal(t, append(marked("add the filters, do not merge"), "add the filters"), f.lines())
	})
}

// A prompt that waits in the agent's queue has another id once it is taken, so
// it is in doubt until then.
func TestPass_QueuedFirstPromptStaysInDoubt(t *testing.T) {
	p := &pass{now: &db.OwnerSessionNow{StartedForHim: true, StartPromptHash: sessionfeed.PromptHash("add the filters")}}
	for id, want := range map[string]bool{"u1": true, "Q12": false} {
		got, theirs := p.firstPrompt(convA, []sessionfeed.Entry{{ID: id, Kind: sessionfeed.KindOwner, Text: "add the filters"}})
		assert.Equal(t, id, got)
		assert.Equal(t, want, theirs, id)
	}
}
