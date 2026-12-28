package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub"
	"watchtower/internal/llmusage"
	"watchtower/internal/localonly"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/prompts"
	"watchtower/internal/tools"
)

// The proof while ticked data may be sent: the owner chose "cloud" and the
// local model has been missing for 30 minutes. Each call of the table then goes
// to Claude or Codex as if nothing were ticked, with one line in the list for
// each attempt; a minute earlier, and in every other way, nothing leaves.

const (
	longEnough = 31 * time.Minute
	tooShort   = 29 * time.Minute
)

// newSendingEnv is newProofEnv with the choice "cloud" and the model missing
// for as long as missing says.
func newSendingEnv(t *testing.T, r proofRun, answers []answer, missing time.Duration) *proofEnv {
	t.Helper()
	e := newProofEnv(t, r, answers)
	e.chooseSending(t)
	e.missingFor(t, missing)
	return e
}

// chooseSending writes the choice "cloud" into the config.
func (e *proofEnv) chooseSending(t *testing.T) {
	t.Helper()
	t.Setenv(hub.EnvHubDir, t.TempDir()) // linked to no always-on host
	require.NoError(t, rewriteConfig("local_only: {enabled: true,", "local_only: {enabled: true, when_unavailable: cloud,"))
	var err error
	e.cfg, err = config.Load(flagConfig)
	require.NoError(t, err)
	require.True(t, e.cfg.AI.LocalOnly.SendsWhenUnavailable())
}

// missingFor records that the model the settings name has been missing for d.
func (e *proofEnv) missingFor(t *testing.T, d time.Duration) {
	t.Helper()
	ai, err := localOnlySettings()
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, e.d.SaveLocalOutage(db.LocalOutage{Since: now.Add(-d), Seen: now, Server: ai.OllamaURL, Model: ai.LocalOnly.Model}))
}

// lookAgain makes the last look at the missing model a fresh one, as the daemon
// does each minute. A look is good for 2 minutes, so without this a slow run
// could stay shut for its age and not for what the test changed. It returns its
// error: a goroutine of a test may call it.
func (e *proofEnv) lookAgain() error {
	o, ok, err := e.d.LocalOutage()
	if err != nil {
		return err
	}
	if ok {
		ok, err = e.d.ExtendLocalOutage(o, time.Now())
	}
	if err == nil && !ok {
		err = errors.New("there is no outage to look at again")
	}
	return err
}

// requireOutage asserts that the outage goes on by its row alone, and whether it
// is long enough to send. Neither time in the row moves by itself, so one that
// is fresh and open now was so since the last look: what stayed shut did not do
// so because the row was too old.
func (e *proofEnv) requireOutage(t *testing.T, open bool) {
	t.Helper()
	row, ok, err := e.d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)
	o, now := localonly.Outage(row), time.Now()
	require.True(t, o.GoesOn(now, o.Server, o.Model), "the last look is too old: %s", now.Sub(o.Seen))
	require.Equal(t, open, o.Open(now, o.Server, o.Model), "missing for %s", now.Sub(o.Since))
}

// rewriteConfig puts to in place of from in the config file. It returns its
// error: a goroutine of a test may call it.
func rewriteConfig(from, to string) error {
	body, err := os.ReadFile(flagConfig)
	if err != nil {
		return err
	}
	changed := strings.Replace(string(body), from, to, 1)
	if changed == string(body) {
		return fmt.Errorf("the config does not hold %q", from)
	}
	return fsutil.WriteFileAtomic(flagConfig, []byte(changed), 0o600)
}

// markedStarts are the markers of each start of a cloud model that got any, one
// string a start, sorted; "slack/message*6" is a marker that is in it six times.
func (e *proofEnv) markedStarts(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, s := range e.cloud.starts(t) {
		var counted []string
		for _, m := range marksIn(s.all) {
			source, place, _ := strings.Cut(m, "/")
			counted = append(counted, fmt.Sprintf("%s*%d", m, strings.Count(s.all, mark(source, place))))
		}
		if len(counted) > 0 {
			out = append(out, strings.Join(counted, " "))
		}
	}
	slices.Sort(out)
	return out
}

// cloudCalls are the calls Claude and Codex got, in order.
func (l *callLog) cloudCalls() []llmusage.Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.calls), func(c llmusage.Call) bool { return c.Provider != "claude" && c.Provider != "codex" })
}

// rawCalls are the calls with raw text provider got, by tag, sorted.
func (e *proofEnv) rawCalls(provider string) []string {
	var out []string
	for _, tag := range e.cloud.calls.tagsOf(provider) {
		if slices.Contains(rawTags(e.ticked...), tag) {
			out = append(out, tag)
		}
	}
	slices.Sort(out)
	return out
}

