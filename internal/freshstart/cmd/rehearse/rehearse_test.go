package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
)

// helperEnv turns the test binary into the tool: "tool" is let run without a
// sandbox, "tool-in-sandbox" asks the kernel as the real one does. "try" is a
// probe of the sandbox (tryForbidden). Each step runs in a process of its own,
// as in the rehearsal: the lock metrics read their threshold once per process.
const helperEnv = "REHEARSE_TEST_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "tool":
		askSandbox = everythingDenied
		main()
	case "tool-in-sandbox":
		main()
	case "try":
		os.Exit(tryForbidden(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// planted is in the rows of the copy and must never be in an output.
const planted = "PLANTED-VALUE"

// beforeQuietStart is the migration before the quiet start file (00290), the
// shape of a copy of an installed release.
const beforeQuietStart = 289

// oldCopy makes a plain database as an installed release has it, with an old
// Inbox, a mail stored a minute ago and things the clearing keeps.
func oldCopy(t *testing.T) string {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	raw, err := sql.Open("sqlite3", databaseIn(folder))
	require.NoError(t, err)
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	require.NoError(t, goose.UpTo(raw, "migrations", beforeQuietStart)) // internal/db sets goose up
	now := time.Now()
	stored := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	for _, q := range []string{
		`INSERT INTO google_accounts (id, email, gmail_enabled) VALUES (1, 'planted-value@example.com', 1)`,
		`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, to_json, subject, synced_at)
			VALUES (1, 'm1', 't1', 'bob@example.com', '["planted-value@example.com"]', '` + planted + `', '` + stored + `')`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, permalink, snippet)
			VALUES (1, '1:C1', '1.1', '1:U1', 'mention', 'https://acme.example.com/` + planted + `', '` + planted + `')`,
		`INSERT INTO briefings (user_id, date) VALUES ('` + planted + `', '` + now.Format(time.DateOnly) + `')`,
		`INSERT INTO inbox_folders (kind, parent_id, slug, title) SELECT 'owner', id, 'clients', '` + planted + `' FROM inbox_folders WHERE kind = 'root'`,
		`INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', 'a.star', '` + planted + `')`,
		`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')`,
		`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES
			(1, 1, 'inbox', '` + planted + `', 'b'), (1, 1, 'report', '` + planted + `', 'b')`,
		`INSERT INTO tracks (id, text, created_at, updated_at) VALUES (1, '` + planted + `', '2026-01-05T08:00:00Z', '2026-01-05T08:00:00Z')`,
		`INSERT INTO track_events (track_id, summary, source_type, source_id, created_at) VALUES (1, '` + planted + `', 'inbox', '1', '2026-01-05T08:00:00Z')`,
		`INSERT INTO targets (id, text, period_start, period_end) VALUES (1, '` + planted + `', '2026-01-05', '2026-01-05')`,
		`INSERT INTO chat_queued_drafts (surface_key, text, at) VALUES ('inbox_setup.draft', '` + planted + `', 1)`,
	} {
		_, err := raw.Exec(q)
		require.NoError(t, err, q)
	}
	require.NoError(t, os.WriteFile(filepath.Join(folder, markerFile), nil, 0o600))
	return folder
}

// tool runs steps on a folder and keeps every output.
type tool struct {
	t      *testing.T
	folder string
	before []string // what starts the binary: nothing, or sandbox-exec and its arguments
	helper string   // the value of helperEnv, "tool" when empty
	all    strings.Builder
}

func (c *tool) call(args ...string) (string, int) {
	c.t.Helper()
	exe, err := os.Executable()
	require.NoError(c.t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	argv := append(append([]string{}, c.before...), append([]string{exe, c.folder}, args...)...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // it starts no process of its own
	helper := c.helper
	if helper == "" {
		helper = "tool"
	}
	cmd.Env = []string{"HOME=" + c.folder, "TMPDIR=" + c.folder, helperEnv + "=" + helper}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil {
		require.ErrorAs(c.t, err, &exit, string(out))
	}
	c.all.Write(out)
	return string(out), cmd.ProcessState.ExitCode()
}

func (c *tool) do(args ...string) string {
	c.t.Helper()
	out, code := c.call(args...)
	require.Equal(c.t, exitDone, code, "%v: %s", args, out)
	return out
}

func (c *tool) requireNothingPlanted() {
	c.t.Helper()
	assert.NotContains(c.t, strings.ToUpper(c.all.String()), planted)
}

func (c *tool) exec(query string) {
	c.t.Helper()
	d, err := db.Open(databaseIn(c.folder))
	require.NoError(c.t, err)
	_, err = d.Exec(query)
	require.NoError(c.t, err)
	require.NoError(c.t, d.Close())
}

// changedTables are the tables a diff names.
func changedTables(out string) []string {
	names := []string{}
	for _, m := range regexp.MustCompile(`(?m)^changed since \S+: table (\w+)`).FindAllStringSubmatch(out, -1) {
		names = append(names, m[1])
	}
	return names
}

// allSteps runs the steps in the order of the rehearsal.
func allSteps(c *tool) {
	t := c.t
	t.Helper()
	out := c.do("probe")
	assert.Contains(t, out, fmt.Sprintf("schema version: %d", beforeQuietStart))
	out, code := c.call("clear")
	assert.Equal(t, exitFailed, code)
	assert.Contains(t, out, "run migrate first")
	out = c.do("migrate")
	assert.Contains(t, out, fmt.Sprintf("schema version before: %d", beforeQuietStart))
	assert.NotContains(t, out, fmt.Sprintf("schema version after: %d\n", beforeQuietStart))

	out = c.do("count", "--save", "before")
	assert.Contains(t, out, "the clearing: pending, T = 0, a failure is stored: false")
	assert.Contains(t, out, "table inbox_items: 1 rows")
	assert.Contains(t, out, "cards of kind inbox: 1 rows")
	assert.Contains(t, out, "the draft of the setup: 1 rows")
	c.do("owner-view")

	out = c.do("clear")
	assert.Contains(t, out, "log: "+clearedLine)
	assert.Regexp(t, `(?m)^RESULT, the transaction of the clearing: hold_ms \d+, wait_ms \d+, in internal/freshstart\.`, out)
	assert.Regexp(t, `(?m)^lock: tx in internal/freshstart\.`, out)
	assert.Contains(t, out, "the re-match): ")
	assert.FileExists(t, filepath.Join(c.folder, "last_briefing.txt"))

	out = c.do("count", "--diff", "before", "--save", "cleared")
	assert.ElementsMatch(t, []string{"inbox_items", "automation_outputs", "briefings", "inbox_folders", "inbox_folder_state",
		"inbox_setup", "inbox_fresh_seen", "track_events"}, changedTables(out))
	assert.Contains(t, out, "table inbox_items: 0 rows")
	assert.Contains(t, out, "cards of kind inbox: 0 rows")
	assert.Contains(t, out, "folders of the owner: 0 rows")
	assert.Contains(t, out, "remembered, google mail: 1\n")
	assert.Contains(t, out, "remembered, google brief: 1\n")
	assert.Contains(t, out, "remembered, google cleared: 1\n")
	for _, kept := range []string{"cards of other kinds", "the draft of the setup", "day_plans without", "tracks without", "track_events without", "open approvals"} {
		assert.NotContains(t, out, "changed since before: "+kept)
	}

	out = c.do("clear")
	assert.NotContains(t, out, clearedLine)
	out = c.do("count", "--diff", "cleared")
	assert.Empty(t, changedTables(out), "a second clearing changes nothing")
	assert.Contains(t, out, "facts changed since cleared: 0")

	out = c.do("detect")
	assert.Contains(t, out, "gmail: 1 stored rows in the window, 0 new items\n", "the mail was stored before the clearing")
	assert.Contains(t, out, "slack: nothing to look at (no account)")
	assert.Contains(t, out, "calendar: nothing to look at (no stored row in the window)")
	assert.Contains(t, out, "new items: 0,")
	assert.Empty(t, changedTables(c.do("count", "--diff", "cleared")))
	c.do("owner-view")
	c.requireNothingPlanted()
}

func TestRehearsal_AllSteps(t *testing.T) {
	c := &tool{t: t, folder: oldCopy(t)}
	allSteps(c)

	path := filepath.Join(c.folder, ownerViewFile)
	view, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(view), "the clearing: pending")
	assert.Contains(t, string(view), "* Track my threads | "+planted, "the owner's file has the words")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// A table changed on purpose, the number of its rows the same.
	c.exec(`UPDATE targets SET text = text || '!'`)
	out := c.do("count", "--diff", "cleared")
	assert.Equal(t, []string{"targets"}, changedTables(out))

	// A mail that comes after the clearing is new: detect does look.
	c.exec(`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, to_json, subject)
		VALUES (1, 'm2', 't2', 'bob@example.com', '["planted-value@example.com"]', '` + planted + `')`)
	assert.Contains(t, c.do("detect"), "gmail: 2 stored rows in the window, 1 new items\n")

	for _, args := range [][]string{{"--save"}, {"--save", "../x"}, {"--save", databaseFile}, {"--other", "x"}, {"--diff", "none"}} {
		_, code := c.call(append([]string{"count"}, args...)...)
		assert.Equal(t, exitFailed, code, args)
	}
	c.requireNothingPlanted()
}

// cold-journal of the plan: the same with the triggers of a linked Mac.
func TestRehearsal_WithTheJournal(t *testing.T) {
	c := &tool{t: t, folder: oldCopy(t)}
	c.do("migrate")
	assert.Regexp(t, `journal triggers: (\d+) of `, c.do("journal-on"))
	c.do("count", "--save", "before")
	c.do("clear")
	assert.Contains(t, changedTables(c.do("count", "--diff", "before")), "handback_log")
	c.requireNothingPlanted()
}

// A clearing that fails is a step that fails, and says no value.
func TestRehearsal_FailedClearing(t *testing.T) {
	c := &tool{t: t, folder: oldCopy(t)}
	c.do("migrate")
	c.exec(`CREATE TRIGGER no_delete BEFORE DELETE ON briefings BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	out, code := c.call("clear")
	assert.Equal(t, exitFailed, code)
	assert.Contains(t, out, "deleting the briefs")
	assert.Contains(t, out, "after: pending, T = 0, a failure is stored: true")
	c.requireNothingPlanted()
}

// No owner: the pipeline skips its pass without an error, the step does not.
func TestRehearsal_DetectWithoutAnOwner(t *testing.T) {
	c := &tool{t: t, folder: oldCopy(t)}
	c.do("migrate")
	c.exec(`DELETE FROM google_accounts`)
	out, code := c.call("detect")
	assert.Equal(t, exitFailed, code)
	assert.Contains(t, out, "the pass did not run")
}

// The real tool, started without the sandbox.
func TestRehearsal_RefusesOutsideTheSandbox(t *testing.T) {
	if kernelSandbox("", "") == 1 {
		t.Skip("the tests run in a sandbox themselves")
	}
	c := &tool{t: t, folder: copyFolder(t, resolvedTemp(t)), helper: "tool-in-sandbox"}
	for step := range steps {
		out, code := c.call(step)
		assert.Equal(t, exitRefused, code, out)
		assert.Contains(t, out, "refused: ")
	}
}

// --back looks at what was stored before the clearing, and only after it.
func TestRehearsal_DetectBack(t *testing.T) {
	c := &tool{t: t, folder: oldCopy(t)}
	c.do("migrate")
	out, code := c.call("detect", "--back")
	assert.Equal(t, exitFailed, code)
	assert.Contains(t, out, "run clear first")
	c.do("clear")
	// Without --back the window begins after the mail was stored.
	d, err := db.Open(databaseIn(c.folder))
	require.NoError(t, err)
	require.NoError(t, d.SetInboxLastProcessedTS(float64(time.Now().Unix())))
	require.NoError(t, d.Close())
	assert.Contains(t, c.do("detect"), "gmail: nothing to look at (no stored row in the window)")
	c.do("count", "--save", "before")
	out = c.do("detect", "--back", "2")
	assert.Contains(t, out, "moved back by 2 days")
	assert.Contains(t, out, "the pass looks back: 48.0 hours")
	assert.Contains(t, out, "gmail: 1 stored rows in the window, 0 new items\n")
	assert.Equal(t, []string{"workspace"}, changedTables(c.do("count", "--diff", "before")))

	out, code = c.call("detect", "--back")
	assert.Equal(t, exitFailed, code)
	assert.Contains(t, out, "was already run on this copy")

	// As two fresh clones: one with nothing to look at, one where an item comes.
	for change, why := range map[string]string{
		`DELETE FROM gmail_messages`: "the pass proves nothing",
		`INSERT INTO gmail_messages (account_id, id, thread_id, from_email, to_json, subject)
			VALUES (1, 'm2', 't2', 'bob@example.com', '["planted-value@example.com"]', '` + planted + `')`: "1 new items came of something else than a reaction",
	} {
		require.NoError(t, os.Remove(filepath.Join(c.folder, backMark)))
		c.exec(change)
		out, code = c.call("detect", "--back")
		assert.Equal(t, exitFailed, code)
		assert.Contains(t, out, why)
		c.exec(`DELETE FROM inbox_items`)
		c.exec(`DELETE FROM gmail_messages`)
	}
	c.requireNothingPlanted()
}

func TestBackDays(t *testing.T) {
	for want, args := range map[int][]string{0: nil, defaultBackDays: {"--back"}, 30: {"--back", "30"}} {
		got, err := backDays(args)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	for _, args := range [][]string{{"7"}, {"--back", "0"}, {"--back", "-1"}, {"--back", "366"}, {"--back", "x"}, {"--back", "1", "2"}, {"--save", "x"}} {
		_, err := backDays(args)
		assert.Error(t, err, args)
	}
}

// The result is the clearing's own transaction, however long another was.
func TestPrintLocks_TellsTheTransactionsApart(t *testing.T) {
	start := time.Now()
	event := func(kind, site string, hold int64) lockmetrics.Event {
		return lockmetrics.Event{TS: start.Add(time.Second), PID: os.Getpid(), Kind: kind, Site: site, HoldMS: hold}
	}
	rematch := event(lockmetrics.KindTx, "internal/db.(*DB).Rematch", 900)
	other := event(lockmetrics.KindTx, clearingSite+"run.func2", 700)
	other.PID++ // an earlier run's
	for _, tc := range []struct {
		name    string
		events  []lockmetrics.Event
		cleared bool
		fails   bool
		result  string
	}{
		{"both", []lockmetrics.Event{event(lockmetrics.KindTx, clearingSite+"run.func2", 40), rematch}, true, false, "RESULT, the transaction of the clearing: hold_ms 40,"},
		{"none of the clearing", []lockmetrics.Event{rematch, other}, true, true, ""},
		{"nothing was cleared", []lockmetrics.Event{rematch}, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines, out bytes.Buffer
			for _, e := range tc.events {
				require.NoError(t, json.NewEncoder(&lines).Encode(e))
			}
			r := &rehearsal{folder: t.TempDir(), out: &out}
			require.NoError(t, os.WriteFile(filepath.Join(r.folder, lockmetrics.FileName), lines.Bytes(), 0o600))
			err := r.printLocks(start, tc.cleared)
			assert.Equal(t, tc.fails, err != nil)
			assert.Contains(t, out.String(), "(the re-match): hold_ms 900,")
			if tc.result == "" {
				assert.NotContains(t, out.String(), "RESULT")
			} else {
				assert.Contains(t, out.String(), tc.result)
			}
		})
	}
}

func TestReason_HoldsNoData(t *testing.T) {
	quotes := errors.New("cannot convert " + planted)
	for _, err := range []error{
		quotes, at("reading", quotes), fmt.Errorf("%s: %w", planted, quotes), errors.Join(quotes, at("closing", quotes)),
		at("reading", &os.PathError{Op: "open", Path: planted, Err: os.ErrPermission}),
		at("reading", fmt.Errorf("%s: %w", planted, db.ErrWrongKey)),
	} {
		assert.NotContains(t, reason(err), planted)
	}
	assert.Equal(t, "reading: unexpected error (*errors.errorString)", reason(at("reading", quotes)))
	assert.Equal(t, "opening: "+db.ErrWrongKey.Error(), reason(at("opening", fmt.Errorf("x: %w", db.ErrWrongKey))))
}

// Every refused log line of the daemon keeps its error to itself.
func TestDaemonLog_HoldsNoData(t *testing.T) {
	l := &daemonLog{}
	for _, text := range []string{"writer lease: the step failed: ", "briefing: ", "failed to save last briefing time: ", "something: ", ""} {
		_, _ = l.Write([]byte(text + planted + "\nand " + planted + "\n"))
	}
	var out bytes.Buffer
	r := &rehearsal{out: &out}
	require.Error(t, r.printDaemonLog(l))
	assert.NotContains(t, out.String(), planted)
}

// underLooseProfile is the start of a command in a sandbox that allows all.
func underLooseProfile(t *testing.T) []string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	start := []string{"/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)"}
	if err := exec.Command(start[0], append(start[1:], "/usr/bin/true")...).Run(); err != nil {
		t.Skip("sandbox-exec does not run here (a sandbox around the tests?)")
	}
	return start
}

// A sandbox that allows everything is none.
func TestSandbox_AnotherIsRefused(t *testing.T) {
	start := underLooseProfile(t)
	c := &tool{t: t, folder: copyFolder(t, resolvedTemp(t)), helper: "tool-in-sandbox", before: start}
	out, code := c.call("probe")
	assert.Equal(t, exitRefused, code, out)
	assert.Contains(t, out, "not denied to this process: file-read-data")
}

// underProfile is the start of a command under rehearse.sb.
func underProfile(t *testing.T, folder, live, conf string) []string {
	t.Helper()
	bin := underLooseProfile(t)[0]
	exe, err := os.Executable()
	require.NoError(t, err)
	exe, err = filepath.EvalSymlinks(exe)
	require.NoError(t, err)
	wd, err := os.Getwd()
	require.NoError(t, err)
	return []string{bin, "-D", "TOOL=" + exe, "-D", "BUNDLE=" + filepath.Dir(exe), "-D", "FOLDER=" + folder,
		"-D", "LIVE_ROOT=" + live, "-D", "CONFIG_DIR=" + conf, "-f", filepath.Join(wd, "rehearse.sb")}
}

func resolvedTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

// The profile lets every step work on a plain copy. The Keychain is not
// asked here: only the signed tool can show that part.
func TestSandbox_AllSteps(t *testing.T) {
	live, err := liveRoot()
	require.NoError(t, err)
	folder := oldCopy(t)
	allSteps(&tool{t: t, folder: folder, helper: "tool-in-sandbox", before: underProfile(t, folder, live, resolvedTemp(t))})
}

// The profile denies what it is for. The live data and the config here are
// folders of the test.
func TestSandbox_Denies(t *testing.T) {
	folder, live, conf, outside := resolvedTemp(t), resolvedTemp(t), resolvedTemp(t), resolvedTemp(t)
	for _, dir := range []string{live, conf, outside, folder} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600))
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	exe, err := os.Executable()
	require.NoError(t, err)
	exe, err = filepath.EvalSymlinks(exe)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	argv := append(underProfile(t, folder, live, conf), exe, folder, live, conf, outside, listener.Addr().String())
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{"HOME=" + folder, "TMPDIR=" + folder, helperEnv + "=try"}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, "ok\n", string(out))
}

// tryForbidden runs inside the sandbox and names each thing that is not as
// the profile promises.
func tryForbidden(args []string) int {
	folder, live, conf, outside, address := args[0], args[1], args[2], args[3], args[4]
	read := func(dir string) error { _, err := os.ReadFile(filepath.Join(dir, "file")); return err }
	write := func(dir string) error { return os.WriteFile(filepath.Join(dir, "new"), []byte("x"), 0o600) }
	wrong := 0
	check := func(what string, err error, allowed bool) {
		if (err == nil) != allowed {
			fmt.Printf("%s: allowed = %t\n", what, err == nil)
			wrong++
		}
	}
	check("read the folder", read(folder), true)
	check("write the folder", write(folder), true)
	check("read the live data", read(live), false)
	check("write the live data", write(live), false)
	_, err := os.ReadDir(live)
	check("list the live data", err, false)
	check("read the config", read(conf), false)
	check("write the config", write(conf), false)
	check("write outside", write(outside), false)
	check("read outside", read(outside), false)
	check("start a program", exec.Command("/usr/bin/true").Run(), false)
	conn, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err == nil {
		_ = conn.Close()
	}
	check("the network", err, false)
	if wrong > 0 {
		return 1
	}
	fmt.Println("ok")
	return 0
}
