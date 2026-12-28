package cmd

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/db"
	"watchtower/internal/media"
)

// markedImage opens a picture that holds marker after its last chunk, where a
// decoder does not look and the bytes sent keep it.
type markedImage struct{ marker string }

// Open implements media.Opener.
func (m markedImage) Open(context.Context, db.MediaItem, int64) (io.ReadCloser, string, error) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	seed := uint32(len(m.marker))
	for i := range img.Pix {
		seed = seed*1664525 + 1013904223
		img.Pix[i] = byte(seed >> 24)
	}
	img.Set(0, 0, color.Black)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, "", err
	}
	b.WriteString(m.marker)
	return io.NopCloser(&b), "image/png", nil
}

// imagePaths send a picture of a message and of two mails.
var imagePaths = []proofPath{
	{name: "pictures", noLocal: true, tags: []string{"media.describe"}, shows: []string{"email/gmailpicture", "email/imappicture", "slack/picture"},
		run: func(t *testing.T, e *proofEnv) {
			gen := cliGenerator(e.cfg)
			p := newMediaPipeline(e.cfg, e.d, gen, log.New(io.Discard, "", 0))
			var ts string
			require.NoError(t, e.d.QueryRow(`SELECT ts FROM messages LIMIT 1`).Scan(&ts))
			for _, pic := range []struct {
				kind, marker, columns string
				ref                   []any
			}{
				{"slack", mark("slack", "picture"), "slack_channel_id, slack_ts, imap_uid", []any{"C1", ts, nil}},
				{"gmail", mark("email", "gmailpicture"), "gmail_account_id, gmail_message_id, imap_uid", []any{e.ids["gmail"], "m1", nil}},
				{"imap", mark("email", "imappicture"), "imap_account_id, imap_uidvalidity, imap_uid", []any{e.ids["imap"], 1, 7}},
			} {
				p.Openers[pic.kind] = markedImage{pic.marker}
				e.exec(t, `INSERT INTO media_items (kind, parent_kind, parent_key, locator, name, media_type, scope, content_at, `+pic.columns+`)
					VALUES ('image', ?, ?, 'file:1', 'chart.png', 'image/png', ?, ?, ?, ?, ?)`,
					append([]any{pic.kind, pic.kind + ":1", pic.kind, utc(time.Now())}, pic.ref...)...)
			}
			_, err := p.Run(t.Context(), time.Minute)
			require.NoError(t, err)
		}},
}

func TestLocalOnlyProof_Pictures(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		for _, p := range imagePaths {
			t.Run(provider+" "+p.name, func(t *testing.T) { prove(t, p, provider) })
		}
	}
}

// readsAll is a script's read of one text of each source into seen.
func readsAll(e *proofEnv) string {
	return fmt.Sprintf(`const seen = (JSON.stringify(tool("list_messages", {channel: "backend", limit: 50})) +
  JSON.stringify(tool("get_email", {account: "gmail:%d", id: "m1"})) + JSON.stringify(tool("get_transcript", {id: %d}))).replace(/%%/g, "");
`, e.ids["gmail"], e.ids["transcript"])
}

const readsAllPermissions = "  - tool:list_messages\n  - tool:get_email\n  - tool:get_transcript\n"

// runRecipe runs a recipe of the owner that read raw text of every source.
func runRecipe(t *testing.T, e *proofEnv, permissions, script string, opts automationstest.SeedOptions) *db.AutomationRun {
	t.Helper()
	return runAutomation(t, e, seedRecipe(t, e, permissions, readsAll(e)+script, opts))
}

// readRefusal is in the refusal of a call to a cloud model after a read
// (tools.KeptAfterRead). A recipe that broke for another reason sends nothing
// either, and would prove nothing.
const readRefusal = "this run may have read"

// wantRefused checks that run ended with that refusal while anything is ticked.
func wantRefused(t *testing.T, e *proofEnv, run *db.AutomationRun) {
	t.Helper()
	if len(e.ticked) > 0 {
		assert.Equal(t, db.RunFailed, run.Status)
		assert.Contains(t, run.Error, readRefusal)
	}
}