// requireListed asserts that the list has one line for each start of a cloud
// model that got ticked data, in the same order: its provider, its tag and just
// the ticked sources it may hold, that of each marker in it among them. No line
// holds raw text.
func (e *proofEnv) requireListed(t *testing.T, reason localonly.Reason) {
	t.Helper()
	sent := sentCalls(t, e.d)
	slices.Reverse(sent) // the oldest first
	assert.Empty(t, marksIn(fmt.Sprintf("%+v", sent)), "the list holds raw text")
	outage, ok, err := e.d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)

	// The runs have one worker, so the starts and the ledger have one order.
	starts, calls := e.cloud.starts(t), e.cloud.calls.cloudCalls()
	require.Len(t, starts, len(calls), "the ledger names each start")
	line := func(provider, tag string, sources []string) string {
		return fmt.Sprintf("%s %s %v", provider, tag, sources)
	}
	var want, got []string
	marked := 0
	for i, c := range calls {
		require.Equal(t, c.Provider, starts[i].kind)
		held := marksOf(marksIn(starts[i].all), e.ticked...)
		row, _ := digest.LocalCallFor(c.Purpose)
		var sources []string
		for _, s := range e.ticked { // in the order of proofSources
			if slices.Contains(row.Raw, digest.RawSource(s)) || len(marksOf(held, s)) > 0 {
				sources = append(sources, s)
			}
		}
		if len(held) > 0 {
			marked++
		}
		if len(sources) > 0 {
			want = append(want, line(c.Provider, c.Purpose, sources))
		}
	}
	for _, s := range sent {
		slices.SortFunc(s.Sources, func(a, b string) int { return slices.Index(proofSources, a) - slices.Index(proofSources, b) })
		got = append(got, line(s.Provider, s.Tag, s.Sources))
		assert.Equal(t, string(reason), s.Reason, s.Tag)
		assert.Equal(t, outage.Since.UTC().Format(time.RFC3339), s.Outage, s.Tag)
	}
	assert.Equal(t, want, got)
	assert.LessOrEqual(t, marked, len(sent), "a start with raw text that is in no line")
}

// requireNothingSent asserts that no raw text of a ticked source left this Mac.
func (e *proofEnv) requireNothingSent(t *testing.T) {
	t.Helper()
	got := marksIn(joinStarts(e.cloud.starts(t)))
	assert.Empty(t, marksOf(got, e.ticked...), "raw text left this Mac in calls %v", e.cloud.calls.cloudTags())
	assert.Empty(t, marksOf(marksIn(e.printed.String()), e.ticked...), "a command printed raw text")
	assert.Empty(t, e.rawCalls("claude"))
	assert.Empty(t, e.rawCalls("codex"))
	assert.Empty(t, sentCalls(t, e.d), "a line for a call that was not sent")
}

// requireStillOpen makes a call that may be sent and asserts that it was: what
// stayed shut before it did not do so because sending was closed.
func (e *proofEnv) requireStillOpen(t *testing.T) {
	t.Helper()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	ticked := tickedSources(cfg.AI.LocalOnly)
	require.NotEmpty(t, ticked)
	source := ticked[0]
	tag := map[string]string{"slack": prompts.DigestChannel, "email": prompts.IdeasDigestEmail, "meetings": prompts.MeetingRecap}[source]
	before := len(sentCalls(t, e.d))
	_, _, _, err = cliGenerator(cfg).Generate(digest.WithSource(slackCall(), tag), "s", "u "+mark(source, "control"), "")
	require.NoError(t, err)
	assert.Len(t, sentCalls(t, e.d), before+1)
	assert.Contains(t, marksIn(joinStarts(e.cloud.starts(t))), source+"/control")
}

// sendingPaths are the paths whose calls a local model takes: those may be sent.
func sendingPaths() []proofPath {
	return slices.DeleteFunc(slices.Concat(callPaths, recipePaths), func(p proofPath) bool { return p.noLocal })
}

// namedPath is the path of sendingPaths called name.
func namedPath(t *testing.T, name string) proofPath {
	t.Helper()
	paths := sendingPaths()
	i := slices.IndexFunc(paths, func(p proofPath) bool { return p.name == name })
	require.GreaterOrEqual(t, i, 0, "no path is called %q", name)
	return paths[i]
}

