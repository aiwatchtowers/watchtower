package main

import (
	"bytes"
	"context"
	"database/sql"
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
)

// helperEnv turns the test binary into the tool ("tool"), or into a probe of
// the sandbox ("try", tryForbidden). Each step runs in a process of its own,
// as in the rehearsal: the lock metrics read their threshold once per process.
const helperEnv = "REHEARSE_TEST_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "tool":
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
	cmd.Env = []string{"HOME=" + c.folder, "TMPDIR=" + c.folder, helperEnv + "=tool"}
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
	assert.Regexp(t, `(?m)^longest hold_ms: \d+, its wait_ms: \d+, in internal/`, out)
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
	assert.Contains(t, out, "new items, gmail: 0\n", "the mail was stored before the clearing")
	assert.Contains(t, out, "new items, slack: 0 (nothing to look at: no account)")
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
	assert.Contains(t, c.do("detect"), "new items, gmail: 1\n")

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

// sandboxed is the start of a command under rehearse.sb.
func sandboxed(t *testing.T, folder, live, conf string) []string {
	t.Helper()
	const bin = "/usr/bin/sandbox-exec"
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec is macOS only")
	}
	if err := exec.Command(bin, "-p", "(version 1)(allow default)", "/usr/bin/true").Run(); err != nil {
		t.Skip("sandbox-exec does not run here (a sandbox around the tests?)")
	}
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
	allSteps(&tool{t: t, folder: folder, before: sandboxed(t, folder, live, resolvedTemp(t))})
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
	argv := append(sandboxed(t, folder, live, conf), exe, folder, live, conf, outside, listener.Addr().String())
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