// wantWorked checks that run got its answer, on this Mac or in the cloud.
func wantWorked(t *testing.T, e *proofEnv, run *db.AutomationRun) {
	t.Helper()
	if e.server == serverUp {
		assert.Equal(t, db.RunSucceeded, run.Status, run.Error)
	}
}

// runKept runs a recipe twice: the first run reads every source and keeps the
// text in its state, the second reads none and hands over what was kept.
func runKept(t *testing.T, e *proofEnv, permissions, script string, opts automationstest.SeedOptions) {
	t.Helper()
	id := seedRecipe(t, e, permissions, keepsAll(e)+script, opts)
	first := runAutomation(t, e, id)
	require.Equal(t, db.RunSucceeded, first.Status, first.Error)
	require.Empty(t, e.cloud.starts(t), "the first run only keeps the text")
	second := runAutomation(t, e, id)
	wantRefused(t, e, second)
	if len(e.ticked) > 0 {
		assert.Contains(t, second.Error, "with state.get()")
	}
}

// keepsAll ends a script's first run once it kept what it read; a later run has
// the text in kept.
func keepsAll(e *proofEnv) string {
	return `const kept = state.get("seen");
if (kept === undefined) {
` + readsAll(e) + `state.set("seen", seen);
return "kept";
}
`
}

func seedRecipe(t *testing.T, e *proofEnv, permissions, script string, opts automationstest.SeedOptions) int64 {
	t.Helper()
	recipe := "---\nname: Proof\ntrigger:\n  manual: true\npermissions:\n" + readsAllPermissions + permissions +
		"outputs: [report]\n---\nA recipe of the proof.\n\n```js\n" + script + "\n```\n"
	opts.Slug = "proof"
	return automationstest.SeedAutomation(t, e.d, recipe, opts).ID
}

// runAutomation runs automation once and returns the run. A session() step waits
// for the app, which starts a cloud agent with what the step holds: that is
// recorded as sent, and the run ends there.
func runAutomation(t *testing.T, e *proofEnv, automation int64) *db.AutomationRun {
	t.Helper()
	id, _, err := e.d.EnqueueAutomationRun(db.EnqueueRequest{AutomationID: automation, Trigger: db.TriggerManual, Now: time.Now()})
	require.NoError(t, err)
	stored := func() *db.AutomationRun {
		run, err := e.d.GetAutomationRun(id)
		require.NoError(t, err)
		return run
	}
	gen, closeGen := cliPooledGenerator(e.cfg)
	defer closeGen()
	exec := automations.NewExecutor(e.d, automationBackends(e.cfg, e.d, gen), automations.ExecutorOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := exec.ExecuteInline(ctx, id)
		ended <- err
	}()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case err := <-ended:
			require.NoError(t, err)
			return stored()
		case <-poll.C:
		}
		pending, err := e.d.PendingAutomationSessionSteps()
		require.NoError(t, err)
		if len(pending) > 0 {
			e.cloud.record(t, fmt.Sprintf("%+v", pending))
			cancel()
			<-ended
			return stored()
		}
	}
}

// ownCopy replaces the shipped recipe of built-in id with the owner's copy:
// script may use seen, what the copy read of every source.
func ownCopy(t *testing.T, e *proofEnv, id, trigger, permissions, script string) {
	t.Helper()
	path := builtin.OwnerCopyPath(e.ws, id)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("---\nname: Mine\ntrigger:\n  sync: "+trigger+"\npermissions:\n"+permissions+readsAllPermissions+
		"---\nThe owner's copy.\n\n```js\n"+readsAll(e)+script+"\n```\n"), 0o600))
	a := e.builtinRow(t, id)
	require.True(t, a.Overridden)
	require.Empty(t, a.ParseError)
	require.NoError(t, e.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))
	e.moved(t, id)
}

// readBy are the markers readsAll brings into a script.
var readBy = []string{"email/body", "email/subject", "meetings/transcript", "slack/message"}