// Every call of the table, with everything ticked, reaches the cloud as it does
// with nothing ticked: the same calls with the same text, none twice and none
// shortened, each with its line in the list.
func TestLocalOnlyProof_SendingOpen(t *testing.T) {
	for _, p := range sendingPaths() {
		t.Run(p.name, func(t *testing.T) {
			var calls, starts []string
			t.Run("nothing ticked", func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude"}, p.answers)
				p.run(t, e)
				calls, starts = slices.Sorted(slices.Values(e.cloud.calls.cloudTags())), e.markedStarts(t)
				require.Subset(t, marksIn(joinStarts(e.cloud.starts(t))), p.shows)
				require.Subset(t, calls, p.tags)
			})
			for _, provider := range []string{"claude", "codex"} {
				t.Run(provider, func(t *testing.T) {
					e := newSendingEnv(t, proofRun{provider: provider, ticked: proofSources, server: serverDown}, p.answers, longEnough)
					p.run(t, e)
					assert.Equal(t, calls, slices.Sorted(slices.Values(e.cloud.calls.cloudTags())))
					assert.Equal(t, starts, e.markedStarts(t), "each marker reaches the cloud exactly as often as with nothing ticked")
					assert.NotEmpty(t, sentCalls(t, e.d))
					e.requireListed(t, localonly.ServerDown)
					if slices.Equal(p.shows, readBy) { // a script read every source, whatever the call's own row says
						assert.True(t, slices.ContainsFunc(sentCalls(t, e.d), func(s db.LocalSent) bool {
							return slices.Equal(slices.Sorted(slices.Values(s.Sources)), []string{"email", "meetings", "slack"})
						}), "no line names all that the script read")
					}
					assert.Empty(t, marksIn(e.printed.String()), "a command printed raw text")
				})
			}
		})
	}
}

func TestLocalOnlyProof_SendingOneMinuteEarlier(t *testing.T) {
	for _, p := range sendingPaths() {
		t.Run(p.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, p.answers, tooShort)
			p.run(t, e)
			e.requireNothingSent(t)
			e.requireOutage(t, false)
		})
	}
}

// Only the calls of a ticked source are listed; the others go as always.
func TestLocalOnlyProof_SendingListsTickedSourcesOnly(t *testing.T) {
	p := namedPath(t, "memory consolidate")
	e := newSendingEnv(t, proofRun{provider: "claude", ticked: []string{"slack"}, server: serverDown}, p.answers, longEnough)
	p.run(t, e)
	assert.Subset(t, marksIn(joinStarts(e.cloud.starts(t))), p.shows)
	assert.Contains(t, e.cloud.calls.cloudTags(), prompts.MemoryExtractEmailEpisodes)
	assert.NotEmpty(t, sentCalls(t, e.d))
	e.requireListed(t, localonly.ServerDown)
}

// quotaReply is Claude's answer when the plan's limit is used up, codexQuota
// that of Codex.
const (
	quotaReply = `{"type":"result","subtype":"error_during_execution","is_error":true,"error":{"type":"usage_limit_reached"},"result":"quota"}` + "\n"
	codexQuota = `{"type":"turn.failed","error":{"message":"You’ve hit your usage limit. Try again later."}}` + "\n"
)

// outOfQuota makes every start of provider fail for its used up limit.
func (f *cloudFakes) outOfQuota(t *testing.T, provider string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.dir, "replies", provider+".*.out"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	reply := map[string]string{"claude": quotaReply, "codex": codexQuota}[provider]
	for _, file := range files {
		require.NoError(t, os.WriteFile(file, []byte(reply), 0o600))
	}
}

// With the main provider out of quota the reserve gets the text: two attempts,
// two lines, and no copy beside them.
func TestLocalOnlyProof_SendingWithTheReserve(t *testing.T) {
	for _, tc := range []struct{ main, reserve, path string }{
		{"claude", "codex", "digest generate"},
		{"claude", "codex", "tracks generate"},
		{"claude", "codex", "memory consolidate"},
		{"claude", "codex", "ideas mine"},
		{"claude", "codex", "transcript recap"},
		{"claude", "codex", "llm"},
		{"codex", "claude", "digest generate"},
	} {
		t.Run(tc.main+" "+tc.path, func(t *testing.T) {
			p := namedPath(t, tc.path)
			e := newSendingEnv(t, proofRun{provider: tc.main, ticked: proofSources, server: serverDown}, p.answers, longEnough)
			e.cloud.outOfQuota(t, tc.main)
			p.run(t, e)
			e.requireListed(t, localonly.ServerDown)
			var byReserve string
			mainGot := 0
			for _, s := range e.cloud.starts(t) {
				switch {
				case s.kind == tc.reserve:
					byReserve += s.all
				case len(marksIn(s.all)) > 0:
					mainGot++
				}
			}
			assert.Subset(t, marksIn(byReserve), p.shows, "the reserve does the work")
			assert.Equal(t, 1, mainGot, "the main provider is asked once, then known to be out of quota")
		})
	}
}

// plannedTags are the calls whose size is planned before they are made.
var plannedTags = []string{prompts.DigestChannel, prompts.DigestChannelBatch, prompts.TracksExtractBatch,
	prompts.IdeasDigestEmail, prompts.IdeasConsolidate, prompts.MemoryExtractEmailEpisodes}

