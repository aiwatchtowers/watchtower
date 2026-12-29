package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// quietStartMigration is the version of migrations/<n>_quiet_start.sql.
// Renumbering the file changes its name and this constant only: the version
// before it comes from the embedded list.
const quietStartMigration int64 = 275

// versionBeforeQuietStart is the highest embedded version below
// quietStartMigration (the numbers may have gaps).
func versionBeforeQuietStart(t *testing.T) int64 {
	t.Helper()
	all, err := loadMigrations()
	require.NoError(t, err)
	var before int64
	found := false
	for _, m := range all {
		if m.version == quietStartMigration {
			found = true
		}
		if m.version < quietStartMigration && m.version > before {
			before = m.version
		}
	}
	require.True(t, found, "no embedded migration has version %d: fix quietStartMigration", quietStartMigration)
	require.Positive(t, before)
	return before
}

// beforeQuietStart is the image of a database migrated to the version before
// the quiet start file, made once: every case below starts from a copy of
// it, so each pays for one migration and not for the whole history.
var beforeQuietStart struct {
	once     sync.Once
	snapshot []byte
	err      error
}

// openBeforeQuietStart opens a database at the version before the quiet
// start file, with the statements of seed run on it.
func openBeforeQuietStart(t *testing.T, seed ...string) *sql.DB {
	t.Helper()
	version := versionBeforeQuietStart(t)
	beforeQuietStart.once.Do(func() {
		raw, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			beforeQuietStart.err = err
			return
		}
		defer raw.Close()
		raw.SetMaxOpenConns(1)
		if beforeQuietStart.err = gooseUpTo(raw, "migrations", version); beforeQuietStart.err != nil {
			return
		}
		beforeQuietStart.err = withDriverConn(raw, func(dc any) error {
			s, ok := dc.(serializer)
			if !ok {
				return errors.New("sqlite driver connection does not support Serialize")
			}
			var err error
			beforeQuietStart.snapshot, err = s.Serialize("main")
			return err
		})
	})
	require.NoError(t, beforeQuietStart.err)
	d, err := cloneFromSnapshot(beforeQuietStart.snapshot)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	v, err := goose.GetDBVersion(d.DB)
	require.NoError(t, err)
	require.Equal(t, version, v, "the copy is at the version before the quiet start file")
	for _, q := range seed {
		_, err := d.Exec(q)
		require.NoError(t, err, q)
	}
	return d.DB
}

func applyQuietStart(t *testing.T, raw *sql.DB) {
	t.Helper()
	require.NoError(t, gooseUpTo(raw, "migrations", quietStartMigration))
}

type quietStartSetup struct {
	State, Words, FreshStart, FreshStartError string
	Revision, FreshStartAt                    int64
}