// recipePaths are the calls a script makes with text it read.
var recipePaths = []proofPath{
	{name: "llm", tags: []string{"automation.llm"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wantWorked(t, e, runRecipe(t, e, "  - llm:light\n", `return llm("Sum up: " + seen);`, automationstest.SeedOptions{}))
	}},
	{name: "llm with input", tags: []string{"automation.llm"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wantWorked(t, e, runRecipe(t, e, "  - llm:light\n", `return llm("Sum up", {input: {text: seen}});`, automationstest.SeedOptions{}))
	}},
	{name: "llm strong", tags: []string{"automation.llm.strong"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wantWorked(t, e, runRecipe(t, e, "  - llm:strong\n", `return llm("Sum up: " + seen, {tier: "strong"});`, automationstest.SeedOptions{}))
	}},
	{name: "agent", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wantRefused(t, e, runRecipe(t, e, "  - agent:run\n  - llm:light\n", `return agent("Handle this: " + seen).text;`, automationstest.SeedOptions{}))
	}},
	{name: "agent, whatever the script says it read", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wantRefused(t, e, runRecipe(t, e, "  - agent:run\n  - llm:light\n",
			`try { throw new Error(seen); } catch (err) { return agent("Handle: " + err.message).text; }`, automationstest.SeedOptions{}))
	}},
	{name: "session", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wb := proofWorkbench(t, e)
		wantRefused(t, e, runRecipe(t, e, "  - session:start\n",
			`return session({prompt: "Handle this: " + seen.slice(0, 1500) + seen.slice(-1500), wait: "none"}).status;`,
			automationstest.SeedOptions{Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}}))
	}},
	{name: "agent with text an earlier run kept", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		runKept(t, e, "  - agent:run\n  - llm:light\n", `return agent("Handle this: " + kept).text;`, automationstest.SeedOptions{})
	}},
	{name: "agent with all an earlier run kept", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		runKept(t, e, "  - agent:run\n  - llm:light\n", `return agent("Handle this: " + JSON.stringify(state.all())).text;`, automationstest.SeedOptions{})
	}},
	{name: "session with text an earlier run kept", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		wb := proofWorkbench(t, e)
		runKept(t, e, "  - session:start\n", `return session({prompt: "Handle this: " + kept.slice(0, 1500) + kept.slice(-1500), wait: "none"}).status;`,
			automationstest.SeedOptions{Scope: automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: wb}})
	}},
	{name: "brief.compose with text the script read", tags: []string{"briefing.daily"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		ownCopy(t, e, morningBriefID, "morning_brief", "  - builtin:brief.compose\n", `brief.compose({prompt: builtin.defaultPrompt("brief") + "\nAlso:\n" + seen});`)
		e.cli(t, "briefing", "generate")
	}},
	{name: "plan.compose with text the script read", noLocal: true, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		ownCopy(t, e, morningBriefID, "morning_brief", "  - builtin:brief.compose\n  - builtin:plan.compose\n",
			`plan.compose({prompt: builtin.defaultPrompt("plan") + "\nAlso:\n" + seen});`)
		code, out := e.cli(t, "day-plan", "generate")
		if len(e.ticked) > 0 {
			assert.NotZero(t, code)
			assert.Contains(t, out, readRefusal)
		}
	}},
	{name: "tracks.extract with text the script read", shows: readBy, run: func(t *testing.T, e *proofEnv) {
		ownCopy(t, e, trackMyThreadsID, "tracks", "  - builtin:tracks.extract\n", `tracks.extract({prompt: builtin.defaultPrompt("extract") + "\nAlso:\n" + seen});`)
		e.cli(t, "tracks", "generate")
	}},
	{name: "ideas.consolidate with text the script read", shows: readBy, run: func(t *testing.T, e *proofEnv) {
		ownCopy(t, e, ideaFinderID, "ideas", "  - builtin:ideas.consolidate\n", `ideas.consolidate({prompt: builtin.defaultPrompt("consolidate") + "\nAlso:\n" + seen});`)
		e.cli(t, "ideas", "mine")
	}},
	{name: "reaction.compose with text the script read", shows: readBy, run: func(t *testing.T, e *proofEnv) {
		markedReaction(t, e)
		ownCopy(t, e, reactionsID, "reactions", "  - builtin:reaction.compose\n", `reaction.compose({prompt: builtin.defaultPrompt("compose") + "\nAlso:\n" + seen});`)
		e.cli(t, "reaction-commands", "poll")
	}},
	{name: "track.scan with text the script read", tags: []string{"customtrack.run"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		scanMine(t, e, scansWhatItRead(e))
	}},
	{name: "track.scan with text an earlier run kept", tags: []string{"customtrack.run"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		id := scanMine(t, e, keepsAll(e)+"track.scan({ instruction: instruction + kept });")
		require.Empty(t, e.cloud.starts(t), "the first run only keeps the text")
		e.cli(t, "tracks", "scan", fmt.Sprint(id))
	}},
	{name: "track.scan over the past with text the script read", tags: []string{"customtrack.shortlist"}, shows: readBy, run: func(t *testing.T, e *proofEnv) {
		scanMine(t, e, scansWhatItRead(e), "--since", utc(time.Now().AddDate(0, 0, -20)))
	}},
}