// The model is back and the count has not ended yet: nothing is sent, and the
// text of a plan for the cloud goes to neither side. Nothing is skipped: once
// the count has ended, the local model gets it.
func TestLocalOnlyProof_SendingModelIsBack(t *testing.T) {
	again := map[string][]string{
		"digest generate":                 {"digest", "generate"},
		"digest generate, a busy channel": {"digest", "generate"},
		"tracks generate":                 {"tracks", "generate"},
		"memory consolidate":              {"memory", "consolidate"},
		"ideas mine":                      {"ideas", "mine"},
	}
	for _, p := range sendingPaths() {
		t.Run(p.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources}, p.answers, longEnough)
			p.run(t, e)
			e.requireNothingSent(t)
			e.requireOutage(t, true)
			planned := func() []string {
				return slices.DeleteFunc(e.cloud.calls.tagsOf("ollama"), func(tag string) bool { return !slices.Contains(plannedTags, tag) })
			}
			assert.Empty(t, planned(), "a plan for the cloud ran on the local model")
			if !slices.ContainsFunc(p.tags, func(tag string) bool { return slices.Contains(plannedTags, tag) }) && len(p.tags) > 0 {
				assert.NotEmpty(t, marksIn(e.local.payload()), "a call without a plan runs on the model that is back")
			}
			args, ok := again[p.name]
			if !ok {
				return
			}
			for range 2 { // three rounds in all, as many as a call may fail
				require.NoError(t, e.lookAgain())
				e.cli(t, args...)
				e.requireOutage(t, true)
			}
			assert.Empty(t, planned())
			require.NoError(t, e.d.ClearLocalOutage(t.Context()))
			e.cli(t, args...)
			e.requireNothingSent(t)
			calls, got := planned(), marksIn(e.local.payload())
			t.Run("never missing", func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, p.answers)
				p.run(t, e)
				require.NotEmpty(t, marksIn(e.local.payload()))
				assert.Equal(t, marksIn(e.local.payload()), got, "nothing was skipped")
				for _, tag := range e.cloud.calls.tagsOf("ollama") {
					if slices.Contains(plannedTags, tag) {
						assert.Contains(t, calls, tag, "the work is done now")
					}
				}
			})
		})
	}
	for name := range again {
		namedPath(t, name)
	}
}

// heldClaude makes Claude's next start wait for its reply. Once it has its
// prompt, then runs, and the start ends with reply; later starts get "[]". The
// channel tells how that went.
func (e *proofEnv) heldClaude(t *testing.T, reply string, then func() error) <-chan error {
	t.Helper()
	path := filepath.Join(e.cloud.dir, "replies", "claude.00.out")
	later, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.Remove(path))
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	done := make(chan error, 1)
	go func() {
		// This open fails for as long as no start reads its reply. One that
		// blocks instead was seen to return on macOS with no reader there.
		w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		for until := time.Now().Add(30 * time.Second); errors.Is(err, syscall.ENXIO) && time.Now().Before(until); {
			time.Sleep(2 * time.Millisecond)
			w, err = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		}
		if err != nil {
			done <- err
			return
		}
		err = errors.Join(then(), os.Remove(path), os.WriteFile(path, later, 0o600))
		_, writeErr := w.WriteString(reply)
		done <- errors.Join(err, writeErr, w.Close())
	}()
	return done
}

// changes are what can happen between two attempts, or while a call waits for a
// worker. The next provider gets nothing then and the call waits for reason,
// unless the source was unticked (no reason).
var changes = []sendingChange{
	{name: "back to Wait", reason: localonly.ServerDown,
		do: func(*testing.T, *proofEnv) error {
			return rewriteConfig("when_unavailable: cloud", "when_unavailable: wait")
		}},
	{name: "the switch lost", reason: localonly.SettingsUnread,
		do: func(*testing.T, *proofEnv) error { return os.WriteFile(flagConfig, []byte("ai: ["), 0o600) }},
	{name: "the model is back", reason: localonly.ServerDown, ends: true,
		do: func(_ *testing.T, e *proofEnv) error { return e.d.ClearLocalOutage(context.Background()) }},
	{name: "another model chosen", reason: localonly.ServerDown,
		do: func(*testing.T, *proofEnv) error { return rewriteConfig("model: qwen", "model: other") }},
	{name: "both providers forbidden", reason: localonly.ServerDown,
		do: func(t *testing.T, _ *proofEnv) error {
			policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"ollama"}})
			return nil
		}},
	{name: "Slack unticked",
		do: func(*testing.T, *proofEnv) error { return rewriteConfig("sources: [slack, ", "sources: [") }},
}

type sendingChange struct {
	name   string
	do     func(t *testing.T, e *proofEnv) error
	reason localonly.Reason
	ends   bool // the outage itself
}

func (c sendingChange) sends() bool { return c.reason == "" }

// apply makes the change right after a look, so nothing else can have shut sending.
func (c sendingChange) apply(t *testing.T, e *proofEnv) error {
	if err := e.lookAgain(); err != nil {
		return err
	}
	return c.do(t, e)
}

// requireCause asserts that the outage was no reason to stop, unless the change
// ended it.
func (c sendingChange) requireCause(t *testing.T, e *proofEnv) {
	t.Helper()
	if !c.ends {
		e.requireOutage(t, true)
		return
	}
	_, ok, err := e.d.LocalOutage()
	require.NoError(t, err)
	require.False(t, ok)
}

