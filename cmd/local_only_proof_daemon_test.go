package cmd

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/briefing"
	"watchtower/internal/customtracks"
	"watchtower/internal/daemon"
	"watchtower/internal/dayplan"
	"watchtower/internal/guide"
	"watchtower/internal/inbox"
	"watchtower/internal/meeting"
	"watchtower/internal/prompts"
	"watchtower/internal/targets"
)

// daemonCycle runs one cycle of a daemon wired with the pipelines of
// runSyncDaemon and without sources, writing the daemon's log. The cycle's last
// phase relaunches a spec review that never started: that ends the run.
func daemonCycle(t *testing.T, e *proofEnv) {
	t.Helper()
	f, err := os.OpenFile(syncLogFilePath(e.cfg), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	logger := log.New(f, "", 0)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	d := daemon.New(e.cfg)
	d.SetLogger(logger)
	d.SetDB(e.d)
	gen := newDaemonRouting(e.cfg)
	defer gen.pool.Close()
	d.SetAIWorkerPool(gen.pool)
	d.SetRoutingJob(gen.bindSync)
	digests, tracks := newLinkedDigestPipeline(e.cfg, e.d, gen, logger)
	d.SetDigestPipeline(digests)
	d.SetTracksPipeline(tracks)
	store := prompts.New(e.d, nil)
	people := guide.New(e.d, e.cfg, gen, logger)
	people.SetPromptStore(store)
	d.SetPeoplePipeline(people)
	brief := briefing.New(e.d, e.cfg, gen, logger)
	brief.SetPromptStore(store)
	d.SetBriefingPipeline(brief)
	inboxPipe := inbox.New(e.d, e.cfg, gen, logger)
	inboxPipe.SetPromptStore(store)
	d.SetInboxPipeline(inboxPipe)
	wireIdeasPipeline(d, e.d, e.cfg, gen, logger)
	wireReactionCommandsPipeline(d, e.d, e.cfg, gen, logger)
	wireMemoryPipelineWithGenerator(d, e.d, e.cfg, gen, logger)
	nextStep := targets.New(e.d, &e.cfg.Targets, gen, nil, e.cfg.Digest.Language, logger)
	nextStep.SetPromptStore(store)
	d.SetNextStepPipeline(nextStep)
	d.SetCustomTracksPipeline(customtracks.New(e.d, gen, e.cfg.Digest.Language, logger))
	plans := dayplan.New(e.d, e.cfg, gen, logger)
	plans.SetPromptStore(store)
	d.SetDayPlanPipeline(plans)
	d.SetMediaPipeline(newMediaPipeline(e.cfg, e.d, gen, logger))
	meetings := meeting.New(e.d, e.cfg, gen, logger)
	meetings.SetPromptStore(store)
	d.SetMeetingPipeline(meetings)

	e.exec(t, `UPDATE spec_reviews SET status = 'queued', queued_at = ?, finished_at = ''`, utc(time.Now().Add(-24*time.Hour)))
	ended := false
	d.SetSpecReviewLaunch(func(context.Context, int64) error {
		ended = true
		cancel()
		return nil
	})
	require.NoError(t, d.Run(ctx))
	require.True(t, ended, "the cycle did not reach its last phase")
}

// quotingReply is an answer of the shape a request asks for, whose every text
// quotes raw text and whose references are to seeded rows.
func quotingReply(t *testing.T, e *proofEnv) func(request string) string {
	t.Helper()
	var slackTS, mailAt string
	require.NoError(t, e.d.QueryRow(`SELECT ts FROM messages ORDER BY ts_unix LIMIT 1`).Scan(&slackTS))
	require.NoError(t, e.d.QueryRow(`SELECT CAST(strftime('%s', internal_date) AS INTEGER) FROM gmail_messages WHERE id = 'm1'`).Scan(&mailAt))
	return func(request string) string {
		var in struct {
			Format struct {
				JSONSchema struct {
					Schema *jsonschema.Schema `json:"schema"`
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if json.Unmarshal([]byte(request), &in) != nil || in.Format.JSONSchema.Schema == nil {
			return mark("slack", "reply")
		}
		refs := map[string]string{"channel_id": "C1", "ts": slackTS, "message_ts": slackTS, "ref": "gmail:1:t1"}
		quote := mark("slack", "reply")
		if strings.Contains(request, "mail:m1") {
			refs["channel_id"], refs["ts"], quote = "mail:m1", mailAt, mark("email", "reply")
		}
		raw, err := json.Marshal(fillSchema(in.Format.JSONSchema.Schema, "", quote, refs))
		if err != nil {
			return err.Error()
		}
		return string(raw)
	}
}

// fillSchema makes a value of schema s: each text is quote, or the reference
// refs gives for the property's name; a list has one element.
func fillSchema(s *jsonschema.Schema, name, quote string, refs map[string]string) any {
	kind := s.Type
	if kind == "" && len(s.Types) > 0 {
		kind = s.Types[0]
		if kind == "null" {
			kind = s.Types[1]
		}
	}
	switch {
	case len(s.Enum) > 0:
		return s.Enum[0]
	case s.Const != nil:
		return *s.Const
	case len(s.AnyOf) > 0:
		return fillSchema(s.AnyOf[0], name, quote, refs)
	case kind == "object":
		out := map[string]any{}
		for key, p := range s.Properties {
			out[key] = fillSchema(p, key, quote, refs)
		}
		return out
	case kind == "array" && s.Items != nil:
		return []any{fillSchema(s.Items, name, quote, refs)}
	case kind == "array":
		return []any{}
	case kind == "integer" || kind == "number":
		return 1
	case kind == "boolean":
		return true
	}
	if ref := refs[name]; ref != "" {
		return ref
	}
	return quote
}

// The daemon's log and what `watchtower logs` prints of it: a cycle whose local
// model answers and quotes the raw text, one whose answers are no JSON, and one
// without a local server.
func TestLocalOnlyProof_DaemonLog(t *testing.T) {
	noJSON := "no JSON"
	for _, source := range proofSources {
		noJSON += " " + mark(source, "reply")
	}
	for name, tc := range map[string]struct {
		server serverState
		quotes bool
	}{
		"server quotes raw text": {quotes: true},
		"server answers no JSON": {},
		"server down":            {server: serverDown},
	} {
		t.Run(name, func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources, server: tc.server}, []answer{{text: noJSON}})
			seedTools(t, e)
			seedProcessed(t, e)
			for _, made := range []string{"digests", "briefings", "day_plans"} { // the messages were not read yet
				e.exec(t, `DELETE FROM `+made)
			}
			if tc.quotes {
				e.local.reply = quotingReply(t, e)
			}
			daemonCycle(t, e)
			raw, err := os.ReadFile(syncLogFilePath(e.cfg))
			require.NoError(t, err)
			t.Logf("log:\n%s", raw)
			assert.Empty(t, marksIn(string(raw)))
			assert.Empty(t, rawMarks(marksIn(joinStarts(e.cloud.starts(t)))), "raw text left this Mac")
			for _, phase := range []string{"digest", "memory", "ideas", "briefing"} {
				assert.Contains(t, string(raw), phase+": ", "the phase left no line in the log")
			}
			if tc.server == serverUp {
				assert.Subset(t, marksIn(e.local.payload()), []string{"slack/message", "email/body"}, "the phases read raw text")
			}
			t.Setenv(agentEnvMarkers[0], "1")
			code, out := e.cli(t, "logs", "--lines", "500")
			require.Zero(t, code, out)
			assert.Contains(t, out, "daemon started")
			assert.Empty(t, marksIn(out), "`watchtower logs` printed raw text")
			_, out = e.cli(t, "memory", "index")
			assert.Contains(t, out, processed+" team")
			assert.Empty(t, rawMarks(marksIn(out)), "`watchtower memory index` printed raw text")
		})
	}
}

// rawMarks drops the markers of quotingReply: a quote in what the local model
// wrote is processed text, which the design lets out.
func rawMarks(marks []string) []string {
	var out []string
	for _, m := range marks {
		if !strings.HasSuffix(m, "/reply") {
			out = append(out, m)
		}
	}
	return out
}