func readQuietStartSetup(t *testing.T, raw *sql.DB) quietStartSetup {
	t.Helper()
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM inbox_setup`).Scan(&n))
	require.Equal(t, 1, n, "inbox_setup holds exactly one row")
	var s quietStartSetup
	require.NoError(t, raw.QueryRow(`SELECT state, words, revision, fresh_start, fresh_start_at, fresh_start_error
		FROM inbox_setup WHERE id = 1`).Scan(&s.State, &s.Words, &s.Revision, &s.FreshStart, &s.FreshStartAt, &s.FreshStartError))
	return s
}

// modulesSetUp lists the modules whose set_up_at is set, sorted.
func modulesSetUp(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.Query(`SELECT module_id, set_up_at, removed_at FROM module_state ORDER BY module_id`)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		var setUp, removed sql.NullInt64
		require.NoError(t, rows.Scan(&id, &setUp, &removed))
		assert.Falsef(t, removed.Valid, "the migration removes no module (%s)", id)
		if setUp.Valid {
			assert.Positivef(t, setUp.Int64, "%s: set_up_at is Unix seconds", id)
			out = append(out, id)
		}
	}
	require.NoError(t, rows.Err())
	return out
}

// TestQuietStart_EmptyDatabase: a new install is not set up, has nothing to
// clear (P16) and no module with output.
func TestQuietStart_EmptyDatabase(t *testing.T) {
	t.Parallel()
	raw := openBeforeQuietStart(t)
	applyQuietStart(t, raw)

	assert.Equal(t, quietStartSetup{State: "new", FreshStart: "none"}, readQuietStartSetup(t, raw))
	assert.Empty(t, modulesSetUp(t, raw))
	for _, table := range []string{"inbox_rules", "inbox_fresh_seen", "module_state"} {
		var n int
		require.NoError(t, raw.QueryRow(`SELECT count(*) FROM `+table).Scan(&n))
		assert.Zerof(t, n, "%s starts empty", table)
	}
}

// automationWithRun seeds one personal recipe and one run of it, for the
// automation_outputs rows of the cases below.
var automationWithRun = []string{
	`INSERT INTO automations (id, slug, scope, path) VALUES (1, 'weekly', 'personal', 'automations/weekly.md')`,
	`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'schedule', 'succeeded')`,
}

// TestQuietStart_UsedDatabase: each trace of an old Inbox alone makes the
// fresh start pending (§1.1, P16); a report is not an Inbox card.
func TestQuietStart_UsedDatabase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		seed []string
		want string
	}{
		{"an inbox item", []string{
			`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type) VALUES ('1:C1', '1.000100', '1:U1', 'mention')`,
		}, "pending"},
		{"a brief", []string{
			`INSERT INTO briefings (user_id, date) VALUES ('1:U1', '2026-01-05')`,
		}, "pending"},
		{"an automation card in the Inbox", append(slices.Clone(automationWithRun),
			`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (1, 1, 'inbox', 'Weekly', 'A card.')`,
		), "pending"},
		{"a dismissed automation card", append(slices.Clone(automationWithRun),
			`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, dismissed_at) VALUES (1, 1, 'inbox', 'Weekly', 'A card.', '2026-01-05T10:00:00Z')`,
		), "pending"},
		{"an owner folder", []string{
			`INSERT INTO inbox_folders (kind, parent_id, slug, title) SELECT 'owner', id, 'clients', 'Clients' FROM inbox_folders WHERE kind = 'root'`,
		}, "pending"},
		{"a report alone", append(slices.Clone(automationWithRun),
			`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (1, 1, 'report', 'Weekly', 'A report.')`,
		), "none"},
		{"a briefing output alone", append(slices.Clone(automationWithRun),
			`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body) VALUES (1, 1, 'briefing', 'Weekly', 'A note.')`,
		), "none"},
		{"synced data alone", []string{
			`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1767607200.000100', '1:U1', 'Hello')`,
		}, "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			raw := openBeforeQuietStart(t, c.seed...)
			applyQuietStart(t, raw)
			assert.Equal(t, quietStartSetup{State: "new", FreshStart: c.want}, readQuietStartSetup(t, raw))
		})
	}
}

// moduleOutputCase is one case of testdata/module_output_cases.json, the
// file the Desktop's readiness check is tested on too.
type moduleOutputCase struct {
	Name      string   `json:"name"`
	Source    string   `json:"source"`
	AttemptOf []string `json:"attempt_of"`
	SQL       []string `json:"sql"`
	SetUp     []string `json:"set_up"`
}

type moduleOutputFile struct {
	Modules []string           `json:"modules"`
	Cases   []moduleOutputCase `json:"cases"`
}

func loadModuleOutputCases(t *testing.T) moduleOutputFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "module_output_cases.json"))
	require.NoError(t, err)
	var f moduleOutputFile
	require.NoError(t, json.Unmarshal(raw, &f))
	require.NotEmpty(t, f.Cases)
	return f
}

// quietStartModules are the module ids the migration may write (plan Task 1,
// Interfaces).
var quietStartModules = []string{
	"workbench", "watchman", "meetings", "catch-up", "digests", "people", "memory", "statistics",
	"tracks", "morning-brief", "idea-finder", "track-my-threads",
}

// moduleOutputSources are the sources of output of the plan's table: each
// has its own positive case, not one case per module.
var moduleOutputSources = []string{
	"projects",
	"watchman_arming", "watchman_workbenches",
	"calendar_events", "meeting_transcripts",
	"catchup_recaps.topics", "catchup_recaps.decisions", "catchup_recaps.meetings", "catchup_recaps.needs_you",
	"digests", "stream_digests",
	"people_cards",
	"memory_nodes",
	"messages",
	"tracks", "tracks.auto",
	"automation_outputs.morning-brief", "automation_outputs.idea-finder", "automation_outputs.track-my-threads",
	"briefings", "day_plan_items",
	"ideas",
}