// scansWhatItRead adds what the script read to the instruction.
func scansWhatItRead(e *proofEnv) string {
	return readsAll(e) + "track.scan({ instruction: instruction + seen });"
}

// scanMine scans a track in whose watch recipe the owner put script in place of
// the scan, and returns the track's id.
func scanMine(t *testing.T, e *proofEnv, script string, args ...string) int {
	t.Helper()
	e.moved(t, customTracksID)
	id, a := e.watchedTrack(t, "the budget")
	e.exec(t, `UPDATE tracks SET last_run_at = ? WHERE id = ?`, utc(time.Now().Add(-time.Hour)), id)
	text, err := os.ReadFile(a.Path)
	require.NoError(t, err)
	mine := strings.Replace(string(text), "track.scan({ instruction });", script, 1)
	mine = strings.Replace(mine, "permissions:\n", "permissions:\n"+readsAllPermissions, 1)
	require.NotEqual(t, string(text), mine)
	a = e.handEdit(t, a, []byte(mine))
	require.Empty(t, a.ParseError)
	require.NoError(t, e.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))
	e.cli(t, append([]string{"tracks", "scan", fmt.Sprint(id)}, args...)...)
	return id
}

// The track keeps the instruction its scan was given, for the owner's screen. An
// agent that reads the track gets it only while no source the recipe may read is
// ticked.
func TestLocalOnlyProof_WatchInstructionStaysOnThisMac(t *testing.T) {
	scan := "track.scan({ instruction: instruction + "
	for name, script := range map[string]func(e *proofEnv) string{
		"read in this run":        scansWhatItRead,
		"kept by an earlier run":  func(e *proofEnv) string { return keepsAll(e) + scan + "kept });" },
		"all an earlier run kept": func(e *proofEnv) string { return keepsAll(e) + scan + "JSON.stringify(state.all()) });" },
	} {
		for _, ticked := range [][]string{nil, proofSources} {
			t.Run(name+", ticked "+strings.Join(ticked, "+"), func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude", ticked: ticked}, nil)
				id := scanMine(t, e, script(e))
				e.cli(t, "tracks", "scan", fmt.Sprint(id))
				assert.NotEmpty(t, marksIn(joinStarts(e.cloud.starts(t))+e.local.payload()), "a scan had the text")
				tr, err := e.d.GetTrackByID(id)
				require.NoError(t, err)
				assert.Subset(t, marksIn(tr.Instruction), readBy, "the owner's screen shows it")
				for _, text := range mcpResults(t, []toolUse{{"get_track", fmt.Sprintf(`{"id":%d}`, id)}, {"list_tracks", `{}`}}, "--config", flagConfig) {
					assert.Contains(t, text, "Refund decision")
					if len(ticked) == 0 {
						assert.Subset(t, marksIn(text), readBy)
						continue
					}
					assert.Empty(t, marksIn(text))
					assert.Contains(t, text, "kept on this Mac")
				}
			})
		}
	}
}

