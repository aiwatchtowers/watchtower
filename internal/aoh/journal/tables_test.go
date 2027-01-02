package journal

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// updateGolden regenerates testdata/classes.golden:
//
//	go test ./internal/aoh/journal/ -run TestAOHClassTableMatchesPlan -update
var updateGolden = flag.Bool("update", false, "update the (table, class) golden")

// column is one column of the migrated schema (pragma_table_xinfo, so
// generated columns are included; hidden virtual-table columns are not).
type column struct {
	typ                            string
	notNull, hasDefault, generated bool
}

// schema is a freshly migrated database (main's and the AOH's goose runs):
// every table with its columns and foreign keys. FTS5 shadow tables are left
// out: SQLite writes them for their virtual table, which carries the class.
type schema struct {
	db   *db.DB
	cols map[string][]string
	info map[string]map[string]column
	fks  map[string]map[string]string // table → from column → parent table
}

var (
	schemaOnce   sync.Once
	sharedSchema *schema
	schemaErr    error
)

// loadSchema migrates one in-memory database per test binary and reads it;
// the tests only read it (the row-filter test writes into a database of its
// own).
func loadSchema(t *testing.T) *schema {
	t.Helper()
	schemaOnce.Do(func() {
		var d *db.DB
		if d, schemaErr = db.Open(":memory:"); schemaErr == nil {
			sharedSchema = readSchema(t, d)
		}
	})
	require.NoError(t, schemaErr)
	require.NotNil(t, sharedSchema, "reading the schema failed in an earlier test")
	return sharedSchema
}