// runModuleOutputCase seeds the case before the migration, applies it and
// compares the whole set of modules set up. The broken JSON cases prove the
// migration itself succeeds: applyQuietStart fails the test otherwise.
func runModuleOutputCase(t *testing.T, c moduleOutputCase) {
	t.Helper()
	raw := openBeforeQuietStart(t, c.SQL...)
	applyQuietStart(t, raw)
	want := slices.Clone(c.SetUp)
	sort.Strings(want)
	if want == nil {
		want = []string{}
	}
	got := modulesSetUp(t, raw)
	assert.Equal(t, want, got)
	for _, m := range c.AttemptOf {
		assert.NotContainsf(t, got, m, "an attempt set %s up", m)
	}
}

// TestQuietStart_ModulesWithOutputAreSetUp: every source of output sets its
// module up, and no other (§2.2, P18).
func TestQuietStart_ModulesWithOutputAreSetUp(t *testing.T) {
	t.Parallel()
	f := loadModuleOutputCases(t)
	assert.ElementsMatch(t, quietStartModules, f.Modules, "the fixture lists the modules")
	covered := map[string]bool{}
	modules := map[string]bool{}
	for _, c := range f.Cases {
		require.NotEmptyf(t, c.Name, "a case has no name")
		for _, m := range append(slices.Clone(c.SetUp), c.AttemptOf...) {
			require.Containsf(t, quietStartModules, m, "%s: unknown module", c.Name)
		}
		if c.Source == "" {
			continue
		}
		require.Falsef(t, covered[c.Source], "source %s has two cases", c.Source)
		covered[c.Source] = true
		require.NotEmptyf(t, c.SetUp, "%s: a source sets a module up", c.Name)
		for _, m := range c.SetUp {
			modules[m] = true
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			runModuleOutputCase(t, c)
		})
	}
	for _, s := range moduleOutputSources {
		assert.Truef(t, covered[s], "no positive case for the source %s", s)
	}
	assert.Lenf(t, covered, len(moduleOutputSources), "a case names a source the plan's table does not have")
	for _, m := range quietStartModules {
		assert.Truef(t, modules[m], "no case sets %s up", m)
	}
}

// TestQuietStart_AttemptsAreNotOutput: a trace of an attempt sets nothing up
// (C10, P18a), and text that is not JSON neither fails the migration nor
// hides a good row beside it.
func TestQuietStart_AttemptsAreNotOutput(t *testing.T) {
	t.Parallel()
	f := loadModuleOutputCases(t)
	attempted := map[string]int{}
	n := 0
	for _, c := range f.Cases {
		if c.Source != "" && len(c.AttemptOf) == 0 {
			continue
		}
		n++
		for _, m := range c.AttemptOf {
			attempted[m]++
			require.NotContainsf(t, c.SetUp, m, "%s: the fixture sets up the module it calls an attempt", c.Name)
		}
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			runModuleOutputCase(t, c)
		})
	}
	// The plan's list: three recaps, a card, two ideas, a track, two day
	// plans, entity nodes, two digests, a run of each built-in, and broken
	// JSON in both columns alone and beside a good row.
	assert.GreaterOrEqual(t, n, 19)
	for m, want := range map[string]int{
		"catch-up": 4, "people": 1, "idea-finder": 3, "track-my-threads": 2,
		"morning-brief": 3, "memory": 1, "digests": 3,
	} {
		assert.GreaterOrEqualf(t, attempted[m], want, "attempt cases of %s", m)
	}
}

// TestQuietStart_ModuleOutputCasesRunOnTheMigratedSchema: the Desktop reads
// the same file on the current schema, so every statement must run there.
func TestQuietStart_ModuleOutputCasesRunOnTheMigratedSchema(t *testing.T) {
	t.Parallel()
	for _, c := range loadModuleOutputCases(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			d := OpenTestDB(t)
			for _, q := range c.SQL {
				_, err := d.Exec(q)
				require.NoError(t, err, q)
			}
		})
	}
}

