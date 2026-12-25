package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
	"watchtower/internal/skills"
	"watchtower/internal/workbenchcheck"
)

// driftRepo is a git repository whose branch "merged" is merged into main
// and whose branch "open" is not.
func driftRepo(t *testing.T) string {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		t.Setenv(k, v)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	git := func(args ...string) {
		c := exec.Command("git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	write := func(name string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644))
		git("add", name)
		git("commit", "-q", "-m", name)
	}
	git("init", "-q", "-b", "main")
	write("README.md")
	git("checkout", "-q", "-b", "merged")
	write("a.txt")
	git("checkout", "-q", "main")
	git("merge", "-q", "--no-ff", "-m", "merge", "merged")
	git("checkout", "-q", "-b", "open")
	write("b.txt")
	git("checkout", "-q", "main")
	return dir
}

// driftWorkbench creates a project in folder with one in-progress target on
// branch.
func driftWorkbench(t *testing.T, database *db.DB, folder, branch string) (int64, int64) {
	t.Helper()
	// Run from a Watchtower terminal, `go test` inherits its row id; a test
	// that wants the session state sets the variable itself afterwards.
	unsetTerminalEnv(t)
	pid, err := database.CreateWorkbench("acme", folder)
	require.NoError(t, err)
	var ids []int64
	require.NoError(t, database.WithTx(func(tx *sql.Tx) error {
		ids, err = database.CreateWorkbenchTargetsTx(tx, pid, db.ActorAgent, []db.WorkbenchTargetInput{{Title: "Feature", Branch: branch}})
		return err
	}))
	require.NoError(t, database.UpdateTargetStatus(int(ids[0]), "in_progress"))
	return pid, ids[0]
}

func stopHook(t *testing.T, id int64, input string) string {
	t.Helper()
	out, _ := stopHookIO(t, strconv.FormatInt(id, 10), input)
	return out
}

func stopHookIO(t *testing.T, rawID, input string) (stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	runStopHook(context.Background(), hookModule(t, "claude"), strings.NewReader(input), &out, &errOut, rawID)
	return out.String(), errOut.String()
}

func TestProj07_StopHookBlocksOnceWithTheDrift(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, tid := driftWorkbench(t, database, folder, "merged")

	out := stopHook(t, pid, `{"hook_event_name":"Stop","stop_hook_active":false}`)
	var got stopHookOutput
	require.NoError(t, json.Unmarshal([]byte(out), &got), "the hook must print one JSON object: %q", out)
	assert.Equal(t, "block", got.Decision)
	assert.Contains(t, got.Reason, "#"+strconv.FormatInt(tid, 10))
	assert.Contains(t, got.Reason, "branch merged is merged into main")
	assert.Contains(t, got.Reason, `load_skill watchtower-workbench, section "Keeping the board in step with git"`)
	assert.NotContains(t, got.Reason, "watchtower-project")

	// Claude Code is already continuing because of this hook: never block again.
	assert.Empty(t, stopHook(t, pid, `{"hook_event_name":"Stop","stop_hook_active":true}`))

	// The installed hook's argv, through cobra: one decision JSON naming the skill.
	stdout, _, err := runWorkbenchCheckCmd(t, strings.NewReader(`{"hook_event_name":"Stop","stop_hook_active":false}`),
		"check", "--workbench", strconv.FormatInt(pid, 10), "--stop-hook")
	require.NoError(t, err)
	var viaCobra stopHookOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &viaCobra), "one decision JSON object: %q", stdout)
	assert.Equal(t, "block", viaCobra.Decision)
	assert.Contains(t, viaCobra.Reason, "load_skill watchtower-workbench, section")

	// Fixed board: silent.
	require.NoError(t, database.UpdateTargetStatus(int(tid), "done"))
	assert.Empty(t, stopHook(t, pid, `{"stop_hook_active":false}`))
}

