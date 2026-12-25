package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	t.Setenv(hub.EnvHubDir, t.TempDir()) // linked to no always-on host
	require.NoError(t, rewriteConfig("local_only: {enabled: true,", "local_only: {enabled: true, when_unavailable: cloud,"))
	var err error
	e.cfg, err = config.Load(flagConfig)
	require.NoError(t, err)
	require.True(t, e.cfg.AI.LocalOnly.SendsWhenUnavailable())
	ai, err := localOnlySettings()
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, e.d.SaveLocalOutage(db.LocalOutage{Since: now.Add(-missing), Seen: now, Server: ai.OllamaURL, Model: ai.LocalOnly.Model}))
	return e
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
// string a start, sorted.
func (e *proofEnv) markedStarts(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, s := range e.cloud.starts(t) {
		if marks := marksIn(s.all); len(marks) > 0 {
			out = append(out, strings.Join(marks, " "))
		}
	}
	slices.Sort(out)
	return out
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

// requireListed asserts that the list has one line for each call of ticked
// data each provider got, and that the lines hold no raw text.
func (e *proofEnv) requireListed(t *testing.T) {
	t.Helper()
	sent := sentCalls(t, e.d)
	assert.Empty(t, marksIn(fmt.Sprintf("%+v", sent)), "the list holds raw text")
	outage, ok, err := e.d.LocalOutage()
	require.NoError(t, err)
	require.True(t, ok)
	listed := map[string][]string{}
	for _, s := range sent {
		listed[s.Provider] = append(listed[s.Provider], s.Tag)
		row, _ := digest.LocalCallFor(s.Tag)
		for _, source := range s.Sources {
			assert.Contains(t, e.ticked, source, s.Tag)
		}
		for _, raw := range row.Raw {
			if slices.Contains(e.ticked, string(raw)) {
				assert.Contains(t, s.Sources, string(raw), s.Tag)
			}
		}
		assert.Equal(t, "server_down", s.Reason, s.Tag)
		assert.Equal(t, outage.Since.UTC().Format(time.RFC3339), s.Outage, s.Tag)
	}
	for _, provider := range []string{"claude", "codex"} {
		slices.Sort(listed[provider])
		assert.Equal(t, e.rawCalls(provider), listed[provider], "one line for each call %s got", provider)
		delete(listed, provider)
	}
	assert.Empty(t, listed, "lines that name no provider of the run")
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
	before := len(sentCalls(t, e.d))
	_, _, _, err = cliGenerator(cfg).Generate(slackCall(), "s", "u "+mark("slack", "control"), "")
	require.NoError(t, err)
	assert.Len(t, sentCalls(t, e.d), before+1)
	assert.Contains(t, marksIn(joinStarts(e.cloud.starts(t))), "slack/control")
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
				require.Subset(t, strings.Fields(strings.Join(starts, " ")), p.shows)
			})
			for _, provider := range []string{"claude", "codex"} {
				t.Run(provider, func(t *testing.T) {
					e := newSendingEnv(t, proofRun{provider: provider, ticked: proofSources, server: serverDown}, p.answers, longEnough)
					p.run(t, e)
					assert.Equal(t, calls, slices.Sorted(slices.Values(e.cloud.calls.cloudTags())))
					assert.Equal(t, starts, e.markedStarts(t), "each marker reaches the cloud exactly as often as with nothing ticked")
					assert.NotEmpty(t, sentCalls(t, e.d))
					e.requireListed(t)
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
	e.requireListed(t)
}

// quotaReply is Claude's answer when the plan's limit is used up.
const quotaReply = `{"type":"result","subtype":"error_during_execution","is_error":true,"error":{"type":"usage_limit_reached"},"result":"quota"}` + "\n"

// claudeOutOfQuota makes every start of Claude fail with quotaReply.
func (f *cloudFakes) claudeOutOfQuota(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(f.dir, "replies", "claude.*.out"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, file := range files {
		require.NoError(t, os.WriteFile(file, []byte(quotaReply), 0o600))
	}
}

// With Claude out of quota the reserve gets the text: two attempts, two lines,
// and no copy beside them.
func TestLocalOnlyProof_SendingWithTheReserve(t *testing.T) {
	for _, name := range []string{"digest generate", "tracks generate", "memory consolidate", "ideas mine", "transcript recap", "llm"} {
		t.Run(name, func(t *testing.T) {
			p := namedPath(t, name)
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, p.answers, longEnough)
			e.cloud.claudeOutOfQuota(t)
			p.run(t, e)
			e.requireListed(t)
			var byCodex string
			kinds := map[string]int{}
			for _, s := range e.cloud.starts(t) {
				if len(marksIn(s.all)) > 0 {
					kinds[s.kind]++
				}
				if s.kind == "codex" {
					byCodex += s.all
				}
			}
			assert.Subset(t, marksIn(byCodex), p.shows, "the reserve does the work")
			assert.Equal(t, 1, kinds["claude"], "Claude is asked once, then known to be out of quota")
			assert.Len(t, sentCalls(t, e.d), len(e.rawCalls("claude"))+len(e.rawCalls("codex")))
			assert.LessOrEqual(t, kinds["claude"]+kinds["codex"], len(sentCalls(t, e.d)), "a copy that is in no line")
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
				e.cli(t, args...)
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
// worker. The next provider gets nothing then, unless the source was unticked.
var changes = []struct {
	name  string
	do    func(e *proofEnv) error
	sends bool
}{
	{name: "back to Wait", do: func(*proofEnv) error { return rewriteConfig("when_unavailable: cloud", "when_unavailable: wait") }},
	{name: "the switch lost", do: func(*proofEnv) error { return os.WriteFile(flagConfig, []byte("ai: ["), 0o600) }},
	{name: "the model is back", do: func(e *proofEnv) error { return e.d.ClearLocalOutage(context.Background()) }},
	{name: "another model chosen", do: func(*proofEnv) error { return rewriteConfig("model: qwen", "model: other") }},
	{name: "Slack unticked", do: func(*proofEnv) error { return rewriteConfig("sources: [slack, ", "sources: [") }, sends: true},
}

// The last check is asked for each attempt: what changed while Claude had the
// text holds for the reserve.
func TestLocalOnlyProof_SendingChangedBeforeTheReserve(t *testing.T) {
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
			held := e.heldClaude(t, quotaReply, func() error { return change.do(e) })
			e.cli(t, "profile", "style-sample")
			require.NoError(t, <-held)
			kinds := map[string]int{}
			for _, s := range e.cloud.starts(t) {
				if slices.Contains(marksIn(s.all), "slack/message") {
					kinds[s.kind]++
				}
			}
			want := map[string]int{"claude": 1}
			if change.sends {
				want["codex"] = 1
			}
			assert.Equal(t, want, kinds)
			sent := sentCalls(t, e.d)
			require.Len(t, sent, 1, "the first attempt stays in the list, and it alone")
			assert.Equal(t, "claude", sent[0].Provider)
		})
	}
}

// The same while the call waits for a free worker: it has not been sent yet.
func TestLocalOnlyProof_SendingChangedInTheQueue(t *testing.T) {
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			e := newSendingEnv(t, proofRun{provider: "claude", ticked: proofSources, server: serverDown}, nil, longEnough)
			gen, closeGen := cliPooledGenerator(e.cfg) // one worker
			defer closeGen()
			queued := make(chan error, 1)
			lock := filepath.Join(e.ws, "ai-local.lock")
			held := e.heldClaude(t, `{"type":"result","subtype":"success","is_error":false,"result":"[]"}`+"\n", func() error {
				go func() {
					_, _, _, err := gen.Generate(slackCall(), "s", "u "+mark("slack", "queued"), "")
					queued <- err
				}()
				for range 1000 { // the guard holds the lock while its call waits for the worker
					if taken, err := fsutil.ProbeLockFile(lock); err == nil && taken {
						time.Sleep(50 * time.Millisecond)
						return change.do(e)
					}
					time.Sleep(5 * time.Millisecond)
				}
				return errors.New("the queued call never took the lock")
			})
			nothingRaw := digest.WithSource(aiconsent.WithOwnerStarted(t.Context()), prompts.TargetsNextStep)
			_, _, _, err := gen.Generate(nothingRaw, "s", "u", "")
			require.NoError(t, err)
			require.NoError(t, <-held)
			err = <-queued
			got := marksIn(joinStarts(e.cloud.starts(t)))
			assert.Empty(t, sentCalls(t, e.d))
			if change.sends {
				require.NoError(t, err)
				assert.Equal(t, []string{"slack/queued"}, got)
				return
			}
			requireLocalWait(t, err)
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
				e.requireNothingSent(t)
				e.requireStillOpen(t)
			})
		}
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
	check := func(name string, results []string) {
		t.Helper()
		all := strings.Join(results, "\n")
		assert.Empty(t, marksIn(all), name)
		assert.Contains(t, all, "kept on this Mac", name)
	}
	for _, surface := range []string{"automation_editor", tools.SurfaceInboxTuning} {
		uses := usesOf(func(p toolPath) bool { return p.surface == surface })
		args := []string{"--config", flagConfig, "--chat", "--surface", surface}
		if surface == tools.SurfaceInboxTuning {
			args = append(args, "--conversation", "1", "--context-type", "inbox_tuning", "--context-id", "1")
		}
		check(surface+" server", mcpResults(t, uses, args...))

		own := *e
		cfg := *e.cfg
		own.cfg = &cfg // cloudHTTPModel names another provider in it
		last := cloudHTTPModel(t, &own, uses)
		_, _, err := newRuntimeBQuerier(own.cfg, "llama", buildToolRegistry(own.cfg, e.d), tools.Binding{Surface: surface}, nil, false).
			QuerySync(t.Context(), "", "hi", "")
		require.NoError(t, err)
		check(surface+" loop", toolResults(t, *last, uses))
	}
	check("plain server", mcpResults(t, usesOf(visibleOn("")), "--config", flagConfig))
	check("workbench server", mcpResults(t, usesOf(visibleOn(tools.WorkbenchSurface)), "--config", flagConfig, "--workbench", fmt.Sprint(workbench)))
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
			daemonCycle(t, e)
			raw, err := os.ReadFile(syncLogFilePath(e.cfg))
			require.NoError(t, err)
			t.Logf("log:\n%s", raw)
			assert.Empty(t, marksIn(string(raw)))
			if host {
				e.requireNothingSent(t)
				return
			}
			assert.Subset(t, e.cloud.calls.cloudTags(), daemonRawTags)
			assert.Equal(t, proofSources, sourcesIn(marksIn(joinStarts(e.cloud.starts(t)))))
			e.requireListed(t)
		})
	}
}