// A watch that lost its read permissions still scans with what it kept before.
func TestLocalOnlyProof_WatchInstructionAfterThePermissionIsGone(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	id := scanMine(t, e, keepsAll(e)+"track.scan({ instruction: instruction + kept });")
	tr, err := e.d.GetTrackByID(id)
	require.NoError(t, err)
	a, err := e.d.GetAutomation(tr.AutomationID)
	require.NoError(t, err)
	text, err := os.ReadFile(a.Path)
	require.NoError(t, err)
	require.Contains(t, string(text), readsAllPermissions)
	a = e.handEdit(t, a, []byte(strings.Replace(string(text), readsAllPermissions, "", 1)))
	require.Empty(t, a.ParseError)
	require.NoError(t, e.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, time.Now()))
	e.cli(t, "tracks", "scan", fmt.Sprint(id))
	tr, err = e.d.GetTrackByID(id)
	require.NoError(t, err)
	require.Subset(t, marksIn(tr.Instruction), readBy, "the owner's screen shows it")
	for _, text := range mcpResults(t, []toolUse{{"get_track", fmt.Sprintf(`{"id":%d}`, id)}, {"list_tracks", `{}`}}, "--config", flagConfig) {
		assert.Contains(t, text, "Refund decision")
		assert.Empty(t, marksIn(text))
		assert.Contains(t, text, "kept on this Mac")
	}
}

// The track of a watch outlives its recipe and keeps the last instruction, with
// nothing left to tell what the recipe read.
func TestLocalOnlyProof_WatchInstructionAfterTheRecipeIsGone(t *testing.T) {
	for name, remove := range map[string]func(t *testing.T, e *proofEnv, a *db.Automation){
		"file removed": func(t *testing.T, e *proofEnv, a *db.Automation) {
			require.NoError(t, os.Remove(a.Path))
			_, err := automations.NewIndexer(e.d, e.ws, automations.RealClock{}).RescanPersonal(t.Context())
			require.NoError(t, err)
			_, err = e.d.UnbindRemovedWatchTracks()
			require.NoError(t, err)
		},
		"deleted": func(t *testing.T, e *proofEnv, a *db.Automation) {
			require.NoError(t, e.d.DeleteIdleAutomation(a.ID, db.NoPushBase, time.Now()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
			id := scanMine(t, e, scansWhatItRead(e))
			tr, err := e.d.GetTrackByID(id)
			require.NoError(t, err)
			a, err := e.d.GetAutomation(tr.AutomationID)
			require.NoError(t, err)
			remove(t, e, a)
			tr, err = e.d.GetTrackByID(id)
			require.NoError(t, err)
			require.Zero(t, tr.AutomationID)
			require.Subset(t, marksIn(tr.Instruction), readBy, "the owner's screen shows it")
			calls := []toolUse{{"get_track", fmt.Sprintf(`{"id":%d}`, id)}, {"list_tracks", `{}`}}
			for _, text := range mcpResults(t, calls, "--config", flagConfig) {
				assert.Contains(t, text, "Refund decision")
				assert.Empty(t, marksIn(text))
				assert.Contains(t, text, "kept on this Mac")
			}
			e.tick(t, proofRun{provider: "claude"})
			for _, text := range mcpResults(t, calls, "--config", flagConfig) {
				assert.Subset(t, marksIn(text), readBy, "nothing is ticked")
			}
		})
	}
}

// The recipe Watchtower writes for a watch reads nothing raw: its instruction is
// the owner's own words and stays readable.
func TestLocalOnlyProof_OwnWatchInstructionStaysReadable(t *testing.T) {
	e := newProofEnv(t, proofRun{provider: "claude", ticked: proofSources}, nil)
	e.moved(t, customTracksID)
	id, a := e.watchedTrack(t, "the budget of acme")
	texts := mcpResults(t, []toolUse{{"get_track", fmt.Sprintf(`{"id":%d}`, id)}, {"list_tracks", `{}`}}, "--config", flagConfig)
	t.Setenv(agentEnvMarkers[0], "1")
	_, shown := e.cli(t, "automations", "show", fmt.Sprint(a.ID), "--json")
	for _, text := range append(texts, shown) {
		assert.Contains(t, text, "the budget of acme")
	}
}

// A script can put what it read into the error it ends with. The commands that
// print a run's error print it to the owner, and to an agent only while nothing
// is ticked.
func TestLocalOnlyProof_RunErrorUnderAgent(t *testing.T) {
	const fails = "throw new Error(seen.slice(0, 1500) + seen.slice(-1500));"
	built := func(id, trigger, permission string, args ...string) func(*testing.T, *proofEnv) (int, string) {
		return func(t *testing.T, e *proofEnv) (int, string) {
			ownCopy(t, e, id, trigger, "  - builtin:"+permission+"\n", fails)
			return e.cli(t, args...)
		}
	}
	for name, run := range map[string]func(*testing.T, *proofEnv) (int, string){
		"briefing generate": built(morningBriefID, "morning_brief", "brief.compose", "briefing", "generate"),
		"day-plan generate": built(morningBriefID, "morning_brief", "plan.compose", "day-plan", "generate"),
		"tracks generate":   built(trackMyThreadsID, "tracks", "tracks.extract", "tracks", "generate"),
		"tracks generate, progress": built(trackMyThreadsID, "tracks", "tracks.extract",
			"tracks", "generate", "--progress-json"),
		"ideas mine":           built(ideaFinderID, "ideas", "ideas.consolidate", "ideas", "mine"),
		"ideas mine, the past": built(ideaFinderID, "ideas", "ideas.consolidate", "ideas", "mine", "--from", "2026-01-01"),
		"tracks scan": func(t *testing.T, e *proofEnv) (int, string) {
			id := scanMine(t, e, readsAll(e)+fails)
			return e.cli(t, "tracks", "scan", fmt.Sprint(id))
		},
	} {
		for _, c := range []struct {
			name   string
			agent  bool
			ticked []string
			hidden bool
		}{
			{"agent, nothing ticked", true, nil, false},
			{"agent, ticked", true, proofSources, true},
			{"owner, ticked", false, proofSources, false},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				e := newProofEnv(t, proofRun{provider: "claude", ticked: c.ticked}, nil)
				if c.agent {
					t.Setenv(agentEnvMarkers[0], "1")
				}
				code, out := run(t, e)
				assert.NotZero(t, code)
				if c.hidden {
					assert.Empty(t, marksIn(e.printed.String()))
					assert.Contains(t, out, "kept on this Mac")
					return
				}
				assert.NotEmpty(t, marksIn(out), "%.600s", out)
				assert.NotContains(t, out, "kept on this Mac")
			})
		}
	}
}

