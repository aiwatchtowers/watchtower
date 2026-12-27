package memory

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/localonly"
)

const omittedNote = "older message(s) omitted"

// The switch goes off during the call that finds the thread too long. The
// cloud then reads the whole thread, and no attempt is spent.
func TestMemory04_SwitchOffDuringALongThreadCutsNothing(t *testing.T) {
	r := newMailLimitRig(t)
	for i := range 4 {
		r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
	}
	r.gen.on = func(n int) error {
		if n > 1 {
			return nil
		}
		r.gen.cloud = true
		return &localonly.ItemError{Kind: localonly.TooLong, Sent: true}
	}
	r.run()
	assert.Empty(t, r.rows())
	r.run()
	require.Len(t, r.gen.calls, 2)
	assert.NotContains(t, r.gen.calls[1], omittedNote)
	assert.Equal(t, 4, strings.Count(r.gen.calls[1], "(mail:"))
	assert.Equal(t, r.ts["long"], r.watermark(1))
}

// The switch goes off during the third failed call: the thread is not passed
// over, the cloud gets it.
func TestMemory04_SwitchOffDuringTheThirdFailureSkipsNothing(t *testing.T) {
	r := newMailLimitRig(t, "poison")
	r.gen.bad["poison"] = badReply()
	r.run()
	r.run()
	r.gen.on = func(int) error {
		r.gen.cloud = true
		return nil
	}
	r.run()
	assert.Equal(t, []string{"failing 1:thr-poison@m-poison 2"}, r.rows())
	assert.Zero(t, r.watermark(1))

	delete(r.gen.bad, "poison")
	r.gen.took()
	r.run()
	assert.Equal(t, []string{"poison"}, r.gen.took())
	assert.Empty(t, r.rows())
	assert.Equal(t, r.ts["poison"], r.watermark(1))
}

// switchRig is mail behind the real guard, with a local model that takes two
// of the thread's four mails. The switch goes off right after the setting was
// read offAfter times.
type switchRig struct {
	*mailLimitRig
	reads, offAfter int
	local, cloud    *fakeGen
}

func newSwitchRig(t *testing.T, offAfter int) *switchRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	r := &switchRig{mailLimitRig: newMailLimitRig(t), offAfter: offAfter}
	for i := range 4 {
		iso, unix := gmailMsgTime(i * 60)
		seedGmailMessageForAccount(t, r.db, 1, fmt.Sprintf("m%d", i), "thr-long", "a@example.com", "Ann",
			"long", strings.Repeat("x", 20_000), iso)
		r.ts["long"] = unix
	}
	empty := func(string) (string, error) { return `{"items":[]}`, nil }
	r.local, r.cloud = &fakeGen{reply: empty}, &fakeGen{reply: empty}

	cfg := &config.Config{ActiveWorkspace: "acme"}
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	cfg.AI.OllamaURL = "http://localhost:11434"
	state := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 32_000}, nil
	}
	r.p.generator = localonly.Wrap(cfg, r.cloud, localonly.Deps{
		Settings: func() (config.AIConfig, error) {
			r.reads++
			ai := cfg.AI
			ai.LocalOnly = config.LocalOnlyConfig{Enabled: r.reads <= r.offAfter,
				Sources: []string{config.LocalOnlyEmail}, Model: "local-model"}
			return ai, nil
		},
		Schema:         func(tag string) *jsonschema.Schema { return ReplySchemas()[tag] },
		Consent:        func(context.Context) error { return nil },
		Allowed:        func() error { return nil },
		OnBattery:      func() (bool, error) { return false, nil },
		CheckLocal:     state,
		CheckOnThisMac: state,
		NewLocal:       func(string, string) digest.Generator { return r.local },
		Logf:           t.Logf,
	})
	return r
}

// Wherever the switch goes off, the cloud never reads a shortened thread, and
// no mail is lost: the local model read it, or the cloud read all of it.
func TestMemory04_ShortenedThreadNeverGoesToTheCloud(t *testing.T) {
	localDone, waited := false, false
	for offAfter := range 12 {
		t.Run(fmt.Sprintf("off after %d reads", offAfter), func(t *testing.T) {
			r := newSwitchRig(t, offAfter)
			waited = r.run().Waits != nil || waited
			r.run()

			for _, prompt := range r.cloud.calls {
				assert.NotContains(t, prompt, omittedNote)
				assert.Equal(t, 4, strings.Count(prompt, "(mail:"))
			}
			assert.Equal(t, 1, len(r.local.calls)+len(r.cloud.calls), "read once")
			localDone = localDone || len(r.local.calls) > 0
			assert.Empty(t, r.rows(), "nothing is counted")
			assert.Empty(t, waitingTags(t, r.db))
			assert.Equal(t, r.ts["long"], r.watermark(1))
		})
	}
	assert.True(t, localDone, "the last cases reach the shortened local call")
	assert.True(t, waited, "one case hits the moment between the check and the call")
}

// A step row shows the messages of the call it stands for.
func TestMemory04_StepsOfACutShowWhatWasSent(t *testing.T) {
	type step struct {
		status   string
		messages int
		from, to int64
	}
	steps := func(t *testing.T, r *mailLimitRig) []step {
		t.Helper()
		rows, err := r.db.Query(`SELECT status, message_count, period_from, period_to FROM pipeline_steps ORDER BY id`)
		require.NoError(t, err)
		defer rows.Close()
		var out []step
		for rows.Next() {
			var s step
			var from, to float64
			require.NoError(t, rows.Scan(&s.status, &s.messages, &from, &to))
			s.from, s.to = int64(from), int64(to)
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}
	tooLongOnce := func(n int) error {
		if n == 1 {
			return &localonly.ItemError{Kind: localonly.TooLong, Sent: true}
		}
		return nil
	}

	t.Run("mail", func(t *testing.T) {
		r := newMailLimitRig(t)
		for i := range 4 {
			r.seed(1, "long", fmt.Sprintf("m%d", i), i*60)
		}
		last := r.ts["long"]
		r.gen.on = tooLongOnce
		r.run()
		assert.Equal(t, []step{{"error", 4, last - 180, last}, {"done", 2, last - 60, last}}, steps(t, r))
	})
	t.Run("slack", func(t *testing.T) {
		r := newMailLimitRig(t)
		seedUserRow(t, r.db, "U1ALICE", "alice")
		seedChannelRow(t, r.db, "C1", "general")
		base := gmailTestBase.Unix()
		for i := range int64(4) {
			seedMessageRow(t, r.db, "C1", fmt.Sprintf("%d.000100", base+i), "U1ALICE", "hi")
		}
		r.gen.on = tooLongOnce
		r.run()
		assert.Equal(t, []step{{"error", 4, base, base + 3}, {"done", 2, base, base + 1}, {"done", 2, base + 2, base + 3}}, steps(t, r))
	})
}