func readSchema(t *testing.T, d *db.DB) *schema {
	t.Helper()
	rows, err := d.Query(`SELECT name, COALESCE(sql, '') FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	require.NoError(t, err)
	defer rows.Close()
	var names []string
	virtual := map[string]bool{}
	for rows.Next() {
		var name, sql string
		require.NoError(t, rows.Scan(&name, &sql))
		names = append(names, name)
		if strings.HasPrefix(strings.ToUpper(sql), "CREATE VIRTUAL TABLE") {
			virtual[name] = true
		}
	}
	require.NoError(t, rows.Err())

	shadow := func(name string) bool {
		for vt := range virtual {
			for _, suffix := range []string{"_config", "_data", "_docsize", "_idx", "_content"} {
				if name == vt+suffix {
					return true
				}
			}
		}
		return false
	}
	s := &schema{db: d, cols: map[string][]string{}, info: map[string]map[string]column{}, fks: map[string]map[string]string{}}
	for _, name := range names {
		if shadow(name) {
			continue
		}
		s.info[name] = map[string]column{}
		s.readColumns(t, name)
		s.readFKs(t, name)
	}
	require.Greater(t, len(s.cols), 150, "the migrated schema looks empty")
	return s
}

func (s *schema) readColumns(t *testing.T, name string) {
	t.Helper()
	cols, err := s.db.Query(`SELECT name, type, "notnull", dflt_value IS NOT NULL, hidden FROM pragma_table_xinfo(?)`, name)
	require.NoError(t, err)
	defer cols.Close()
	for cols.Next() {
		var c, typ string
		var nn, dflt bool
		var hidden int
		require.NoError(t, cols.Scan(&c, &typ, &nn, &dflt, &hidden))
		if hidden == 1 {
			continue
		}
		s.cols[name] = append(s.cols[name], c)
		s.info[name][c] = column{typ: typ, notNull: nn, hasDefault: dflt, generated: hidden > 1}
	}
	require.NoError(t, cols.Err())
}

func (s *schema) readFKs(t *testing.T, name string) {
	t.Helper()
	fks, err := s.db.Query(`SELECT "from", "table" FROM pragma_foreign_key_list(?)`, name)
	require.NoError(t, err)
	defer fks.Close()
	for fks.Next() {
		var from, parent string
		require.NoError(t, fks.Scan(&from, &parent))
		if s.fks[name] == nil {
			s.fks[name] = map[string]string{}
		}
		s.fks[name][from] = parent
	}
	require.NoError(t, fks.Err())
}

// parses checks that pred is a valid WHERE over table.
func (s *schema) parses(t *testing.T, table, pred string) {
	t.Helper()
	rows, err := s.db.Query(`SELECT 1 FROM ` + table + ` WHERE ` + pred + ` LIMIT 0`)
	require.NoErrorf(t, err, "%s: predicate %q does not parse", table, pred)
	defer rows.Close()
	require.NoError(t, rows.Err())
}

// remapRules are the computed Remap targets (TableSpec.Remap).
var remapRules = []string{"@calendar_id", "@media_parent", "@agent_action_context", "@action_source"}

// fillRules are the computed Fill values (TableSpec.Fill).
var fillRules = []string{"''", "NULL", "@recipe_path"}

// naturalKeyRules, scrubRules and accountRules are the computed NaturalKey,
// Scrub and AccountRef.Rules values (their transforms are Tasks 13–15).
var (
	naturalKeyRules = []string{"@automation_key"}
	scrubRules      = []string{"@drop_attention_sources", "@drop_workbench_automation_notes"}
	accountRules    = []string{"@inbox_source_key", "@agent_action_context", "@agent_action_args", "@calendar_account", "@learned_rule_scope", "@inbox_rule_ids"}
)

func shipped(c Class) bool {
	return c == Journal || c == JournalOwner || c == HostScoped || c == Config
}

// sensitiveColumn names columns that hold local paths, secrets or transcript
// text by their name; a shipped table must deny every one of them.
var sensitiveColumn = regexp.MustCompile(`(^|_)(path|secret|password|token)$|transcript_text|source_text|audio|chapters_json`)

func TestAOHColumnAllowListCoversSchema(t *testing.T) {
	s := loadSchema(t)
	schema := s.cols

	for name := range schema {
		_, ok := Spec(name)
		require.Truef(t, ok, "table %s has no class: add it to journal.Tables (or a Deny prefix)", name)
	}
	for name := range Tables {
		require.Containsf(t, schema, name, "journal.Tables names %s, which the schema does not have", name)
		for _, p := range Deny {
			require.Falsef(t, strings.HasPrefix(name, p), "%s matches the Deny prefix %q: drop its Tables row", name, p)
		}
	}

	for name, cols := range schema {
		spec, _ := Spec(name)
		if !shipped(spec.Class) {
			require.Emptyf(t, spec.Columns, "%s (%s) ships nothing, so it lists no columns", name, spec.Class)
			require.Emptyf(t, spec.Denied, "%s (%s) ships nothing, so it denies no columns", name, spec.Class)
			require.Emptyf(t, spec.NaturalKey, "%s (%s) ships nothing, so it has no natural key", name, spec.Class)
			require.Nilf(t, spec.Account, "%s (%s) ships nothing, so it names no account", name, spec.Class)
			require.Emptyf(t, spec.Raw30d, "%s (%s) ships nothing, so it has no seed window", name, spec.Class)
			require.Emptyf(t, spec.SeedKeep, "%s (%s) ships nothing, so it keeps no old rows", name, spec.Class)
			require.Emptyf(t, spec.Where, "%s (%s) ships nothing, so it filters no rows", name, spec.Class)
			require.Emptyf(t, spec.Remap, "%s (%s) ships nothing, so it remaps nothing", name, spec.Class)
			require.Emptyf(t, spec.Fill, "%s (%s) ships nothing, so it fills nothing", name, spec.Class)
			require.Falsef(t, spec.OneWay, "%s (%s) ships nothing, so it is not one-way", name, spec.Class)
			continue
		}
		require.NotEmptyf(t, spec.Columns, "%s ships rows but lists no columns", name)
		require.NotEmptyf(t, spec.NaturalKey, "%s ships rows but has no natural key", name)
		seen := map[string]bool{}
		for _, c := range spec.Columns {
			require.NotEqualf(t, "*", c, "%s: the allow-list is never *", name)
			require.Containsf(t, cols, c, "%s.Columns names %s, which the table does not have", name, c)
			require.Falsef(t, seen[c], "%s lists %s twice", name, c)
			seen[c] = true
			require.Falsef(t, sensitiveColumn.MatchString(c), "%s.%s looks like a path, secret or transcript: deny it", name, c)
		}
		for _, c := range spec.Denied {
			require.Containsf(t, cols, c, "%s.Denied names %s, which the table does not have", name, c)
			require.Falsef(t, seen[c], "%s.%s is both shipped and denied", name, c)
			seen[c] = true
		}
		for _, c := range cols {
			require.Truef(t, seen[c], "%s.%s is neither shipped nor denied: decide it in journal.Tables", name, c)
		}
		for _, c := range spec.NaturalKey {
			if strings.HasPrefix(c, "@") {
				require.Containsf(t, naturalKeyRules, c, "%s: unknown natural key rule", name)
				require.Lenf(t, spec.NaturalKey, 1, "%s: a natural key rule stands alone", name)
				continue
			}
			require.Containsf(t, spec.Columns, c, "%s: natural key column %s must ship", name, c)
		}
		for c, rule := range spec.Scrub {
			require.Containsf(t, spec.Columns, c, "%s: scrubbed column %s must ship", name, c)
			ruleName, _, _ := strings.Cut(rule, ":") // "@<rule>:<arguments>"
			require.Containsf(t, scrubRules, ruleName, "%s.%s: unknown scrub rule", name, c)
		}
		if spec.Raw30d != "" {
			require.Containsf(t, spec.Columns, spec.Raw30d, "%s: seed window column %s must ship", name, spec.Raw30d)
		}
		if spec.SeedKeep != "" {
			require.NotEmptyf(t, spec.Raw30d, "%s: SeedKeep widens a 30-day seed, so Raw30d is set", name)
			s.parses(t, name, spec.SeedKeep)
		}
		if spec.Where != "" {
			s.parses(t, name, spec.Where)
		}
		if spec.OneWay {
			require.Equalf(t, Journal, spec.Class, "%s: only a Journal table is one-way", name)
		}
		for c, to := range spec.Remap {
			require.Containsf(t, spec.Columns, c, "%s: remapped column %s must ship", name, c)
			if !slices.Contains(remapRules, to) {
				require.Containsf(t, schema, to, "%s.%s remaps through %s, neither a table nor a rule", name, c, to)
			}
		}
		for c, v := range spec.Fill {
			require.Containsf(t, spec.Denied, c, "%s: filled column %s must be denied", name, c)
			require.Containsf(t, fillRules, v, "%s.%s: unknown fill %q", name, c, v)
		}
		for _, c := range spec.Denied {
			info := s.info[name][c]
			if info.notNull && !info.hasDefault && !info.generated {
				require.Containsf(t, spec.Fill, c, "%s.%s is denied, NOT NULL and has no default: give it a Fill", name, c)
			}
			if _, fk := s.fks[name][c]; fk {
				require.Containsf(t, spec.Fill, c, "%s.%s is a denied reference: Fill it (NULL) so no foreign id lands", name, c)
			}
		}
		if a := spec.Account; a != nil {
			for c, rule := range a.Rules {
				require.Containsf(t, spec.Columns, c, "%s: account column %s must ship", name, c)
				require.Containsf(t, accountRules, rule, "%s.%s: unknown account rule", name, c)
			}
			require.Truef(t, a.IDColumn != "" || len(a.ByKind) > 0 || len(a.NamespacedColumns) > 0 || len(a.NamespacedEmbedded) > 0 || len(a.Rules) > 0,
				"%s: an AccountRef names a column", name)
			if a.IDColumn != "" || len(a.ByKind) > 0 {
				require.NotEmptyf(t, a.Source, "%s: an account id column needs its Source", name)
			}
			if a.ZeroIsNone {
				require.Truef(t, strings.HasPrefix(a.Source, "@") && a.IDColumn != "", "%s: ZeroIsNone reads an id column whose kind a row column names", name)
			}
			if col, ok := strings.CutPrefix(a.Source, "@"); ok {
				require.Containsf(t, spec.Columns, col, "%s: account source column %s must ship", name, col)
			} else {
				require.Emptyf(t, a.ByKind, "%s: ByKind needs Source @<column>", name)
			}
			for _, c := range append([]string{a.IDColumn}, a.NamespacedColumns...) {
				if c != "" {
					require.Containsf(t, spec.Columns, c, "%s: account column %s must ship", name, c)
				}
			}
			for _, e := range a.NamespacedEmbedded {
				c, _, _ := strings.Cut(e, ":") // "<column>:<JSON path>"
				require.Containsf(t, spec.Columns, c, "%s: account column %s must ship", name, c)
			}
			for kind, c := range a.ByKind {
				require.Containsf(t, spec.Columns, c, "%s: account column %s of kind %s must ship", name, c, kind)
			}
		}
		if spec.Class == HostScoped {
			require.Truef(t, slices.Equal(spec.NaturalKey, []string{"host", "origin_id"}) ||
				slices.Equal(spec.NaturalKey, []string{"call_id"}) || slices.Contains(spec.NaturalKey, "run_id"),
				"%s: a host-scoped key is (host, origin_id), call_id, or its run's remapped run_id", name)
		}
	}

	recaps, _ := Spec("meeting_recaps")
	require.Contains(t, recaps.Denied, "source_text", "the recap's transcript text never ships")
	for name := range schema {
		spec, _ := Spec(name)
		require.NotContainsf(t, spec.Columns, "chapters_json", "%s ships chapters_json", name)
	}
}

// watermarkColumn names columns that look like sync progress: every hit in
// an account table or the workspace row is projected or kept local.
var watermarkColumn = regexp.MustCompile(`^last_|_last_|watermark|cursor|_ts$|history_|_floor$|_day$|seeded_at$|_uid$|uidvalidity|checked_at$|done_at$|fastforward|synced_at$|first_cycle|expires_at$|_ok_at$|revoked_at$`)

func TestAOHCursorProjectionCoversEveryWatermark(t *testing.T) {
	schema := loadSchema(t).cols
	authState := regexp.MustCompile(`^(memory_|access_ok_at$|revoked_at$|status$|error$|client_id$|app_id$|refresh_token|enabled$)`)
	cursorTable := func(table string) bool { return table == "workspace" || strings.HasSuffix(table, "_accounts") }

	projected := map[string]bool{}
	for _, p := range Projections {
		cols, ok := schema[p.Table]
		require.Truef(t, ok, "projection of %s: no such table", p.Table)
		require.Truef(t, cursorTable(p.Table), "projection of %s: only account tables and workspace project", p.Table)
		require.NotEmptyf(t, p.Columns, "projection of %s carries no column", p.Table)
		if p.Table == "workspace" {
			require.Empty(t, p.KeyColumns, "workspace is a singleton row")
		} else {
			require.NotEmptyf(t, p.KeyColumns, "projection of %s needs a key", p.Table)
			keys := strings.Split(p.KeyColumns, ",")
			for _, k := range keys {
				require.Containsf(t, cols, k, "projection of %s: key column %s missing", p.Table, k)
				require.NotEqualf(t, "id", k, "projection of %s: the local row id is no key", p.Table)
			}
			for _, n := range p.Namespaced {
				require.Containsf(t, keys, n, "projection of %s: namespaced column %s is no key column", p.Table, n)
			}
		}
		for _, c := range p.Columns {
			require.Containsf(t, cols, c, "projection of %s: column %s missing", p.Table, c)
			require.Falsef(t, authState.MatchString(c), "%s.%s is auth state or primary-only: it never travels", p.Table, c)
			projected[p.Table+"."+c] = true
		}
		got, ok := ProjectionFor(p.Table)
		require.True(t, ok)
		require.Equal(t, p, got)
	}
	// Host-independent keys: the Slack user id is namespaced by the local
	// account id; a mailbox is its provider, server, user and folder.
	slackP, _ := ProjectionFor("slack_accounts")
	require.Contains(t, slackP.Namespaced, "current_user_id")
	emailP, _ := ProjectionFor("email_accounts")
	require.Equal(t, "provider,host,port,email_address,folder", emailP.KeyColumns)

	for key, reason := range keepLocal {
		table, col, ok := strings.Cut(key, ".")
		require.True(t, ok, key)
		require.Containsf(t, schema[table], col, "keepLocal names %s, which the schema does not have", key)
		require.NotEmptyf(t, strings.TrimSpace(reason), "keepLocal %s needs its one-line reason", key)
		require.Falsef(t, projected[key], "%s is both projected and kept local", key)
	}

	hits := 0
	for table, cols := range schema {
		if !cursorTable(table) {
			continue
		}
		spec, _ := Spec(table)
		require.Equalf(t, HostLocal, spec.Class, "%s: the row is per host (§5.1); only the projection travels", table)
		for _, c := range cols {
			if !watermarkColumn.MatchString(c) {
				continue
			}
			hits++
			key := table + "." + c
			require.Truef(t, projected[key] || keepLocal[key] != "",
				"%s looks like a sync watermark: project it in journal.Projections or keep it local with a reason", key)
		}
	}
	require.Greater(t, hits, 30, "the watermark sweep matched too few columns")
}

// TestAOH03_NothingPrivateOrWorkbenchJournalled guards AOH-03: workbench,
// Watchman, transcripts and audio, agent analytics, Knowledge, the memory
// index, the chat tables and each host's own ledgers never ship.
func TestAOH03_NothingPrivateOrWorkbenchJournalled(t *testing.T) {
	s := loadSchema(t)
	schema := s.cols

	for _, p := range []string{"chat_", "kb_", "ext_", "memory_", "terminal_", "review_", "spec_review", "watchman_", "workbench_"} {
		require.Containsf(t, Deny, p, "Deny must keep the %q prefix (spec §6.3)", p)
	}
	never := regexp.MustCompile(`^(chat_|kb_|ext_|memory_|terminal_|review_|spec_review|watchman_|workbench_|agent_log_|voice_|project_|handback_)`)
	named := []string{
		// workbench and its sessions
		"projects", "owner_asks", "agent_session_tombstones", "coach_proposals", "permission_requests",
		"session_messages", "session_outside_touches", "instruction_chat_lines", "instruction_suggestions",
		// transcripts and audio (MEETPRIV)
		"meeting_transcripts", "pending_transcripts", "transcripts_fts", "transcripts_prefix_fts",
		// knowledge links
		"doc_links",
		// each host's own ledgers
		"tower_requests", "account_purges", "goose_db_version", "aoh_goose_db_version",
		// owner trust and Desktop singletons
		"tool_trust", "owner_presence",
	}
	checked := 0
	for name := range schema {
		if !never.MatchString(name) && !slices.Contains(named, name) {
			continue
		}
		spec, _ := Spec(name)
		require.Containsf(t, []Class{Never, HostLocal}, spec.Class, "%s must never be journalled, got %s", name, spec.Class)
		checked++
	}
	for _, name := range named {
		require.Containsf(t, schema, name, "AOH-03 names %s, which the schema no longer has", name)
	}
	require.Greater(t, checked, 60, "the AOH-03 sweep matched too few tables")

	// Shipped tables that also hold chat, workbench or private rows ship
	// only the others: each has its row filter, and the filter parses.
	filtered := []string{
		"media_items", "idea_mentions", "targets", "target_status_history", "target_links",
		"automations", "automation_runs", "automation_outputs", "automation_state", "automation_tool_grants",
		"automation_run_steps", "automation_run_replay", "inbox_folder_routes",
		"meeting_recaps", "meeting_notes", "agent_actions", "llm_calls",
	}
	for _, name := range filtered {
		spec, _ := Spec(name)
		require.Truef(t, shipped(spec.Class), "%s ships", name)
		require.NotEmptyf(t, spec.Where, "%s holds chat, workbench or private rows: give it a Where", name)
		s.parses(t, name, spec.Where)
	}
	media, _ := Spec("media_items")
	require.Equal(t, "parent_kind IN ('slack', 'gmail', 'imap')", media.Where, "media ships only from shipped parents")
	recaps, _ := Spec("meeting_recaps")
	require.Equal(t, strings.ReplaceAll(db.RecapNotPrivate, "r.transcript_id", "meeting_recaps.transcript_id"), recaps.Where,
		"recaps of private recordings never ship (MEETPRIV)")
	require.Contains(t, recaps.Denied, "transcript_id")
	require.True(t, recaps.OneWay)
	notes, _ := Spec("meeting_notes")
	require.True(t, notes.OneWay)
	autos, _ := Spec("automations")
	require.Contains(t, autos.Where, "scope = 'personal'")
	mentions, _ := Spec("idea_mentions")
	require.Contains(t, mentions.Where, "'chat'")
	msgs, _ := Spec("messages")
	require.Contains(t, msgs.Denied, "ts_unix", "a generated column is recomputed by the receiver")
}

func TestAOHClassTableMatchesPlan(t *testing.T) {
	schema := loadSchema(t).cols
	names := make([]string, 0, len(schema))
	for name := range schema {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		spec, _ := Spec(name)
		fmt.Fprintf(&b, "%s\t%s\n", name, spec.Class)
	}
	golden := filepath.Join("testdata", "classes.golden")
	if *updateGolden {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(golden, []byte(b.String()), 0o644))
		return
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err, "missing golden: run with -update")
	require.Equal(t, string(want), b.String(), "a table's class changed: review it, then run with -update")
}

// noFKRefs are the shipped id columns that reference another table without
// a FOREIGN KEY; each must be remapped through it.
var noFKRefs = map[string]string{
	"tracks.automation_id":              "automations",
	"llm_calls.automation_id":           "automations",
	"llm_calls.automation_run_id":       "automation_runs",
	"automation_state.run_id":           "automation_runs",
	"calendar_events.calendar_id":       "@calendar_id",
	"calendar_events.id":                "@calendar_id",
	"calendar_calendars.id":             "@calendar_id",
	"meeting_recaps.event_id":           "@calendar_id",
	"meeting_notes.event_id":            "@calendar_id",
	"media_items.parent_key":            "@media_parent",
	"media_items.scope":                 "@media_parent",
	"automation_outputs.pressed_run_id": "automation_runs",
	"agent_actions.context_id":          "@agent_action_context",
	"inbox_items.target_id":             "targets",
	"ideas.converted_target_id":         "targets",
	"day_plan_items.source_id":          "targets", // when source_type = 'task' (RemapIf)
	"automation_run_steps.action_id":    "agent_actions",
	"reaction_commands.action_id":       "agent_actions", // when status = 'dispatched' (RemapIf)
	"targets.source_id":                 "@action_source",
}

// TestAOHRemapCoversHostLocalIDs: a shipped column holding an id the
// receiver numbers differently is remapped (spec §6.3 "Row ids"): ids into a
// host-scoped table or one keyed by (host, origin_id) (targets, outputs), into automations (P16: the primary inserts recipes
// outside the lease), into an account table, and the documented references
// without a FOREIGN KEY.
func TestAOHRemapCoversHostLocalIDs(t *testing.T) {
	s := loadSchema(t)
	for name := range s.cols {
		spec, _ := Spec(name)
		if !shipped(spec.Class) {
			continue
		}
		for from, parent := range s.fks[name] {
			if !slices.Contains(spec.Columns, from) {
				continue
			}
			pspec, _ := Spec(parent)
			if a := spec.Account; a != nil && (a.IDColumn == from || slices.Contains(slices.Collect(maps.Values(a.ByKind)), from)) {
				continue // mapped through the account map (Task 15)
			}
			switch {
			case pspec.Class == HostScoped, hostOrigin(pspec), parent == "automations", strings.HasSuffix(parent, "_accounts"):
				require.Equalf(t, parent, spec.Remap[from], "%s.%s references %s: remap it", name, from, parent)
			case !shipped(pspec.Class):
				t.Errorf("%s.%s references %s (%s), which never ships: deny it and Fill NULL", name, from, parent, pspec.Class)
			}
			if pspec.Where != "" && spec.Where == "" {
				require.Containsf(t, spec.Remap, from,
					"%s.%s references %s, whose Where keeps rows back: filter %s too, or remap the column", name, from, parent, name)
			}
		}
	}
	for key, to := range noFKRefs {
		table, col, _ := strings.Cut(key, ".")
		spec, _ := Spec(table)
		require.Equalf(t, to, spec.Remap[col], "%s: remap it through %s", key, to)
	}
}

// namespacedSlackIDs are the shipped columns holding a Slack id namespaced
// by the local account (migration 00048 and the columns derived from them).
var namespacedSlackIDs = []string{
	"messages.channel_id", "messages.user_id", "reactions.channel_id", "reactions.user_id",
	"files.message_channel_id", "sync_state.channel_id", "channel_settings.channel_id", "digests.channel_id",
	"digest_participants.user_id", "user_analyses.user_id", "people_cards.user_id", "people_card_exclusions.user_id",
	"channels.id", "channels.dm_user_id", "users.id",
	"tracks.assignee_user_id", "tracks.ball_on", "tracks.owner_user_id", "tracks.requester_user_id",
	"track_states.ball_on", "track_states.owner_user_id", "track_states.requester_user_id", "targets.ball_on",
	"pipeline_steps.channel_id",
	"user_profile.slack_user_id", "user_profile.manager", "briefings.user_id", "day_plans.user_id",
	"calendar_attendee_map.slack_user_id", "jira_user_map.slack_user_id", "linear_user_map.slack_user_id",
	"jira_issues.assignee_slack_id", "jira_issues.reporter_slack_id",
	"linear_issues.assignee_slack_id", "linear_issues.creator_slack_id",
	"user_interactions.user_a", "user_interactions.user_b", "media_items.slack_channel_id",
}

// namespacedEmbedded are the shipped columns holding such ids inside JSON or
// a prefixed key (migration 00054, inbox_learned_rules.scope_key).
var namespacedEmbedded = []string{
	"tracks.channel_ids", "tracks.participants", "track_states.participants",
	"user_profile.reports", "user_profile.peers", "user_profile.starred_channels", "user_profile.starred_people",
	"inbox_items.waiting_user_ids", "user_interactions.shared_channel_ids", "inbox_learned_rules.scope_key",
	"inbox_items.mentions", "inbox_items.unlisted_messages",
	"reminders.message_ref", "briefings.team_pulse", "briefings.coaching", "briefings.attention",
}

// namespacedByRule are the shipped columns holding Slack (or other account)
// ids only for some rows, declared through AccountRef.Rules.
var namespacedByRule = map[string]string{
	"inbox_items.channel_id":     "@inbox_source_key",
	"inbox_items.sender_user_id": "@inbox_source_key",
	"agent_actions.context_id":   "@agent_action_context",
	"agent_actions.args_json":    "@agent_action_args",
	"inbox_rules.senders":        "@inbox_rule_ids",
	"inbox_rules.channels":       "@inbox_rule_ids",
}

// TestAOHNamespacedSlackIDsDeclared: a Slack id carries the local account
// number, so apply must rewrite it; every column that holds one says so.
// Besides the fixed lists, a column whose schema.sql comment calls it
// namespaced is checked too, so a new one is caught.
func TestAOHNamespacedSlackIDsDeclared(t *testing.T) {
	s := loadSchema(t)
	has := func(key string, embedded bool) bool {
		table, col, _ := strings.Cut(key, ".")
		spec, _ := Spec(table)
		if spec.Account == nil {
			return false
		}
		if embedded {
			return slices.ContainsFunc(spec.Account.NamespacedEmbedded, func(e string) bool {
				c, _, _ := strings.Cut(e, ":")
				return c == col
			})
		}
		return slices.Contains(spec.Account.NamespacedColumns, col) || spec.Account.Rules[col] != ""
	}
	for _, key := range namespacedSlackIDs {
		table, col, _ := strings.Cut(key, ".")
		require.Containsf(t, s.cols[table], col, "%s: no such column", key)
		require.Truef(t, has(key, false), "%s holds a namespaced Slack id: list it in NamespacedColumns", key)
	}
	for _, key := range namespacedEmbedded {
		table, col, _ := strings.Cut(key, ".")
		require.Containsf(t, s.cols[table], col, "%s: no such column", key)
		require.Truef(t, has(key, true), "%s embeds namespaced Slack ids: list it in NamespacedEmbedded", key)
	}

	for key, rule := range namespacedByRule {
		table, col, _ := strings.Cut(key, ".")
		spec, _ := Spec(table)
		require.NotNilf(t, spec.Account, "%s: no AccountRef", key)
		require.Equalf(t, rule, spec.Account.Rules[col], "%s holds account ids for some rows: declare its rule", key)
	}

	createRE := regexp.MustCompile(`(?i)^\s*CREATE (?:VIRTUAL )?TABLE (?:IF NOT EXISTS )?(\w+)`)
	colRE := regexp.MustCompile(`^\s+(\w+)\s+[A-Z]+\b.*--.*namespaced`)
	tableRE := regexp.MustCompile(`--\s*(\w+) is namespaced`)
	table, found := "", 0
	for _, line := range strings.Split(db.Schema, "\n") {
		if m := createRE.FindStringSubmatch(line); m != nil {
			table = m[1]
		}
		var col string
		if m := colRE.FindStringSubmatch(line); m != nil {
			col = m[1]
		} else if m := tableRE.FindStringSubmatch(line); m != nil {
			col = m[1]
		}
		spec, _ := Spec(table)
		if col == "" || !shipped(spec.Class) || slices.Contains(spec.Denied, col) {
			continue
		}
		found++
		require.Truef(t, has(table+"."+col, false), "schema.sql calls %s.%s namespaced: list it in NamespacedColumns", table, col)
	}
	require.Greater(t, found, 10, "the schema comment sweep matched too few columns")
}

// TestAOH03_RowFiltersKeepPrivateRowsBack inserts one row of each private
// kind and one public row per filtered table, then checks each row against
// its table's Where: only the public rows ship.
func TestAOH03_RowFiltersKeepPrivateRowsBack(t *testing.T) {
	s := loadSchema(t)
	ctx := context.Background()
	conn, err := db.OpenTestDB(t).Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`) // parents outside the filters (projects, chat) are not seeded
	require.NoError(t, err)

	type row struct {
		table  string
		public bool
		vals   map[string]any
	}
	const pa, wa, pr, wr, po, wo, pt, wt = 9001, 9002, 9101, 9102, 9201, 9202, 9301, 9302
	rows := []row{
		{"automations", true, map[string]any{"id": pa, "scope": "personal", "slug": "aoh-p"}},
		{"automations", false, map[string]any{"id": wa, "scope": "workbench", "slug": "aoh-w", "project_id": 1}},
		{"automation_runs", true, map[string]any{"id": pr, "automation_id": pa, "trigger": "manual"}},
		{"automation_runs", false, map[string]any{"id": wr, "automation_id": wa, "trigger": "manual"}},
		{"automation_outputs", true, map[string]any{"id": po, "automation_id": pa, "run_id": pr, "kind": "inbox"}},
		{"automation_outputs", false, map[string]any{"id": wo, "automation_id": wa, "run_id": wr, "kind": "inbox"}},
		{"automation_state", true, map[string]any{"automation_id": pa}},
		{"automation_state", false, map[string]any{"automation_id": wa}},
		{"automation_tool_grants", true, map[string]any{"automation_id": pa, "grant_hash": "p"}},
		{"automation_tool_grants", false, map[string]any{"automation_id": wa, "grant_hash": "w"}},
		{"automation_run_steps", true, map[string]any{"run_id": pr, "seq": 1, "kind": "llm", "status": "ok"}},
		{"automation_run_steps", false, map[string]any{"run_id": wr, "seq": 1, "kind": "llm", "status": "ok"}},
		{"automation_run_replay", true, map[string]any{"run_id": pr, "seq": 1}},
		{"automation_run_replay", false, map[string]any{"run_id": wr, "seq": 1}},
		{"inbox_folder_routes", true, map[string]any{"automation_id": pa, "folder_id": 1}},
		{"inbox_folder_routes", false, map[string]any{"automation_id": wa, "folder_id": 1}},
		{"targets", true, map[string]any{"id": pt, "project_id": nil}},
		{"targets", false, map[string]any{"id": wt, "project_id": 1}},
		{"target_status_history", true, map[string]any{"target_id": pt, "actor": "owner"}},
		{"target_status_history", false, map[string]any{"target_id": wt, "actor": "owner"}},
		{"target_links", true, map[string]any{"source_target_id": pt, "target_target_id": nil, "external_ref": "x", "relation": "related"}},
		{"target_links", false, map[string]any{"source_target_id": pt, "target_target_id": wt, "relation": "related"}},
		{"target_links", false, map[string]any{"source_target_id": wt, "target_target_id": pt, "relation": "related"}},
		{"media_items", true, map[string]any{"kind": "image", "parent_kind": "slack", "parent_key": "s", "slack_channel_id": "1:C1", "slack_ts": "1.0"}},
		{"media_items", true, map[string]any{"kind": "image", "parent_kind": "gmail", "parent_key": "g", "gmail_account_id": 1, "gmail_message_id": "m"}},
		{"media_items", true, map[string]any{"kind": "image", "parent_kind": "imap", "parent_key": "i", "imap_account_id": 1, "imap_uidvalidity": 1, "imap_uid": 1}},
		{"media_items", false, map[string]any{"kind": "image", "parent_kind": "chat", "parent_key": "c", "chat_attachment_id": 1}},
		{"media_items", false, map[string]any{"kind": "image", "parent_kind": "target", "parent_key": "t", "target_image_id": 1}},
		{"media_items", false, map[string]any{"kind": "image", "parent_kind": "confluence", "parent_key": "e", "ext_source_id": 1, "ext_id": "e"}},
		{"idea_mentions", true, map[string]any{"idea_id": 1, "source": "slack"}},
		{"idea_mentions", false, map[string]any{"idea_id": 1, "source": "chat"}},
		{"agent_actions", true, map[string]any{"tool": "a", "conversation_id": 0, "surface": "inbox", "context_type": "inbox_item", "context_id": "5"}},
		{"agent_actions", true, map[string]any{"tool": "b", "surface": "automation", "context_type": "automation_run", "context_id": "9101"}},
		{"agent_actions", true, map[string]any{"tool": "c", "surface": "inbox", "context_type": "automation_output", "context_id": "9201:0:h"}},
		{"agent_actions", false, map[string]any{"tool": "d", "conversation_id": 7, "surface": "main"}},
		{"agent_actions", false, map[string]any{"tool": "e", "surface": "project", "context_type": "project", "context_id": "1"}},
		{"agent_actions", false, map[string]any{"tool": "f", "surface": "automation", "context_type": "automation_run", "context_id": "9102"}},
		{"agent_actions", false, map[string]any{"tool": "g", "surface": "inbox", "context_type": "automation_output", "context_id": "9202:0:h"}},
		{"llm_calls", true, map[string]any{"call_id": "p1", "surface": "watchtower", "automation_id": nil}},
		{"llm_calls", true, map[string]any{"call_id": "p2", "surface": "watchtower", "automation_id": pa}},
		{"llm_calls", false, map[string]any{"call_id": "w1", "surface": "watchtower", "automation_id": wa}},
		{"llm_calls", false, map[string]any{"call_id": "w2", "surface": "chat"}},
		{"llm_calls", false, map[string]any{"call_id": "w3", "surface": "workbench"}},
		{"llm_calls", false, map[string]any{"call_id": "w4", "surface": "watchtower", "purpose": "chat.title"}},
		{"llm_calls", true, map[string]any{"call_id": "p3", "surface": "watchtower", "purpose": "digest.channel"}},
		{"llm_calls", false, map[string]any{"call_id": "w5", "surface": "watchtower", "purpose": "watchman.decide"}},
		{"llm_calls", false, map[string]any{"call_id": "w6", "surface": "watchtower", "purpose": "watchman.profile"}},
		{"llm_calls", false, map[string]any{"call_id": "w7", "surface": "watchtower", "purpose": "watchman.judge"}},
		{"meeting_transcripts", false, map[string]any{"id": 9401, "event_id": "ev-priv", "private": 1}},
		{"meeting_transcripts", false, map[string]any{"id": 9402, "event_id": "ev-pub", "private": 0}},
		{"meeting_recaps", true, map[string]any{"transcript_id": 9402}},
		{"meeting_recaps", true, map[string]any{"transcript_id": nil, "event_id": "ev-none"}},
		{"meeting_recaps", false, map[string]any{"transcript_id": 9401}},
		{"meeting_notes", true, map[string]any{"event_id": "ev-pub", "type": "note"}},
		{"meeting_notes", false, map[string]any{"event_id": "ev-priv", "type": "note"}},
	}
	n := 0
	ident := func(r row) (string, []any) {
		var where []string
		var args []any
		for _, c := range slices.Sorted(maps.Keys(r.vals)) {
			if r.vals[c] == nil {
				where = append(where, c+" IS NULL")
				continue
			}
			where = append(where, c+" = ?")
			args = append(args, r.vals[c])
		}
		return strings.Join(where, " AND "), args
	}
	for i, r := range rows {
		vals := maps.Clone(r.vals)
		for c, info := range s.info[r.table] {
			if _, set := vals[c]; set || !info.notNull || info.hasDefault || info.generated {
				continue
			}
			if strings.Contains(strings.ToUpper(info.typ), "INT") {
				vals[c] = 1
			} else {
				n++
				vals[c] = fmt.Sprintf("v%d", n)
			}
		}
		cols := slices.Sorted(maps.Keys(vals))
		args := make([]any, len(cols))
		for j, c := range cols {
			args[j] = vals[c]
		}
		insert := `INSERT INTO ` + r.table + ` (` + strings.Join(cols, ", ") + `) VALUES (?` + strings.Repeat(", ?", len(cols)-1) + `)` //nolint:gosec // G202: names come from the fixed rows above and the schema
		_, err := conn.ExecContext(ctx, insert, args...)
		require.NoErrorf(t, err, "row %d (%s)", i, r.table)
	}
	checked := map[string]bool{}
	for i, r := range rows {
		spec, _ := Spec(r.table)
		if !shipped(spec.Class) {
			continue // a parent that never ships (meeting_transcripts)
		}
		require.NotEmptyf(t, spec.Where, "%s has private rows but no Where", r.table)
		id, args := ident(r)
		var got int
		err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+r.table+` WHERE (`+spec.Where+`) AND `+id, args...).Scan(&got)
		require.NoErrorf(t, err, "row %d (%s)", i, r.table)
		want := 0
		if r.public {
			want = 1
		}
		require.Equalf(t, want, got, "row %d of %s (public=%v): its Where %s", i, r.table, r.public, map[bool]string{true: "drops it", false: "ships it"}[r.public])
		checked[r.table] = true
	}
	require.Len(t, checked, 17, "every filtered table is exercised")
}