// The last check is asked for each attempt: what changed while Claude had the
// text holds for the reserve.
func TestLocalOnlyProof_SendingChangedBeforeTheReserve(t *testing.T) {
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
			held := e.heldClaude(t, quotaReply, func() error { return change.apply(t, e) })
			code, out := e.cli(t, "profile", "style-sample")
			require.NoError(t, <-held)
			change.requireCause(t, e)
			if !change.sends() {
				assert.NotZero(t, code)
				assert.Contains(t, out, change.reason.Text())
			}
			kinds := map[string]int{}
			for _, s := range e.cloud.starts(t) {
				if slices.Contains(marksIn(s.all), "slack/message") {
					kinds[s.kind]++
				}
			}
			want := map[string]int{"claude": 1}
			if change.sends() {
				want["codex"] = 1
			}
			assert.Equal(t, want, kinds)
			sent := sentCalls(t, e.d)
			require.Len(t, sent, 1, "the first attempt stays in the list, and it alone")
			assert.Equal(t, "claude", sent[0].Provider)
		})
	}
}

// waitsForAWorker: a call has passed the guard and waits in the pool. The pool
// tells nobody who waits, so the goroutines do.
func waitsForAWorker() bool {
	stacks := make([]byte, 4<<20)
	return bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("sessions.(*SessionPool).Acquire("))
}

// The same while the call waits for a free worker: it has not been sent yet.
func TestLocalOnlyProof_SendingChangedInTheQueue(t *testing.T) {
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
			gen, closeGen := cliPooledGenerator(e.cfg) // one worker
			defer closeGen()
			queued := make(chan error, 1)
			held := e.heldClaude(t, `{"type":"result","subtype":"success","is_error":false,"result":"[]"}`+"\n", func() error {
				go func() {
					_, _, _, err := gen.Generate(slackCall(), "s", "u "+mark("slack", "queued"), "")
					queued <- err
				}()
				for range 1000 {
					if waitsForAWorker() {
						return change.apply(t, e)
					}
					time.Sleep(5 * time.Millisecond)
				}
				return errors.New("the call never got to the queue")
			})
			nothingRaw := digest.WithSource(aiconsent.WithOwnerStarted(t.Context()), prompts.TargetsNextStep)
			_, _, _, err := gen.Generate(nothingRaw, "s", "u", "")
			require.NoError(t, err)
			require.NoError(t, <-held)
			err = <-queued
			got := marksIn(joinStarts(e.cloud.starts(t)))
			assert.Empty(t, sentCalls(t, e.d))
			change.requireCause(t, e)
			if change.sends() {
				require.NoError(t, err)
				assert.Equal(t, []string{"slack/queued"}, got)
				return
			}
			requireLocalWait(t, err)
			assert.EqualError(t, err, change.reason.Text())
			assert.Empty(t, got)
		})
	}
}