// TestQuietStart_Schema: every table and column of §1.1 with its default,
// and every CHECK.
func TestQuietStart_Schema(t *testing.T) {
	t.Parallel()
	raw := openBeforeQuietStart(t,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type) VALUES (1, '1:C1', '1.000100', '1:U1', 'mention')`,
		`INSERT INTO tracks (id, text) VALUES (1, 'Follow the launch')`,
		`INSERT INTO track_events (id, track_id) VALUES (1, 1)`,
		`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, '', 1, 1)`)
	applyQuietStart(t, raw)

	type column struct {
		Type    string
		NotNull bool
		Default sql.NullString
		PK      int
	}
	columns := func(table string) map[string]column {
		rows, err := raw.Query(`SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?)`, table)
		require.NoError(t, err)
		defer rows.Close()
		out := map[string]column{}
		for rows.Next() {
			var name string
			var c column
			require.NoError(t, rows.Scan(&name, &c.Type, &c.NotNull, &c.Default, &c.PK))
			out[name] = c
		}
		require.NoError(t, rows.Err())
		return out
	}
	text := func(def string) column {
		return column{Type: "TEXT", NotNull: true, Default: sql.NullString{String: def, Valid: true}}
	}
	integer := func(def string) column {
		return column{Type: "INTEGER", NotNull: true, Default: sql.NullString{String: def, Valid: true}}
	}
	now := "strftime('%Y-%m-%dT%H:%M:%SZ','now')"

	assert.Equal(t, map[string]column{
		"rule_key":   {Type: "TEXT", NotNull: true, PK: 1},
		"action":     {Type: "TEXT", NotNull: true},
		"senders":    text(`'[]'`),
		"channels":   text(`'[]'`),
		"projects":   text(`'[]'`),
		"kinds":      text(`'[]'`),
		"label":      text(`''`),
		"origin":     {Type: "TEXT", NotNull: true},
		"position":   integer("0"),
		"created_at": text(now),
	}, columns("inbox_rules"))
	assert.Equal(t, map[string]column{
		"id":                {Type: "INTEGER", PK: 1},
		"state":             text(`'new'`),
		"words":             text(`''`),
		"revision":          integer("0"),
		"fresh_start":       text(`'none'`),
		"fresh_start_at":    integer("0"),
		"fresh_start_error": text(`''`),
		"updated_at":        text(now),
	}, columns("inbox_setup"))
	assert.Equal(t, map[string]column{
		"source":     {Type: "TEXT", NotNull: true, PK: 1},
		"account_id": {Type: "INTEGER", NotNull: true, PK: 2},
		"kind":       {Type: "TEXT", NotNull: true, PK: 3},
		"ref":        {Type: "TEXT", NotNull: true, PK: 4},
		"version":    text(`''`),
	}, columns("inbox_fresh_seen"))
	assert.Equal(t, map[string]column{
		"module_id":  {Type: "TEXT", NotNull: true, PK: 1},
		"set_up_at":  {Type: "INTEGER"},
		"removed_at": {Type: "INTEGER"},
	}, columns("module_state"))
	assert.Equal(t, text(`''`), columns("inbox_items")["rule_action"])
	assert.Equal(t, text(`''`), columns("inbox_items")["rule_key"])
	assert.Equal(t, text(`''`), columns("inbox_items")["unlisted_messages"])
	assert.Equal(t, text(`''`), columns("track_events")["source_permalink"])
	assert.Equal(t, text(`''`), columns("chat_conversations")["brainstorm"])

	// Rows written before the migration take the defaults.
	var action, key, permalink, brainstorm string
	require.NoError(t, raw.QueryRow(`SELECT rule_action, rule_key FROM inbox_items WHERE id = 1`).Scan(&action, &key))
	require.NoError(t, raw.QueryRow(`SELECT source_permalink FROM track_events WHERE id = 1`).Scan(&permalink))
	require.NoError(t, raw.QueryRow(`SELECT brainstorm FROM chat_conversations WHERE id = 1`).Scan(&brainstorm))
	assert.Equal(t, []string{"", "", "", ""}, []string{action, key, permalink, brainstorm})

	accepted := []string{
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r1', 'top', 'words')`,
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r2', 'fold', 'guess')`,
		`UPDATE inbox_setup SET state = 'rules', fresh_start = 'pending'`,
		`UPDATE inbox_setup SET state = 'skipped', fresh_start = 'done'`,
		`UPDATE chat_conversations SET brainstorm = 'open'`,
		`UPDATE chat_conversations SET brainstorm = 'accepted'`,
		`INSERT INTO module_state (module_id) VALUES ('workbench')`,
		`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref) VALUES ('google', 0, 'event', 'ev-of-no-account')`,
	}
	for _, q := range accepted {
		_, err := raw.Exec(q)
		assert.NoError(t, err, q)
	}
	refused := []string{
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r3', 'hide', 'words')`,
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r3', '', 'words')`,
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r3', 'top', 'model')`,
		`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r1', 'top', 'words')`,
		`INSERT INTO inbox_setup (id) VALUES (2)`,
		`UPDATE inbox_setup SET state = 'done'`,
		`UPDATE inbox_setup SET fresh_start = 'failed'`,
		`UPDATE chat_conversations SET brainstorm = 'closed'`,
		`INSERT INTO module_state (module_id) VALUES ('workbench')`,
		`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref) VALUES ('google', 0, 'event', 'ev-of-no-account')`,
	}
	for _, q := range refused {
		_, err := raw.Exec(q)
		assert.Error(t, err, q)
	}
}