func proofWorkbench(t *testing.T, e *proofEnv) int64 {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	id := e.add(t, "workbench", `INSERT INTO projects (name, folder_path) VALUES ('Budget', ?)`, folder)
	e.exec(t, `INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name) VALUES (?, ?, 0, 'owner', 'budget')`, id, folder)
	return id
}

func TestLocalOnlyProof_RecipesClaude(t *testing.T) {
	for _, p := range recipePaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "claude") })
	}
}

func TestLocalOnlyProof_RecipesCodex(t *testing.T) {
	for _, p := range recipePaths {
		t.Run(p.name, func(t *testing.T) { prove(t, p, "codex") })
	}
}

// primitivePaths names the paths that prove each primitive which calls a model.
var primitivePaths = map[string][]string{
	"brief.compose":     {"briefing generate through the recipe", "brief.compose with text the script read"},
	"plan.compose":      {"plan.compose with text the script read"},
	"tracks.extract":    {"tracks generate through the recipe", "tracks.extract with text the script read"},
	"ideas.consolidate": {"ideas mine through the recipe", "ideas.consolidate with text the script read"},
	"reaction.compose":  {"reaction-commands poll through the recipe", "reaction.compose with text the script read"},
	"track.scan":        {"tracks scan", "tracks scan over the past", "track.scan with text the script read", "track.scan over the past with text the script read"},
}

// Every way a recipe reaches a model has a path.
func TestLocalOnlyProof_EveryRecipePrimitiveHasAPath(t *testing.T) {
	names := map[string]bool{}
	for _, p := range slices.Concat(callPaths, recipePaths) {
		require.False(t, names[p.name], "two paths are called %q", p.name)
		names[p.name] = true
	}
	for primitive, usesAI := range automations.PrimitiveUsesAI {
		assert.Equal(t, usesAI, len(primitivePaths[primitive]) > 0, "%s calls a model: %v", primitive, usesAI)
		for _, path := range primitivePaths[primitive] {
			assert.True(t, names[path], "%s: no path %q", primitive, path)
		}
	}
	for _, path := range []string{"llm", "llm strong", "agent", "session"} {
		assert.True(t, names[path], path)
	}
}

var _ media.Opener = markedImage{}