// A call that cannot be written to the list is not sent.
func TestLocalOnlyProof_SendingNeedsItsLine(t *testing.T) {
	for _, name := range []string{"digest generate", "tracks generate", "memory consolidate", "ideas mine", "transcript recap", "llm"} {
		t.Run(name, func(t *testing.T) {
			p := namedPath(t, name)
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, p.answers, longEnough)
			e.exec(t, `CREATE TRIGGER no_line BEFORE INSERT ON ai_local_sent BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			p.run(t, e)
			e.requireNothingSent(t)
			e.exec(t, `DROP TRIGGER no_line`)
			e.requireStillOpen(t)
		})
	}
}

// Chats, pictures, agents and sessions of a recipe, and the owner's lines stay
// shut while sending is open.
func TestLocalOnlyProof_SendingOpenChangesNothingElse(t *testing.T) {
	shut := slices.Concat(chatPaths, imagePaths, ownerLinePaths,
		slices.DeleteFunc(slices.Clone(recipePaths), func(p proofPath) bool { return !p.noLocal }))
	for _, provider := range []string{"claude", "codex"} {
		for _, p := range shut {
			t.Run(provider+" "+p.name, func(t *testing.T) {
				require.True(t, p.noLocal)
				e := newSendingEnv(t, proofRun{provider: provider, ticked: proofSources, server: serverDown}, p.answers, longEnough)
				p.run(t, e)
				if slices.ContainsFunc(recipePaths, func(r proofPath) bool { return r.name == p.name }) {
					e.requireRefused(t, p.name)
				}
				e.requireNothingSent(t)
				e.requireStillOpen(t)
			})
		}
	}
}

// requireRefused asserts that the recipe of path stopped at its call to a cloud
// model, and says why: the text it holds is kept on this Mac.
func (e *proofEnv) requireRefused(t *testing.T, path string) {
	t.Helper()
	const why, end = "Slack, Email and Meetings are kept on this Mac, and this run may have read them with ", "so it can no longer use a cloud model"
	if strings.HasPrefix(path, "plan.compose") {
		// The path drops what its command answers; the owner's copy is still there.
		code, out := e.cli(t, "day-plan", "generate")
		assert.NotZero(t, code)
		assert.Contains(t, out, "plan.compose(): "+why)
		assert.Contains(t, out, end)
	}
	var status, text string
	require.NoError(t, e.d.QueryRow(`SELECT status, error FROM automation_runs ORDER BY id DESC LIMIT 1`).Scan(&status, &text))
	assert.Equal(t, db.RunFailed, status)
	assert.Contains(t, text, why)
	assert.Contains(t, text, end)
}

// The tests of the first version that no table above holds, each run as it is
// with the choice "cloud", the model missing and, where something is ticked, no
// local server. A run ends with the control call.
func TestLocalOnlyProof_SendingOpenRunsTheFirstProof(t *testing.T) {
	afterTick = func(t *testing.T, e *proofEnv) {
		if len(tickedSources(e.cfg.AI.LocalOnly)) == 0 {
			return
		}
		gone := httptest.NewServer(http.NotFoundHandler())
		gone.Close()
		t.Setenv("WATCHTOWER_AI_OLLAMA_URL", gone.URL)
		e.chooseSending(t)
		e.missingFor(t, longEnough)
		ticked := flagConfig
		t.Cleanup(func() { // before the cleanups of the run's own workspace
			sent := sentCalls(t, e.d)
			if strings.Contains(t.Name(), "/ideas_mine/") {
				assert.Len(t, sent, len(e.rawCalls("claude")), "the mail digest runs before the recipe, and may be sent")
				for _, s := range sent {
					assert.Equal(t, prompts.IdeasDigestEmail, s.Tag, "only the mail digest may be sent")
				}
			} else {
				assert.Empty(t, sent)
			}
			if flagConfig == ticked { // else the run went on with a file that ticks nothing
				e.requireStillOpen(t)
			}
		})
	}
	t.Cleanup(func() { afterTick = nil })
	for name, test := range map[string]func(*testing.T){
		"Connectors":                      TestLocalOnlyProof_Connectors,
		"AgentOfARecipeReads":             TestLocalOnlyProof_AgentOfARecipeReads,
		"TheParentsFileDecides":           TestLocalOnlyProof_TheParentsFileDecides,
		"CloudModelBehindTheLocalAddress": TestLocalOnlyProof_CloudModelBehindTheLocalAddress,
		"RunErrorUnderAgent":              TestLocalOnlyProof_RunErrorUnderAgent,
	} {
		t.Run(name, test)
	}
}

// Every read tool, in this program's own loop with a cloud model behind it and
// through the servers a chat and an agent are given.
func TestLocalOnlyProof_SendingOpenToolsStayShut(t *testing.T) {
	e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
	seedTools(t, e)
	workbench := proofWorkbench(t, e)
	reg := buildToolRegistry(e.cfg, e.d)
	usesOf := func(offered func(p toolPath) bool) []toolUse {
		var uses []toolUse
		for _, p := range toolPaths {
			if offered(p) {
				uses = append(uses, toolUse{p.name, p.args(e)})
			}
		}
		require.NotEmpty(t, uses)
		return uses
	}
	visibleOn := func(surface string) func(toolPath) bool {
		return func(p toolPath) bool {
			tool, ok := reg.Get(p.name)
			require.True(t, ok, p.name)
			return tool.VisibleOn(surface)
		}
	}
	check := func(name string, uses []toolUse, results []string) {
		t.Helper()
		require.Len(t, results, len(uses), name)
		for i, text := range results {
			assert.Empty(t, marksIn(text), "%s: %s %s", name, uses[i].name, uses[i].args)
			holds := "kept on this Mac"
			if uses[i] == (toolUse{"get_track", rowArgs("track")(e)}) {
				holds = "Agree the budget" // the track stays, its quote is left out without a word
			}
			assert.Contains(t, text, holds, "%s: %s %s", name, uses[i].name, uses[i].args)
		}
	}
	for _, surface := range []string{"automation_editor", tools.SurfaceInboxTuning} {
		uses := usesOf(func(p toolPath) bool { return p.surface == surface })
		args := []string{"--config", flagConfig, "--chat", "--surface", surface}
		if surface == tools.SurfaceInboxTuning {
			args = append(args, "--conversation", "1", "--context-type", "inbox_tuning", "--context-id", "1")
		}
		check(surface+" server", uses, mcpResults(t, uses, args...))

		own := *e
		cfg := *e.cfg
		own.cfg = &cfg // cloudHTTPModel names another provider in it
		last := cloudHTTPModel(t, &own, uses)
		_, _, err := newRuntimeBQuerier(own.cfg, "llama", buildToolRegistry(own.cfg, e.d), tools.Binding{Surface: surface}, nil, false).
			QuerySync(t.Context(), "", "hi", "")
		require.NoError(t, err)
		check(surface+" loop", uses, toolResults(t, *last, uses))
	}
	plain, bench := usesOf(visibleOn("")), usesOf(visibleOn(tools.WorkbenchSurface))
	check("plain server", plain, mcpResults(t, plain, "--config", flagConfig))
	check("workbench server", bench, mcpResults(t, bench, "--config", flagConfig, "--workbench", fmt.Sprint(workbench)))
	e.requireNothingSent(t)
	e.requireStillOpen(t)
}

// Every command that can print raw text, run by a coding agent.
func TestLocalOnlyProof_SendingOpenCommandsStayShut(t *testing.T) {
	e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
	seedCommands(t, e)
	t.Setenv(agentEnvMarkers[0], "1")
	for _, p := range printPaths {
		args := p.args(e)
		_, out := e.cli(t, args...)
		assert.Empty(t, marksIn(out), "`watchtower %s` printed raw text to an agent", strings.Join(args, " "))
	}
	e.requireNothingSent(t)
	e.requireStillOpen(t)
}

// The commands of the local model print no raw text, after ticked data was sent
// too. TestLocalOnlyProof_EveryQuietCommandIsRun does not ask for them: they
// are in testdata/local_only_silent_commands.txt.
func TestLocalOnlyProof_SendingCommandsPrintNoRawText(t *testing.T) {
	e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
	e.requireStillOpen(t)
	silent := localOnlySilentCommands(t)
	for _, c := range []struct {
		path, args, holds string
		agent             bool
	}{
		{path: "ai local models", holds: "Muse Glimmer 1.5"},
		{path: "ai local models", args: "--json", holds: "muse-glimmer-1.5:30b"},
		{path: "ai local models", holds: "Muse Glimmer 1.5", agent: true},
		{path: "ai local pull", args: "acme", holds: "not a tested model"},
		{path: "ai local pull", args: "acme", holds: "download a local model", agent: true},
		{path: "ai local sent", holds: "digest.channel"},
		{path: "ai local sent", args: "--json", holds: `"digest.channel"`},
		{path: "ai local sent", holds: "digest.channel", agent: true},
		{path: "ai local status", holds: "Claude or Codex", agent: true},
	} {
		assert.Contains(t, silent, c.path)
		t.Run(strings.TrimSpace(fmt.Sprintf("%s %s agent=%v", c.path, c.args, c.agent)), func(t *testing.T) {
			if c.agent {
				t.Setenv(agentEnvMarkers[0], "1")
			}
			_, out := e.cli(t, strings.Fields(c.path+" "+c.args)...)
			assert.Contains(t, out, c.holds)
			assert.Empty(t, marksIn(out))
		})
	}
}

// The always-on host waits, whatever its files say.
func TestLocalOnlyProof_SendingOpenHostWaits(t *testing.T) {
	for _, name := range []string{"llm", "waiting recaps of the daemon"} {
		t.Run(name, func(t *testing.T) {
			p := namedPath(t, name)
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, p.answers, longEnough)
			primary := os.Getenv(hub.EnvHubDir)
			onAlwaysOnHost(t)
			p.run(t, e)
			e.requireNothingSent(t)
			t.Setenv(hub.EnvHubDir, primary)
			e.requireStillOpen(t)
		})
	}
}

// A cycle of the daemon with the pipelines it is really wired with: while
// sending is open the cloud gets each of its raw calls, each with a line; on
// the always-on host none. The log holds no raw text.
func TestLocalOnlyProof_SendingDaemonCycle(t *testing.T) {
	for _, host := range []bool{false, true} {
		t.Run(fmt.Sprintf("always-on host=%v", host), func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, []answer{{text: "no JSON"}}, longEnough)
			if host {
				onAlwaysOnHost(t)
			}
			daemonWork(t, e)
			waits := filepath.Join(t.TempDir(), "guard.log") // the guard writes to the standard logger
			f, err := os.Create(waits)
			require.NoError(t, err)
			before := log.Writer()
			log.SetOutput(f)
			t.Cleanup(func() {
				log.SetOutput(before)
				_ = f.Close()
			})
			daemonCycle(t, e)
			guard, err := os.ReadFile(waits)
			require.NoError(t, err)
			raw, err := os.ReadFile(syncLogFilePath(e.cfg))
			require.NoError(t, err)
			t.Logf("guard:\n%s\nlog:\n%s", guard, raw)
			assert.Empty(t, marksIn(string(raw)+string(guard)))
			if host {
				for _, tag := range daemonRawTags {
					if tag != prompts.MeetingChapters { // the first call of a recording that waits ends its turn
						assert.Contains(t, string(guard), "local model: "+tag+" waits: ", "the cycle did not get to this call")
					}
				}
				e.requireNothingSent(t)
				e.requireOutage(t, true)
				return
			}
			assert.Subset(t, e.cloud.calls.cloudTags(), daemonRawTags)
			assert.Equal(t, proofSources, sourcesIn(marksIn(joinStarts(e.cloud.starts(t)))))
			e.requireListed(t, localonly.ServerDown)
		})
	}
}

// listedModel is a server on this Mac that lists the model "qwen" while its
// value is true. It is set in the environment, as newLocalModel does.
func listedModel(t *testing.T) *atomic.Bool {
	t.Helper()
	listed := &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/tags" && listed.Load():
			_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest","size":4000000000,"details":{"format":"gguf"}}]}`)
		case r.URL.Path == "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"other:latest","model":"other:latest","size":4000000000,"details":{"format":"gguf"}}]}`)
		case r.URL.Path == "/api/show" && listed.Load():
			_, _ = io.WriteString(w, `{"details":{"format":"gguf"},"model_info":{"general.architecture":"qwen","qwen.context_length":131072}}`)
		case r.URL.Path == "/api/show":
			noSuchModel(w)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return listed
}

// The server runs and does not list the model: missing, too, with a reason of
// its own in the list.
func TestLocalOnlyProof_SendingModelNotInstalled(t *testing.T) {
	for _, name := range []string{"llm", "digest generate"} {
		t.Run(name, func(t *testing.T) {
			p := namedPath(t, name)
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources}, p.answers, longEnough)
			listedModel(t)
			e.missingFor(t, longEnough) // on this server
			p.run(t, e)
			assert.Subset(t, marksIn(joinStarts(e.cloud.starts(t))), p.shows)
			assert.NotEmpty(t, sentCalls(t, e.d))
			e.requireListed(t, localonly.ModelMissing)
		})
	}
}