// TestQuietStart_DownReversesUp: Down removes every table and column of the
// file and leaves the schema of the version before, and Up applies again.
func TestQuietStart_DownReversesUp(t *testing.T) {
	t.Parallel()
	seed := []string{
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type) VALUES (1, '1:C1', '1.000100', '1:U1', 'mention')`,
		`INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (1, 'Kept', 1, 1)`,
	}
	before := versionBeforeQuietStart(t)
	raw := openBeforeQuietStart(t, seed...)
	want := dumpSchema(t, &DB{DB: raw})

	applyQuietStart(t, raw)
	_, err := raw.Exec(`INSERT INTO inbox_rules (rule_key, action, origin) VALUES ('r1', 'top', 'words')`)
	require.NoError(t, err)
	require.NoError(t, gooseDownTo(raw, "migrations", before))

	v, err := goose.GetDBVersion(raw)
	require.NoError(t, err)
	require.Equal(t, before, v)
	assert.Equal(t, want, dumpSchema(t, &DB{DB: raw}))
	var title string
	require.NoError(t, raw.QueryRow(`SELECT title FROM chat_conversations WHERE id = 1`).Scan(&title))
	assert.Equal(t, "Kept", title, "Down keeps the rows of the altered tables")
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM inbox_items`).Scan(&n))
	assert.Equal(t, 1, n)

	applyQuietStart(t, raw)
	assert.Equal(t, quietStartSetup{State: "new", FreshStart: "pending"}, readQuietStartSetup(t, raw))
}

// TestQuietStart_FailedMigrationLeavesOldSchema: goose runs the file in one
// transaction, so a failure part-way leaves the version before it and the
// next open starts over. The inbox_items columns are added before
// inbox_rules is created, so the stray table fails the file after them.
func TestQuietStart_FailedMigrationLeavesOldSchema(t *testing.T) {
	t.Parallel()
	before := versionBeforeQuietStart(t)
	raw := openBeforeQuietStart(t, `CREATE TABLE inbox_rules (stray TEXT)`)
	want := dumpSchema(t, &DB{DB: raw})

	require.Error(t, gooseUpTo(raw, "migrations", quietStartMigration))

	v, err := goose.GetDBVersion(raw)
	require.NoError(t, err)
	assert.Equal(t, before, v)
	var n int
	require.NoError(t, raw.QueryRow(`SELECT count(*) FROM pragma_table_info('inbox_items') WHERE name = 'rule_action'`).Scan(&n))
	assert.Zero(t, n, "inbox_items has no rule_action")
	assert.Equal(t, want, dumpSchema(t, &DB{DB: raw}), "nothing of the file is left")

	// With the stray table gone the next open applies the file whole.
	_, err = raw.Exec(`DROP TABLE inbox_rules`)
	require.NoError(t, err)
	applyQuietStart(t, raw)
	assert.Equal(t, quietStartSetup{State: "new", FreshStart: "none"}, readQuietStartSetup(t, raw))
}