// TestAOHAutomationNaturalKey: automations match by builtin_id, else
// (scope, slug) (spec P16). Each host seeds its built-ins itself, so a
// built-in is the same recipe on both hosts by builtin_id; matched by slug
// it could meet an owner recipe of that slug made on the other host.
func TestAOHAutomationNaturalKey(t *testing.T) {
	spec, ok := Spec("automations")
	require.True(t, ok)
	require.Equal(t, []string{"@automation_key"}, spec.NaturalKey)
	for _, c := range []string{"builtin_id", "scope", "slug"} {
		require.Contains(t, spec.Columns, c)
	}
}

// TestAOHBriefingScrubsWorkbenchContent: a briefing mixes workbench activity
// and every recipe's notes into attention and what_happened; both are
// scrubbed before a briefing ships (the transform is Task 13's).
func TestAOHBriefingScrubsWorkbenchContent(t *testing.T) {
	spec, ok := Spec("briefings")
	require.True(t, ok)
	require.Len(t, spec.Scrub, 2)
	require.Equal(t, "@drop_workbench_automation_notes", spec.Scrub["what_happened"])
	rule, args, ok := strings.Cut(spec.Scrub["attention"], ":")
	require.True(t, ok, "the attention scrub names the source types it drops")
	require.Equal(t, "@drop_attention_sources", rule)
	require.ElementsMatch(t, []string{"project", "automation"}, strings.Split(args, ","))
}