// The server finds the model under a name it does not list: the model is there,
// so nothing is sent, however long the row says it has been missing, and the
// daemon's look ends the count. The same when the server does not say.
func TestLocalOnlyProof_SendingNotForAnUnlistedName(t *testing.T) {
	for name, show := range map[string]func(w http.ResponseWriter){
		"found":         func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"model_info":{"a":1}}`) },
		"HTTP 500":      func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
		"no such page":  func(w http.ResponseWriter) { http.Error(w, "404 page not found", http.StatusNotFound) },
		"not described": func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{}`) },
	} {
		t.Run(name, func(t *testing.T) {
			const spelled = "registry.ollama.ai/library/qwen"
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil, longEnough)
			require.NoError(t, rewriteConfig("model: qwen", "model: "+spelled))
			var err error
			e.cfg, err = config.Load(flagConfig)
			require.NoError(t, err)
			require.Equal(t, spelled, e.cfg.AI.LocalOnly.Model)
			gone := &atomic.Bool{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/tags":
					_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest"}]}`)
				case r.URL.Path == "/api/show" && gone.Load():
					noSuchModel(w)
				case r.URL.Path == "/api/show":
					show(w)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
			e.missingFor(t, longEnough)

			_, _, _, err = cliGenerator(e.cfg).Generate(slackCall(), "s", "u "+mark("slack", "unlisted"), "")
			requireLocalWait(t, err)
			e.requireNothingSent(t)
			e.requireOutage(t, true)
			newOutageWatch(e.d, log.New(testWriter{t}, "", 0)).Look(t.Context())
			_, ok, err := e.d.LocalOutage()
			require.NoError(t, err)
			assert.False(t, ok, "the count goes on")

			gone.Store(true) // now the server says so itself
			e.missingFor(t, longEnough)
			e.requireStillOpen(t)
		})
	}
}