func TestProj07_StopHookIsSilentWithoutGitDrift(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, tid := driftWorkbench(t, database, folder, "open")
	assert.Empty(t, stopHook(t, pid, `{"stop_hook_active":false}`), "an unmerged branch of in-progress work is no drift")

	// Staleness alone never stops a turn.
	_, err := database.Exec(`UPDATE targets SET branch = '', updated_at = ? WHERE id = ?`,
		time.Now().Add(-30*24*time.Hour).UTC().Format(time.RFC3339), tid)
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ?`,
		time.Now().Add(-30*24*time.Hour).UTC().Format(time.RFC3339), tid)
	require.NoError(t, err)
	assert.Empty(t, stopHook(t, pid, `{"stop_hook_active":false}`))
}

// A leftover Stop hook of a deleted project (an old install), a moved
// folder, bad input or a bad id: always silent, never an error.
func TestProj07_StopHookFailuresAreSilent(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, _ := driftWorkbench(t, database, folder, "merged")

	assert.Empty(t, stopHook(t, pid, `not json`))
	assert.Empty(t, stopHook(t, pid, ``))
	out, errOut := stopHookIO(t, "abc", `{}`)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "invalid --workbench", "a real failure names itself on stderr")

	require.NoError(t, database.DeleteWorkbench(pid))
	out, errOut = stopHookIO(t, strconv.FormatInt(pid, 10), `{"stop_hook_active":false}`)
	assert.Empty(t, out, "a deleted project's leftover hook exits silently")
	assert.Empty(t, errOut, "a deleted project's leftover hook is not an error")

	pid2, _ := driftWorkbench(t, database, folder, "merged")
	require.NoError(t, os.RemoveAll(filepath.Join(folder, ".git")))
	assert.Empty(t, stopHook(t, pid2, `{"stop_hook_active":false}`), "no repository: nothing to check")

	// Through cobra: exit 0, even with an unknown flag and a bad id.
	stdout, _, err := runWorkbenchCheckCmd(t, strings.NewReader(`{}`), "check", "--workbench", "nope", "--stop-hook", "--future-flag")
	require.NoError(t, err)
	assert.Empty(t, stdout)
}

func runWorkbenchCheckCmd(t *testing.T, stdin *strings.Reader, args ...string) (string, string, error) {
	t.Helper()
	rootCmd.SetIn(stdin)
	t.Cleanup(func() {
		rootCmd.SetIn(nil)
		workbenchCheckFlagWorkbench, workbenchCheckFlagJSON, workbenchCheckFlagStopHook = "", false, false
		workbenchCheckFlagNoNetwork = false
		workbenchCheckFlagStaleDays = int(workbenchcheck.DefaultStaleAfter / (24 * time.Hour))
	})
	return runWorkbench(t, args...)
}

func TestProjectCheck_JSONReportsTheDrift(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, tid := driftWorkbench(t, database, folder, "merged")

	stdout, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	var rep workbenchcheck.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &rep), stdout)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, workbenchcheck.KindMergedOpen, rep.Findings[0].Kind)
	assert.Equal(t, int(tid), rep.Findings[0].TargetID)
	assert.Equal(t, "main", rep.Base)

	_, _, err = runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", "999", "--no-network")
	assert.Error(t, err, "outside the hook an unknown project is an error")
}

func TestProjectBrief_ShowsTheBoardDrift(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, tid := driftWorkbench(t, database, folder, "merged")
	brief := loadWorkbenchBrief(pid, io.Discard, "claude", "")
	assert.Contains(t, brief, "Board drift")
	assert.Contains(t, brief, "#"+strconv.FormatInt(tid, 10)+` "Feature" [in_progress]: branch merged is merged into main`)
	assert.LessOrEqual(t, len([]rune(brief)), briefMaxChars)
}

// The brief checks open targets only (it blocks the session start): a done
// target's unmerged branch is the check's and the board's, not the brief's.
func TestProjectBrief_DriftChecksOpenTargetsOnly(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, tid := driftWorkbench(t, database, folder, "open")
	require.NoError(t, database.UpdateTargetStatus(int(tid), "done"))

	stdout, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	var rep workbenchcheck.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &rep), stdout)
	require.Len(t, rep.Findings, 1, "the full check still sees it")
	assert.Equal(t, workbenchcheck.KindDoneUnmerged, rep.Findings[0].Kind)

	assert.NotContains(t, loadWorkbenchBrief(pid, io.Discard, "claude", ""), "Board drift")
}

// benchFolderAt puts folder on workbench pid as its second folder and
// returns the row id.
func benchFolderAt(t *testing.T, database *db.DB, pid int64, folder, name string) int64 {
	t.Helper()
	res, err := database.Exec(`INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name)
		VALUES (?, ?, 1, 'owner', ?)`, pid, folder, name)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func checkJSON(t *testing.T, pid int64) workbenchcheck.Report {
	t.Helper()
	stdout, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	var rep workbenchcheck.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &rep), stdout)
	return rep
}

// Spec 2026-11-18 §6.10: `workbench check`, the Stop hook and the brief read
// a target's branch in its own folder's repository.
func TestProj07_CheckRunsInTheTargetsFolder(t *testing.T) {
	database := writeActionsConfig(t)
	app, hub := driftRepo(t), driftRepo(t)
	c := exec.Command("git", "branch", "-q", "-D", "merged")
	c.Dir = hub
	out, err := c.CombinedOutput()
	require.NoError(t, err, "%s", out)
	pid, tid := driftWorkbench(t, database, app, "merged")

	rep := checkJSON(t, pid)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, workbenchcheck.KindMergedOpen, rep.Findings[0].Kind, "in the home folder: merged into app's main")
	assert.NotEmpty(t, stopHook(t, pid, `{"stop_hook_active":false}`))

	hubID := benchFolderAt(t, database, pid, hub, "hub")
	_, err = database.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, hubID, tid)
	require.NoError(t, err)
	rep = checkJSON(t, pid)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, workbenchcheck.KindBranchMissing, rep.Findings[0].Kind, "in hub: hub has no branch merged")
	assert.Contains(t, loadWorkbenchBrief(pid, io.Discard, "claude", ""), "branch merged is found neither locally nor on origin")
}

// A home folder gone from disk no longer stops the check: it is reported as
// skipped, a target in a healthy second folder still gets its drift, and the
// Stop hook blocks on that at most once (never a trapped turn).
func TestProj07_MissingHomeFolderStillChecksTheOtherFolders(t *testing.T) {
	database := writeActionsConfig(t)
	home, hub := driftRepo(t), driftRepo(t)
	pid, tid := driftWorkbench(t, database, home, "merged")
	hubID := benchFolderAt(t, database, pid, hub, "hub")
	_, err := database.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, hubID, tid)
	require.NoError(t, err)
	require.NoError(t, os.RemoveAll(home))

	rep := checkJSON(t, pid)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, workbenchcheck.KindMergedOpen, rep.Findings[0].Kind, "hub's verdict")
	require.Len(t, rep.Skipped, 1)
	assert.Equal(t, home, rep.Skipped[0].Folder)
	assert.Contains(t, rep.Skipped[0].Reason, "missing")

	out, errOut := stopHookIO(t, strconv.FormatInt(pid, 10), `{"stop_hook_active":false}`)
	var got stopHookOutput
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Equal(t, "block", got.Decision)
	assert.Contains(t, errOut, "skipped in "+home, "the skipped home folder is one stderr line")
	assert.Empty(t, stopHook(t, pid, `{"stop_hook_active":true}`), "never blocks the continued turn")
}

// The brief names every folder whose branch checks did not run.
func TestProj07_BriefNamesTheSkippedFolders(t *testing.T) {
	out := briefDriftSection(workbenchcheck.Report{Git: true, Base: "origin/main", Findings: []workbenchcheck.Finding{},
		Skipped: []workbenchcheck.FolderSkip{
			{Folder: "/code/hub", Reason: "the folder is not a git work tree; branch checks skipped"},
			{Folder: "/code/old", Reason: "the folder is missing (moved or deleted?); branch checks skipped"},
		}}, briefMaxChars)
	assert.Equal(t, "Board drift: none found, but not every folder was checked:\n"+
		"- branch checks did not run in /code/hub: the folder is not a git work tree; branch checks skipped\n"+
		"- branch checks did not run in /code/old: the folder is missing (moved or deleted?); branch checks skipped", out)

	withFinding := briefDriftSection(workbenchcheck.Report{Git: true, Base: "origin/main",
		Findings: []workbenchcheck.Finding{{TargetID: 1, Title: "t", Status: "in_progress", Kind: workbenchcheck.KindMergedOpen, Detail: "d", Fix: "f"}},
		Skipped:  []workbenchcheck.FolderSkip{{Folder: "/code/hub", Reason: "no default branch"}}}, briefMaxChars)
	assert.Equal(t, "Board drift — fix it with update_target:\n"+
		`- #1 "t" [in_progress]: d — f`+"\n"+
		"- branch checks did not run in /code/hub: no default branch", withFinding)

	// Clipped: no folder silently drops — the rest are counted.
	many := workbenchcheck.Report{Git: true, Base: "origin/main", Findings: []workbenchcheck.Finding{}}
	for i := range 20 {
		many.Skipped = append(many.Skipped, workbenchcheck.FolderSkip{Folder: "/code/folder-" + strconv.Itoa(i), Reason: "the folder is missing"})
	}
	clipped := briefDriftSection(many, 300)
	assert.LessOrEqual(t, len([]rune(clipped)), 300)
	shown := strings.Count(clipped, "\n- branch checks did not run in ")
	require.Positive(t, shown)
	assert.Contains(t, clipped, "\n… "+strconv.Itoa(20-shown)+" more skipped folders (watchtower workbench check)")

	// Many skipped folders never push a finding out: findings come first,
	// the skipped rows that do not fit are counted.
	many.Findings = []workbenchcheck.Finding{{TargetID: 7, Title: "t", Status: "in_progress", Kind: workbenchcheck.KindMergedOpen, Detail: "d", Fix: "f"}}
	clipped = briefDriftSection(many, 300)
	assert.LessOrEqual(t, len([]rune(clipped)), 300)
	assert.Contains(t, clipped, "Board drift — fix it with update_target:\n"+`- #7 "t" [in_progress]: d — f`)
	shown = strings.Count(clipped, "\n- branch checks did not run in ")
	assert.Contains(t, clipped, "\n… "+strconv.Itoa(20-shown)+" more drift lines (watchtower workbench check)")
}