// TestAOHBriefingPersonIDsNamespaced: briefing validation resolves the person
// ids of team_pulse, coaching and people attention entries to namespaced
// Slack ids (resolvePerson); a wrong JSON key would leave them untranslated.
func TestAOHBriefingPersonIDsNamespaced(t *testing.T) {
	spec, ok := Spec("briefings")
	require.True(t, ok)
	require.NotNil(t, spec.Account)
	require.ElementsMatch(t, []string{
		"team_pulse:$[*].user_id",
		"coaching:$[*].related_user_id",
		"attention:$[?(@.source_type=='people')].source_id",
	}, spec.Account.NamespacedEmbedded)
}

// TestAOHAutomationAsksStayWithTheirRecipe (Task 21, owner decision ask
// #2468): an automation's ask and its answer follow the recipe that asked.
// Only a workbench recipe may declare ask:owner (D7: TestAsk_PersonalDenied
// in internal/automations), a workbench recipe runs only on the primary
// (AUTO-10 amendment), and its runs and steps are never journalled — so
// owner_asks stays Never and the journalled steps are the personal scope's
// only. A change that journals a workbench run, or lets a personal recipe
// ask, must revisit this.
func TestAOHAutomationAsksStayWithTheirRecipe(t *testing.T) {
	require.Equal(t, Never, Tables["owner_asks"].Class)
	for _, name := range []string{"automation_runs", "automation_run_steps"} {
		require.Contains(t, Tables[name].Where, "scope = 'personal'", "%s journals only the personal scope", name)
	}
}