// The row is the daemon's own: its watch looks once a minute for half an hour,
// and only then is a call sent. A look that finds the model ends that.
func TestLocalOnlyProof_SendingAfterTheDaemonsCount(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	listed := listedModel(t)
	e.chooseSending(t)
	watch := newOutageWatch(e.d, log.New(testWriter{t}, "", 0))
	start := time.Now()
	var now time.Time
	watch.Now = func() time.Time { return now }
	// A count of the given minutes that ends now, the time the guard goes by.
	count := func(minutes int) {
		watch.Reset()
		for left := minutes; left >= 0; left-- {
			now = start.Add(-time.Duration(left) * time.Minute)
			watch.Look(t.Context())
		}
	}
	call := func() error {
		_, _, _, err := cliGenerator(e.cfg).Generate(slackCall(), "s", "u "+mark("slack", "counted"), "")
		return err
	}

	count(29)
	requireLocalWait(t, call())
	e.requireNothingSent(t)
	e.requireOutage(t, false)

	count(31)
	require.NoError(t, call())
	assert.Equal(t, []string{"slack/counted*1"}, e.markedStarts(t))
	e.requireListed(t, localonly.ModelMissing)

	listed.Store(true)
	watch.Look(t.Context())
	_, ok, err := e.d.LocalOutage()
	require.NoError(t, err)
	assert.False(t, ok, "the model is back")
	listed.Store(false)
	requireLocalWait(t, call())
	assert.Len(t, sentCalls(t, e.d), 1)
}