// Spec 2026-11-18 §6.3: a target whose folder left the bench reports
// "folder removed" in the check and the brief, and the Stop hook never
// stops a turn for it (PROJ-07: it never traps a turn).
func TestProj07_RemovedFolderInTheBriefAndTheStopHook(t *testing.T) {
	database := writeActionsConfig(t)
	app := driftRepo(t)
	gone := filepath.Join(t.TempDir(), "hub")
	pid, tid := driftWorkbench(t, database, app, "merged")
	hubID := benchFolderAt(t, database, pid, gone, "hub")
	_, err := database.Exec(`UPDATE workbench_folders SET removed_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, hubID)
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE targets SET workbench_folder_id = ? WHERE id = ?`, hubID, tid)
	require.NoError(t, err)

	rep := checkJSON(t, pid)
	require.Len(t, rep.Findings, 1)
	assert.Equal(t, workbenchcheck.KindFolderRemoved, rep.Findings[0].Kind, "no git verdict from app for hub's target")
	assert.Contains(t, loadWorkbenchBrief(pid, io.Discard, "claude", ""), "folder removed: "+gone)
	assert.Empty(t, stopHook(t, pid, `{"stop_hook_active":false}`), "folder removed never stops a turn")
}

// PROJ-02/PROJ-04: nothing of a deleted project remains in the folder's
// settings — neither hook — while the owner's own settings survive.
func TestProj02_ProjectDeleteLeavesNoHookOfTheProject(t *testing.T) {
	useFakeWorkbenchClaude(t)
	p := testWorkbench(t)
	settings := filepath.Join(p.FolderPath, ".claude", "settings.local.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settings), 0o755))
	require.NoError(t, os.WriteFile(settings, []byte(`{"model":"sonnet","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo mine"}]}],`+
		`"UserPromptSubmit":[{"hooks":[{"type":"command","command":"echo mine-prompt"}]}],`+
		`"PreToolUse":[{"matcher":"AskUserQuestion","hooks":[{"type":"command","command":"echo mine-ask"}]}]}}`), 0o644))
	var out bytes.Buffer
	require.NoError(t, runWorkbenchInstall(context.Background(), &out, p), out.String())
	installed, err := os.ReadFile(settings)
	require.NoError(t, err)
	ours := []string{
		devpack.WorkbenchStopHookCommand("/usr/local/bin/watchtower", p.ID),
		devpack.WorkbenchHookCommand("/usr/local/bin/watchtower", p.ID),
		devpack.WorkbenchSessionStateHookCommand("/usr/local/bin/watchtower", p.ID),
		devpack.WorkbenchAskGuardHookCommand("/usr/local/bin/watchtower", p.ID),
		devpack.WorkbenchAskGuardStopHookCommand("/usr/local/bin/watchtower", p.ID),
	}
	for _, c := range ours {
		require.Contains(t, string(installed), c)
	}

	require.NoError(t, workbenchRemoveInstall(context.Background(), nil, p))
	after, err := os.ReadFile(settings)
	require.NoError(t, err)
	assert.NotContains(t, string(after), "--project 7", "PROJ-02: a hook of the deleted project survived:\n%s", after)
	for _, c := range ours {
		assert.NotContains(t, string(after), c, "PROJ-02: a hook of the deleted project survived:\n%s", after)
	}
	assert.NotContains(t, string(after), "session-state", "PROJ-02: a session state hook survived:\n%s", after)
	assert.Contains(t, string(after), "echo mine", "PROJ-04: the owner's own Stop hook stays")
	assert.Contains(t, string(after), "echo mine-prompt", "PROJ-04: the owner's own UserPromptSubmit hook stays")
	assert.Contains(t, string(after), "echo mine-ask", "PROJ-04: the owner's own PreToolUse hook stays")
	assert.NotContains(t, string(after), "ask-guard", "PROJ-02: an ask guard hook survived:\n%s", after)
	assert.Contains(t, string(after), `"model": "sonnet"`)
}

func TestStopHookReason_CapsAndClips(t *testing.T) {
	var findings []workbenchcheck.Finding
	for i := range stopHookMaxFindings + 5 {
		findings = append(findings, workbenchcheck.Finding{TargetID: i + 1, Title: strings.Repeat("x", 600), Status: "in_progress",
			Kind: workbenchcheck.KindMergedOpen, Detail: "d", Fix: "f"})
	}
	reason := stopHookReason(3, findings)
	lines := strings.Split(reason, "\n")
	require.Len(t, lines, 1+stopHookMaxFindings+1, "header, the capped findings, one overflow line")
	assert.Equal(t, "- … 5 more (watchtower workbench check --workbench 3)", lines[len(lines)-1])
	for _, l := range lines[1 : len(lines)-1] {
		assert.LessOrEqual(t, len([]rune(l)), 402, "each finding is clipped")
	}
}

// The count of spec §11.3 (boards #411, #543): subagents and workflows that
// are not closed turns, plus open unlisted turns up to the listed teammates.
func TestBackgroundAgentsCountTable(t *testing.T) {
	mixed := `[{"id":"a1","type":"subagent"},{"id":"a2","type":"subagent"},{"id":"w1","type":"workflow"},
		{"id":"s1","type":"shell"},{"id":"m1","type":"monitor"},{"id":"t1","type":"teammate"},
		{"id":"c1","type":"cloud session"},{"id":"p1","type":"MCP task"},{"id":"u1","type":"something new"}]`
	const t1, t2, t3 = "2026-10-11T10:00:00.000Z", "2026-10-11T10:00:01.000Z", "2026-10-11T10:00:02.000Z"
	open := db.AgentTurn{Start: t2, Stop: t1}
	closed := db.AgentTurn{Start: t1, Stop: t2}
	teammates := `[{"id":"tm1","type":"teammate"},{"id":"tm2","type":"teammate"},{"id":"sh","type":"shell"}]`
	for _, tc := range []struct {
		name, field string
		turns       db.AgentTurns
		want        int64
		wantOK      bool
	}{
		{"subagents and workflows only", mixed, nil, 3, true},
		{"a closed subagent turn drops its entry", mixed, db.AgentTurns{"a1": closed}, 2, true},
		{"a stop with no start drops it too", mixed, db.AgentTurns{"a1": {Stop: t1}}, 2, true},
		{"start and stop at the same time is closed", mixed, db.AgentTurns{"a1": {Start: t1, Stop: t1}}, 2, true},
		{"a resumed subagent counts again", mixed, db.AgentTurns{"a1": {Start: t3, Stop: t2}}, 3, true},
		{"an open listed subagent counts once", mixed, db.AgentTurns{"a1": open}, 3, true},
		{"a workflow id in the turns is dropped when closed", mixed, db.AgentTurns{"w1": closed}, 2, true},
		{"one teammate in its turn", mixed, db.AgentTurns{"aalpha-1": open}, 4, true},
		{"two turns open but one teammate listed", mixed, db.AgentTurns{"aalpha-1": open, "abeta-1": open}, 4, true},
		{"two teammates in their turn", teammates, db.AgentTurns{"aalpha-1": open, "abeta-1": open}, 2, true},
		{"idle teammates", teammates, db.AgentTurns{"aalpha-1": closed, "abeta-1": closed}, 0, true},
		{"teammates never started", teammates, nil, 0, true},
		{"an open turn with no teammate listed", `[{"id":"sh","type":"shell"}]`, db.AgentTurns{"aalpha-1": open}, 0, true},
		{"empty list", `[]`, db.AgentTurns{"aalpha-1": open}, 0, true},
		{"absent", "", db.AgentTurns{"aalpha-1": open}, 0, false},
		{"null", `null`, nil, 0, false},
		{"object instead of array", `{"x":1}`, nil, 0, false},
		{"string instead of array", `"subagent"`, nil, 0, false},
		{"non-string type", `[{"id":"a1","type":7},{"id":"a2","type":["subagent"]}]`, nil, 0, true},
		{"non-object entries", `[1,"a",null,true,[{"type":"subagent"}]]`, nil, 0, true},
		{"non-string id keeps a valid type", `[{"id":5,"type":"subagent"}]`, nil, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"session_id":"s"}`
			if tc.field != "" {
				raw = `{"session_id":"s","background_tasks":` + tc.field + `}`
			}
			var in stopHookInput
			require.NoError(t, json.Unmarshal([]byte(raw), &in), "a malformed field never fails the input")
			assert.Equal(t, "s", in.SessionID)

			n, ok := backgroundAgents(in.BackgroundTasks, tc.turns, "", nil)

			assert.Equal(t, tc.want, n)
			assert.Equal(t, tc.wantOK, ok)
		})
	}
}

// A SubagentStop's own agent never counts, whatever the stamps of its async
// hooks say (a SubagentStart stamped after its SubagentStop leaves the turn
// open); the cases of the former `except` parameter, kept.
func TestBackgroundAgentsLeavesOutTheStoppingAgent(t *testing.T) {
	mixed := `[{"id":"a1","type":"subagent"},{"id":"a2","type":"subagent"},{"id":"w1","type":"workflow"},
		{"id":"t1","type":"teammate"},{"id":"s1","type":"shell"}]`
	const t1, t2 = "2026-10-11T10:00:00.000Z", "2026-10-11T10:00:01.000Z"
	startedLate := db.AgentTurn{Start: t2, Stop: t1}
	for _, tc := range []struct {
		name, except string
		turns        db.AgentTurns
		want         int64
	}{
		{"except drops its id", "a1", nil, 2},
		{"except drops a workflow too", "w1", nil, 2},
		{"except naming no entry", "zz", nil, 3},
		{"a listed subagent whose start was stamped late", "a1", db.AgentTurns{"a1": startedLate}, 2},
		{"a teammate whose start was stamped late", "aalpha-1", db.AgentTurns{"aalpha-1": startedLate}, 3},
		{"another teammate still in its turn", "aalpha-1", db.AgentTurns{"aalpha-1": startedLate, "abeta-1": startedLate}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in stopHookInput
			require.NoError(t, json.Unmarshal([]byte(`{"session_id":"s","background_tasks":`+mixed+`}`), &in))

			n, ok := backgroundAgents(in.BackgroundTasks, tc.turns, tc.except, nil)

			assert.True(t, ok)
			assert.Equal(t, tc.want, n)
		})
	}
}

// Board #1710 (ask #1195): with the subagents' parents known, a subagent
// waiting on its own background agents counts (its turn closed, listed or
// not), an unlisted open turn under a listed subagent counts as its work
// rather than as a teammate, and a finished subagent awaiting collection
// still does not (#543).
func TestBackgroundAgentsFollowsTheAgentTree(t *testing.T) {
	const t1, t2 = "2026-11-10T10:00:00.000Z", "2026-11-10T10:00:01.000Z"
	open := db.AgentTurn{Start: t2, Stop: t1}
	closed := db.AgentTurn{Start: t1, Stop: t2}
	tree := map[string]string{"c1": "i1", "c2": "i1", "g1": "c1", "x": "y", "y": "x", "c3": "aalpha-1"}
	list := func(ids ...string) string {
		entries := make([]string, len(ids))
		for i, id := range ids {
			typ := "subagent"
			if strings.HasPrefix(id, "tm") {
				typ = "teammate"
			}
			entries[i] = `{"id":"` + id + `","type":"` + typ + `"}`
		}
		return "[" + strings.Join(entries, ",") + "]"
	}
	for _, tc := range []struct {
		name, field, except string
		turns               db.AgentTurns
		noParents           bool
		want                int64
	}{
		{"an implementer waiting on two children", list("i1", "c1", "c2"), "",
			db.AgentTurns{"i1": closed, "c1": open, "c2": open}, false, 3},
		{"the same without parents is the old rule", list("i1", "c1", "c2"), "",
			db.AgentTurns{"i1": closed, "c1": open, "c2": open}, true, 2},
		{"a finished subagent awaiting collection (#543)", list("i1", "i2"), "",
			db.AgentTurns{"i1": closed, "i2": open}, false, 1},
		{"everyone finished", list("i1", "c1", "c2"), "",
			db.AgentTurns{"i1": closed, "c1": closed, "c2": closed}, false, 0},
		{"a waiting parent the list dropped", list("c2"), "",
			db.AgentTurns{"i1": closed, "c1": closed, "c2": open}, false, 2},
		{"an unlisted child under a listed parent", list("i1"), "",
			db.AgentTurns{"i1": closed, "c1": open}, false, 2},
		{"a child whose parent was collected (lost stop)", list("i2"), "",
			db.AgentTurns{"i1": closed, "c1": open, "i2": open}, false, 1},
		{"the stopping parent with an open child", list("i1", "c1"), "i1",
			db.AgentTurns{"i1": closed, "c1": open}, false, 2},
		{"a grandchild keeps both above it", list("i1"), "",
			db.AgentTurns{"i1": closed, "c1": closed, "g1": open}, false, 3},
		{"a looped chain ends", list("x"), "",
			db.AgentTurns{"x": closed, "y": open}, false, 2},
		{"teammates keep their own cap", list("tm1", "i1"), "",
			db.AgentTurns{"aalpha-1": open, "c1": open}, false, 3},
		{"an open unlisted parent counts once, not also as a teammate", list("tm1", "c3"), "",
			db.AgentTurns{"aalpha-1": open, "c3": open}, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in stopHookInput
			require.NoError(t, json.Unmarshal([]byte(`{"session_id":"s","background_tasks":`+tc.field+`}`), &in))
			var parents agentParents
			if !tc.noParents {
				parents = func(id string) string { return tree[id] }
			}

			n, ok := backgroundAgents(in.BackgroundTasks, tc.turns, tc.except, parents)

			assert.True(t, ok)
			assert.Equal(t, tc.want, n)
		})
	}
}

// Board #1710: a SubagentStart's count — the open turns and the agents
// waiting on them, each once.
func TestAgentsInTurn(t *testing.T) {
	const t1, t2 = "2026-11-10T10:00:00.000Z", "2026-11-10T10:00:01.000Z"
	open := db.AgentTurn{Start: t2, Stop: t1}
	closed := db.AgentTurn{Start: t1, Stop: t2}
	tree := map[string]string{"c1": "i1", "c2": "i1"}
	parents := agentParents(func(id string) string { return tree[id] })
	turns := db.AgentTurns{"i1": closed, "c1": open, "c2": open, "i2": closed, "aalpha-1": open}
	assert.Equal(t, int64(4), agentsInTurn(turns, parents), "c1, c2, their parent and the teammate")
	assert.Equal(t, int64(3), agentsInTurn(turns, nil))
	assert.Equal(t, int64(0), agentsInTurn(db.AgentTurns{"i1": closed}, parents))
}

// The inputs captured from Claude Code (spec A.7, Appendix C): Stops with
// background subagents, with teammates and with none, with no turns stored.
func TestStopHookInputParsesTheCapturedFixtures(t *testing.T) {
	for _, tc := range []struct {
		file string
		want int64
	}{
		{"testdata/stop_background_tasks.json", 2},
		{"testdata/stop_no_background_tasks.json", 0},
		{"testdata/stop_teammates_in_turn.json", 0},
		{"testdata/stop_teammates_idle.json", 0},
	} {
		raw, err := os.ReadFile(tc.file)
		require.NoError(t, err)
		var in stopHookInput
		require.NoError(t, json.Unmarshal(raw, &in), tc.file)
		assert.NotEmpty(t, in.SessionID, tc.file)

		n, ok := backgroundAgents(in.BackgroundTasks, nil, "", nil)

		assert.True(t, ok, tc.file)
		assert.Equal(t, tc.want, n, tc.file)
	}
}

// Board #566: the Stop hook's state write records the main agent's cwd; a
// Stop repeating `waiting` from another folder records it alone, and a
// relative one is ignored.
func TestStopHookRecordsTheCwd(t *testing.T) {
	database, pid, row := stopStateFixture(t, "open")
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	_, at := hookClock(t)
	const wt = "/tmp/acme/.claude/worktrees/mobile-a"

	s := hookStep(t, database, pid, row, at, 1, withCwd(t, stopPayload("/tmp/x.jsonl"), wt))
	assert.Equal(t, "waiting", s.AgentState.String)
	assert.Equal(t, wt, storedCwd(t, database, row).Path)
	assert.True(t, storedCwd(t, database, row).At.Equal(s.AgentStateAt), "the cwd rides in the state write")

	s = hookStep(t, database, pid, row, at, 2, stopPayload("/tmp/x.jsonl"))
	assert.Equal(t, "/tmp/acme", storedCwd(t, database, row).Path, "a repeated waiting records the cwd alone")
	assert.True(t, storedCwd(t, database, row).At.After(s.AgentStateAt), "the state's time kept")

	hookStep(t, database, pid, row, at, 3, withCwd(t, stopPayload("/tmp/x.jsonl"), "acme"))
	assert.Equal(t, "/tmp/acme", storedCwd(t, database, row).Path, "a relative cwd is ignored")
}

// The CLI keeps the drift verdict cache inside the workspace (PROJ-07, #2553):
// the first run creates it, a second run reports exactly what the first did.
func TestWorkbenchCheck_WritesCacheUnderWorkspace(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, _ := driftWorkbench(t, database, folder, "merged")
	dir := testDriftCacheDir(t)
	require.NotEmpty(t, dir)
	require.NoDirExists(t, filepath.Dir(dir), "the workspace starts without a cache directory")

	first, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	require.Len(t, files, 1, "one cache file per bench folder")

	second, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	assert.Equal(t, first, second, "a cached run reports what a cold run reports")
	assert.Contains(t, first, "merged_but_open")
	assert.NotContains(t, first, "squash", "the fixture's unmerged branch is no finding")
}

// A second run answers from the cache: a verdict planted in the file (a
// cherry answer no git call would give) shows in the report, which a cold
// run could not produce.
func TestWorkbenchCheck_SecondRunUsesTheCache(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, _ := driftWorkbench(t, database, folder, "open")
	args := []string{"check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network"}
	out, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), args...)
	require.NoError(t, err)
	require.NotContains(t, out, "merged_but_open")

	files, err := filepath.Glob(filepath.Join(testDriftCacheDir(t), "*.json"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	raw, err := os.ReadFile(files[0])
	require.NoError(t, err)
	var f map[string]any
	require.NoError(t, json.Unmarshal(raw, &f))
	entry, ok := f["refs"].(map[string]any)["refs/heads/open"].(map[string]any)
	require.True(t, ok, "the open branch is cached: %s", raw)
	bases, ok := entry["bases"].(map[string]any)
	require.True(t, ok, "the entry holds its base verdicts: %s", raw)
	for _, b := range bases {
		b.(map[string]any)["cherry"] = "merged"
	}
	raw, err = json.Marshal(f)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(files[0], raw, 0o600))

	out, _, err = runWorkbenchCheckCmd(t, strings.NewReader(""), args...)
	require.NoError(t, err)
	assert.Contains(t, out, "merged_but_open", "the planted verdict was reused")
}

// A cache that cannot be written never changes the Stop hook's output.
func TestStopHook_CacheWriteFailureSilent(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, _ := driftWorkbench(t, database, folder, "merged")
	input := `{"hook_event_name":"Stop","stop_hook_active":false}`
	want, wantErr := stopHookIO(t, strconv.FormatInt(pid, 10), input)
	require.Contains(t, want, `"decision":"block"`)

	// The cache directory's parent is a file: nothing can be created there.
	cacheParent := filepath.Dir(testDriftCacheDir(t))
	require.NoError(t, os.RemoveAll(cacheParent))
	require.NoError(t, os.WriteFile(cacheParent, []byte("x"), 0o600))
	got, gotErr := stopHookIO(t, strconv.FormatInt(pid, 10), input)
	assert.Equal(t, want, got)
	assert.Equal(t, wantErr, gotErr)
	assert.NotContains(t, got+gotErr, "drift cache")
}

// The note reaches `workbench check --json` when the cache cannot be saved.
func TestWorkbenchCheck_CacheFailureNote(t *testing.T) {
	database := writeActionsConfig(t)
	folder := driftRepo(t)
	pid, _ := driftWorkbench(t, database, folder, "merged")
	cacheParent := filepath.Dir(testDriftCacheDir(t))
	require.NoError(t, os.MkdirAll(filepath.Dir(cacheParent), 0o700))
	require.NoError(t, os.WriteFile(cacheParent, []byte("x"), 0o600))

	out, _, err := runWorkbenchCheckCmd(t, strings.NewReader(""), "check", "--workbench", strconv.FormatInt(pid, 10), "--json", "--no-network")
	require.NoError(t, err)
	assert.Contains(t, out, "drift cache not saved: ")
	assert.Contains(t, out, "every check runs in full")
	assert.Contains(t, out, "merged_but_open", "the findings are the same without the cache")
}

func testDriftCacheDir(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	return driftCacheDir(cfg)
}

func TestWithoutCacheNotes(t *testing.T) {
	in := []string{"keep", "/other: drift cache not saved: disk full; every check runs in full", "drift cache not saved: x; every check runs in full", "also keep"}
	assert.Equal(t, []string{"keep", "also keep"}, withoutCacheNotes(in))
	assert.Equal(t, []string{}, withoutCacheNotes(nil))
}

// Spec 2026-12-17: the section the Stop hook names is one load_skill serves.
func TestStopHookReason_NamesTheBoardSection(t *testing.T) {
	reason := stopHookReason(1, nil)
	assert.Contains(t, reason, `load_skill watchtower-workbench, section "`+stopHookBoardSection+`"`)
	_, ok := skills.Section(string(devpack.WorkbenchGuide()), stopHookBoardSection)
	assert.True(t, ok, "the guide has no section %q", stopHookBoardSection)
}

// An agent whose hooks are a user-level file is told so: where they are,
// what they run, and how to get the report; Codex's answer is its own.
func TestWorkbenchCheck_AgentWithAUserHookFile(t *testing.T) {
	flag := workbenchCheckCmd.Flags().Lookup(hookAgentFlag)
	t.Cleanup(func() { workbenchCheckFlagAgent, flag.Changed = "", false })
	require.NoError(t, workbenchCheckCmd.Flags().Set(hookAgentFlag, "copilot"))
	err := runWorkbenchCheck(workbenchCheckCmd, nil)
	require.Error(t, err)
	for _, part := range []string{"integrate user-setup --agent copilot", "workbench hook --agent copilot", "without --agent"} {
		assert.Contains(t, err.Error(), part)
	}
	require.NoError(t, workbenchCheckCmd.Flags().Set(hookAgentFlag, "codex"))
	err = runWorkbenchCheck(workbenchCheckCmd, nil)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "user-setup")
}
