package config

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/automations"
	wtconfig "watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/features"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/logcanary"
	"watchtower/internal/prompts"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}

type ring struct{ k peer.WorkspaceKey }

func (r *ring) Key(e uint32) (peer.WorkspaceKey, bool) { return r.k, e == r.k.Epoch }
func (r *ring) Current() (peer.WorkspaceKey, bool)     { return r.k, true }

// host is one side of the link: its database, config.yaml and recipes.
type host struct {
	d   *sql.DB
	env Env
	hub string
}

func newHost(t *testing.T) host {
	t.Helper()
	ws := t.TempDir()
	d := db.OpenTestDB(t).DB
	return host{d: d, env: Env{DB: d, ConfigPath: filepath.Join(ws, "config.yaml"), WorkspaceDir: ws}, hub: t.TempDir()}
}

// world is a relay with one peer zone, the primary publishing into it and
// the AOH applying from it.
type world struct {
	f        *memfake.Fake
	zone     string
	keys     *ring
	mac, aoh host
	pub      *Publisher
	app      *Applier
	mu       sync.Mutex
	logs     []string
	removed  []string // "source:id" the AOH's RemoveAccount got
	saved    *counting
	clock    time.Time // the applier's clock (Applier.Now)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	w := &world{keys: &ring{peer.NewWorkspaceKey()}, zone: transport.PeerZone("link-1")}
	w.f = memfake.New(transport.KindRelay, func() time.Time { return now })
	require.NoError(t, w.f.CreatePeerZone(t.Context(), w.zone))
	w.mac, w.aoh = newHost(t), newHost(t)
	w.saved = &counting{Transport: w.f}
	logf := func(f string, a ...any) { w.mu.Lock(); w.logs = append(w.logs, fmt.Sprintf(f, a...)); w.mu.Unlock() }
	w.pub = &Publisher{Env: w.mac.env, Zone: w.zone, Keys: w.keys, AccountKeys: accounts.Keys{WorkspaceKey: w.keys.k}, Logf: logf}
	w.clock = now
	w.app = &Applier{Env: w.aoh.env, HubDir: w.aoh.hub, Zone: w.zone, Keys: w.keys, Mapper: accounts.Mapper{}, Logf: logf,
		Now: func() time.Time { return w.clock },
		RemoveAccount: func(ctx context.Context, source string, id int64) error {
			w.removed = append(w.removed, fmt.Sprintf("%s:%d", source, id))
			_, err := w.aoh.d.ExecContext(ctx, `UPDATE slack_accounts SET status = 'removed' WHERE id = ?`, id)
			return err
		}}
	return w
}

// sync publishes from the primary and applies on the AOH.
func (w *world) sync(t *testing.T) {
	t.Helper()
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.NoError(t, w.app.Tick(t.Context(), w.f))
}

// saves counts the records the primary saved.
func (w *world) saves(*testing.T) int { return w.saved.n }

// lastRecordBytes is the size of the last record the primary saved.
func (w *world) lastRecordBytes(*testing.T) int { return w.saved.last }

// counting is the primary's transport, counting its saves.
type counting struct {
	transport.Transport
	n    int
	last int // the last saved envelope's size
}

func (c *counting) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	c.n += len(items)
	for _, it := range items {
		c.last = len(it.Record.Envelope())
	}
	return c.Transport.Save(ctx, items)
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.ExecContext(t.Context(), q, args...)
	require.NoError(t, err, q)
}

func one[T any](t *testing.T, d *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	require.NoError(t, d.QueryRowContext(t.Context(), q, args...).Scan(&v), q)
	return v
}

// slackSignIn adds a verified Slack account id for team T1, user UA.
func slackSignIn(t *testing.T, d *sql.DB, id int64) {
	t.Helper()
	exec(t, d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (?, 'T1', ?)`, id, fmt.Sprintf("%d:UA", id))
	require.NoError(t, accounts.Verify(t.Context(), d, "slack", id, "T1:UA"))
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func automation(t *testing.T, d *sql.DB, ws, slug, builtin string) int64 {
	t.Helper()
	origin := "owner"
	var b any
	if builtin != "" {
		origin, b = "builtin", builtin
	}
	res, err := d.ExecContext(t.Context(), `INSERT INTO automations (slug, scope, path, origin, builtin_id) VALUES (?, 'personal', ?, ?, ?)`,
		slug, filepath.Join(ws, "automations", slug+".md"), origin, b)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// seedPrimary fills every Config-class table on the primary, the settings
// keys and the recipes; Slack account 1 is the AOH's account 2.
func seedPrimary(t *testing.T, w *world) {
	t.Helper()
	m := w.mac
	slackSignIn(t, m.d, 1)
	writeFile(t, m.env.ConfigPath, "active_workspace: acme\n# the owner's note\nai:\n  provider: codex\n  workers: 3\ninbox:\n  enabled: false\n")
	writeFile(t, filepath.Join(m.env.WorkspaceDir, "automations", "daily.md"), "---\nname: daily\n---\nbody\n")
	writeFile(t, filepath.Join(m.env.WorkspaceDir, "automations", ".builtin", "triage.md"), "owner copy\n")
	exec(t, m.d, `INSERT INTO prompts (id, template, version, customized) VALUES (?, 'my channel prompt', 4, 1)`, prompts.DigestChannel)
	exec(t, m.d, `INSERT INTO prompts (id, template, version, customized) VALUES (?, ?, 2, 0)`, prompts.DigestDaily, prompts.DefaultFor(prompts.DigestDaily))
	exec(t, m.d, `INSERT INTO prompt_additions (id, prompt_id, text, created_at) VALUES (5, ?, 'be brief', '2026-12-01T00:00:00Z')`, prompts.DigestChannel)
	exec(t, m.d, `INSERT INTO owner_instructions (scope, body, updated_at) VALUES ('chat', 'answer in English', '2026-12-01T00:00:00Z')`)
	exec(t, m.d, `INSERT INTO watch_list (entity_type, entity_id, entity_name, priority) VALUES ('channel', 'C1', 'general', 'high')`)
	exec(t, m.d, `INSERT INTO watch_list (entity_type, entity_id, entity_name, priority) VALUES ('channel', '1:C2', 'random', 'low')`)
	exec(t, m.d, `INSERT INTO people_card_exclusions (user_id) VALUES ('1:UD')`)
	exec(t, m.d, `INSERT INTO user_profile (id, slack_user_id, role, manager, reports) VALUES (1, '1:UA', 'lead', '1:UB', '["1:UC"]')`)
	exec(t, m.d, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title, position) VALUES (10, 'owner', 1, 'work', 'Work', 0)`)
	exec(t, m.d, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title, position) VALUES (11, 'owner', 10, 'deep', 'Deep', 0)`)
	daily := automation(t, m.d, m.env.WorkspaceDir, "daily", "")
	exec(t, m.d, `INSERT INTO inbox_folder_routes (automation_id, folder_id) VALUES (?, 11)`, daily)
	exec(t, m.d, `UPDATE inbox_folder_state SET revision = 7 WHERE id = 1`)
	exec(t, m.d, `INSERT INTO inbox_rules (rule_key, action, senders, channels, projects, kinds, label, origin, position, created_at)
		VALUES ('r1', 'top', '["1:UB","lead@example.com"]', '["1:C2"]', '["jira:DEMO"]', '["dm"]', 'My lead first', 'words', 0, '2026-12-01T00:00:00Z')`)
	exec(t, m.d, `UPDATE inbox_setup SET state = 'rules', words = 'my lead first', revision = 3, fresh_start = 'done',
		fresh_start_at = 1767607200, updated_at = '2026-12-01T00:00:00Z' WHERE id = 1`)
	exec(t, m.d, `INSERT INTO notification_routes (kind_id, mac, phone, updated_at) VALUES ('agent.ask', 1, 0, '2026-12-01T00:00:00Z')`)
	exec(t, m.d, `INSERT INTO notification_settings (id, paused_phone, quiet_enabled, phone_mode, reminder_minutes, updated_at, quiet_tz) VALUES (1, 1, 1, 'always', 10, '2026-12-01T00:00:00Z', 'Europe/Kyiv')`)
}

// The record carries every Config-class table, the settings keys and the
// recipes, and the AOH applies them with its own account ids.
func TestAOHConfigRecordCarriesEveryConfigTable(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	slackSignIn(t, a.d, 1)
	exec(t, a.d, `UPDATE slack_accounts SET id = 2, current_user_id = '2:UA' WHERE id = 1`)
	exec(t, a.d, `UPDATE handback_account_map SET account_id = 2`)
	writeFile(t, a.env.ConfigPath, "active_workspace: acme\nai:\n  ollama_url: http://localhost:1\n")
	daily := automation(t, a.d, a.env.WorkspaceDir, "daily", "")

	w.sync(t)

	for _, table := range configTables() {
		require.NotZero(t, one[int](t, a.d, `SELECT COUNT(*) FROM `+table), "table %s arrived empty", table)
	}
	require.Equal(t, "my channel prompt", one[string](t, a.d, `SELECT template FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, 1, one[int](t, a.d, `SELECT customized FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM prompt_history WHERE prompt_id = ?`, prompts.DigestChannel))
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM prompts WHERE id = ?`, prompts.DigestDaily), "an uncustomised prompt is not shipped")
	require.Equal(t, "be brief", one[string](t, a.d, `SELECT text FROM prompt_additions WHERE id = 5`))
	require.Equal(t, "answer in English", one[string](t, a.d, `SELECT body FROM owner_instructions WHERE scope = 'chat'`))
	require.Equal(t, "general", one[string](t, a.d, `SELECT entity_name FROM watch_list WHERE entity_id = 'C1'`))
	require.Equal(t, "random", one[string](t, a.d, `SELECT entity_name FROM watch_list WHERE entity_id = '2:C2'`), "a namespaced watch id maps to this host's account")
	require.Equal(t, "2:UD", one[string](t, a.d, `SELECT user_id FROM people_card_exclusions`))
	require.Equal(t, "2:UA", one[string](t, a.d, `SELECT slack_user_id FROM user_profile WHERE id = 1`))
	require.Equal(t, "2:UB", one[string](t, a.d, `SELECT manager FROM user_profile WHERE id = 1`))
	require.JSONEq(t, `["2:UC"]`, one[string](t, a.d, `SELECT reports FROM user_profile WHERE id = 1`))
	require.Equal(t, int64(10), one[int64](t, a.d, `SELECT parent_id FROM inbox_folders WHERE slug = 'deep'`))
	require.Equal(t, int64(11), one[int64](t, a.d, `SELECT folder_id FROM inbox_folder_routes WHERE automation_id = ?`, daily))
	require.Equal(t, int64(7), one[int64](t, a.d, `SELECT revision FROM inbox_folder_state`))
	require.JSONEq(t, `["2:UB","lead@example.com"]`, one[string](t, a.d, `SELECT senders FROM inbox_rules WHERE rule_key = 'r1'`), "a rule's senders map to this host's account; a mail address passes")
	require.JSONEq(t, `["2:C2"]`, one[string](t, a.d, `SELECT channels FROM inbox_rules WHERE rule_key = 'r1'`))
	require.Equal(t, `["jira:DEMO"]|["dm"]|top|My lead first|words`, one[string](t, a.d, `SELECT projects || '|' || kinds || '|' || action || '|' || label || '|' || origin FROM inbox_rules WHERE rule_key = 'r1'`))
	require.Equal(t, "rules|my lead first|3|done|1767607200", one[string](t, a.d, `SELECT state || '|' || words || '|' || revision || '|' || fresh_start || '|' || fresh_start_at FROM inbox_setup WHERE id = 1`),
		"the AOH learns the setup and the moment of the fresh start from the Mac")
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_setup`))
	require.Equal(t, 0, one[int](t, a.d, `SELECT phone FROM notification_routes WHERE kind_id = 'agent.ask'`))
	require.Equal(t, "always", one[string](t, a.d, `SELECT phone_mode FROM notification_settings WHERE id = 1`))
	require.Equal(t, 10, one[int](t, a.d, `SELECT reminder_minutes FROM notification_settings WHERE id = 1`))
	require.Equal(t, "Europe/Kyiv", one[string](t, a.d, `SELECT quiet_tz FROM notification_settings WHERE id = 1`), "the AOH reads quiet hours in the Mac's zone")

	keys, err := wtconfig.ReadKeys(a.env.ConfigPath, []string{"ai.provider", "ai.workers", "inbox.enabled", "ai.ollama_url", "active_workspace"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ai.provider": "codex", "ai.workers": "3", "inbox.enabled": "false", "ai.ollama_url": "http://localhost:1", "active_workspace": "acme"}, keys)

	b, err := os.ReadFile(filepath.Join(a.env.WorkspaceDir, "automations", "daily.md"))
	require.NoError(t, err)
	require.Equal(t, "---\nname: daily\n---\nbody\n", string(b))
	fi, err := os.Stat(filepath.Join(a.env.WorkspaceDir, "automations", ".builtin", "triage.md"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	fi, err = os.Stat(filepath.Join(a.env.WorkspaceDir, "automations", "daily.md"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), fi.Mode().Perm())
}

// No credential reaches the record: tokens in config.yaml's workspaces,
// token files in the workspace folder, the background-AI answer.
func TestAOHConfigRecordHasNoCredentials(t *testing.T) {
	sink := logcanary.Capture(t)
	w := newWorld(t)
	m := w.mac
	writeFile(t, m.env.ConfigPath, "active_workspace: acme\nworkspaces:\n  acme:\n    slack_token: "+logcanary.Text("slack-token")+
		"\nai:\n  provider: claude\n  ollama_url: "+logcanary.Text("ollama")+"\n  claude_ai:\n    token: "+logcanary.Text("claude-ai")+"\n")
	writeFile(t, filepath.Join(m.env.WorkspaceDir, "google_token_1.json"), logcanary.Text("google-token"))
	writeFile(t, filepath.Join(m.env.WorkspaceDir, "automations", "notes.txt"), logcanary.Text("not-a-recipe"))
	writeFile(t, filepath.Join(m.env.WorkspaceDir, "automations", "sub", "x.md"), logcanary.Text("nested"))
	require.NoError(t, os.Symlink(filepath.Join(m.env.WorkspaceDir, "google_token_1.json"), filepath.Join(m.env.WorkspaceDir, "automations", "link.md")))

	rec, err := Build(t.Context(), m.env, w.pub.AccountKeys)
	require.NoError(t, err)
	plain, _, err := encode(rec)
	require.NoError(t, err)
	got, _, err := decode(plain)
	require.NoError(t, err)
	require.NotContains(t, fmt.Sprintf("%v", got), logcanary.Marker)
	require.Equal(t, map[string]string{"ai.provider": "claude"}, got.Keys)
	require.Empty(t, got.Recipes)

	w.sync(t)
	require.NotContains(t, strings.Join(w.logs, "\n"), logcanary.Marker)
	sink.AssertClean(t)
}

// A failure mid-apply (one table's write) leaves every table as it was
// and the record not marked applied; the next tick applies it whole, and
// one more tick changes nothing.
func TestAOHConfigApplyIsAtomicAndRepeatable(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	exec(t, a.d, `CREATE TRIGGER boom BEFORE INSERT ON watch_list BEGIN SELECT RAISE(ABORT, 'crash'); END`)

	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f))
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM owner_instructions`), "the transaction rolled back")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM prompts WHERE customized = 1`))
	st, err := readState(a.hub)
	require.NoError(t, err)
	require.True(t, st.Partial, "the record is marked in progress, not applied")

	// The restart: a fresh applier, the trigger gone.
	exec(t, a.d, `DROP TRIGGER boom`)
	w.app = &Applier{Env: a.env, HubDir: a.hub, Zone: w.zone, Keys: w.keys, Mapper: accounts.Mapper{}}
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM owner_instructions`))

	history := one[int](t, a.d, `SELECT COUNT(*) FROM prompt_history`)
	revision := one[int](t, a.d, `SELECT revision FROM inbox_folder_state`)
	cfg, err := os.ReadFile(a.env.ConfigPath)
	require.NoError(t, err)
	// Applied again from scratch (the state lost): still no change.
	require.NoError(t, os.Remove(filepath.Join(a.hub, StateFile)))
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, history, one[int](t, a.d, `SELECT COUNT(*) FROM prompt_history`))
	require.Equal(t, revision, one[int](t, a.d, `SELECT revision FROM inbox_folder_state`))
	cfg2, err := os.ReadFile(a.env.ConfigPath)
	require.NoError(t, err)
	require.Equal(t, string(cfg), string(cfg2))
}

// The AOH's headless profile turns the non-core features off; a record
// that leaves them at their default turns them on again there.
func TestAOHConfigTurnsOnHeadlessFeatures(t *testing.T) {
	for _, f := range features.All() {
		if f.ConfigKey == "" {
			continue
		}
		covered := false
		for _, p := range RecordKeyPaths {
			if f.ConfigKey == p || strings.HasPrefix(f.ConfigKey, p+".") {
				covered = true
			}
		}
		require.True(t, covered, "feature key %s is not in RecordKeyPaths", f.ConfigKey)
	}

	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, "active_workspace: acme\n")
	var headless []string
	for _, f := range features.All() {
		if f.ConfigKey != "" && !f.Core {
			headless = append(headless, f.ConfigKey)
		}
	}
	require.NotEmpty(t, headless)
	tree := map[string]any{"active_workspace": "acme"}
	for _, k := range headless {
		parts := strings.Split(k, ".")
		m := tree
		for _, p := range parts[:len(parts)-1] {
			sub, ok := m[p].(map[string]any)
			if !ok {
				sub = map[string]any{}
				m[p] = sub
			}
			m = sub
		}
		m[parts[len(parts)-1]] = false
	}
	b, err := yaml.Marshal(tree)
	require.NoError(t, err)
	writeFile(t, w.aoh.env.ConfigPath, string(b))

	w.sync(t)
	got, err := wtconfig.ReadKeys(w.aoh.env.ConfigPath, headless)
	require.NoError(t, err)
	require.Empty(t, got, "the AOH keeps no feature switch the primary does not set")
}

// The AOH never saves the config record; the primary is its only writer.
func TestAOHNeverWritesConfigRecord(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	require.NoError(t, w.app.Tick(t.Context(), noSave{t, w.f}))
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	automation(t, w.aoh.d, w.aoh.env.WorkspaceDir, "daily", "")
	require.NoError(t, w.app.Tick(t.Context(), noSave{t, w.f}))
	require.Equal(t, 1, w.saves(t))
}

type noSave struct {
	t *testing.T
	transport.Transport
}

func (n noSave) Save(context.Context, []transport.SaveItem) ([]transport.Outcome, error) {
	n.t.Fatal("the AOH saved a record")
	return nil, nil
}

// The primary saves once per change: an unchanged record is not saved
// again, a changed one or a new key epoch is.
func TestAOHConfigPublishesOnChangeAndEpoch(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	for range 3 {
		require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	}
	require.Equal(t, 1, w.saves(t))
	exec(t, w.mac.d, `UPDATE owner_instructions SET body = 'changed'`)
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Equal(t, 2, w.saves(t))
	next := peer.NewWorkspaceKey()
	next.Epoch = w.keys.k.Epoch + 1
	w.keys.k = next
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Equal(t, 3, w.saves(t))
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, "changed", one[string](t, w.aoh.d, `SELECT body FROM owner_instructions`))
}

// A record past the cap is not saved and is logged once; the zone keeps
// the last one.
func TestAOHConfigOversizeRecordIsNotSaved(t *testing.T) {
	w := newWorld(t)
	// Recipes each under the indexer's cap, together past the record's.
	for i := range MaxPlainBytes/(automations.MaxRecipeBytes/2) + 1 {
		big := make([]byte, automations.MaxRecipeBytes/2-1)
		_, _ = rand.Read(big)
		writeFile(t, filepath.Join(w.mac.env.WorkspaceDir, "automations", fmt.Sprintf("big%d.md", i)), hex.EncodeToString(big))
	}
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Zero(t, w.saves(t))
	n := 0
	for _, l := range w.logs {
		if strings.Contains(l, "zone keeps the last record") {
			n++
		}
	}
	require.Equal(t, 1, n)
}

// Rows naming an account the AOH has not verified, and routes of a recipe
// it has not indexed, wait: the apply is partial and runs again each tick
// until they land, though the record did not change.
func TestAOHConfigPartialApplyCompletesLater(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	exec(t, a.d, `INSERT INTO people_card_exclusions (user_id) VALUES ('9:UZ')`)
	w.sync(t)
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM user_profile`))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM people_card_exclusions WHERE user_id = '9:UZ'`), "a partial table deletes nothing")
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM watch_list`), "tables with no account land")
	done, err := Applied(a.hub)
	require.NoError(t, err)
	require.True(t, done, "a partial apply that ran to its end counts for the seed's gate")

	slackSignIn(t, a.d, 3)
	daily := automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	// The same record is not tried again before PartialRetry...
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM user_profile`))
	// ...and is after it.
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, "3:UA", one[string](t, a.d, `SELECT slack_user_id FROM user_profile`))
	require.Equal(t, "3:UD", one[string](t, a.d, `SELECT user_id FROM people_card_exclusions`))
	require.Equal(t, int64(11), one[int64](t, a.d, `SELECT folder_id FROM inbox_folder_routes WHERE automation_id = ?`, daily))
	st, err := readState(a.hub)
	require.NoError(t, err)
	require.False(t, st.Partial)
}

// An account the owner removed on the primary is removed on the AOH; a
// purge on the primary (its map row gone) is not.
func TestAOHConfigAppliesOwnerRemoval(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	slackSignIn(t, w.aoh.d, 4)
	exec(t, w.mac.d, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
	w.sync(t)
	require.Equal(t, []string{"slack:4"}, w.removed)
	w.sync(t)
	require.Equal(t, []string{"slack:4"}, w.removed, "removed once")
	require.Zero(t, one[int](t, w.aoh.d, `SELECT COUNT(*) FROM user_profile`), "rows of a gone account are left out")
}

// A folder deleted on the primary is deleted on the AOH: its children and
// routes move to the nearest folder that stays, as the folder store does.
func TestAOHConfigFolderDeleteMovesChildrenAndRoutes(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	daily := automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	exec(t, a.d, `INSERT INTO automations (slug, scope, project_id, path) SELECT 'wb', 'workbench', id, '/tmp/wb.md' FROM projects LIMIT 1`)
	w.sync(t)

	// The owner deletes "work" on the primary, the store moves "deep" up.
	exec(t, w.mac.d, `UPDATE inbox_folders SET parent_id = 1, slug = 'deeper' WHERE id = 11`)
	exec(t, w.mac.d, `DELETE FROM inbox_folders WHERE id = 10`)
	exec(t, w.mac.d, `UPDATE inbox_folder_state SET revision = 8`)
	rev := one[int](t, a.d, `SELECT revision FROM inbox_folder_state`)
	// A card placed in the folder, with the AOH's journal on: the move is
	// the primary's to journal, never echoed from here.
	exec(t, a.d, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (4, ?, 'manual', 'succeeded')`, daily)
	exec(t, a.d, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, folder_id) VALUES (?, 4, 'inbox', 't', 'b', 10)`, daily)
	_, err := journal.InstallTriggers(t.Context(), a.d, journal.RoleAOH)
	require.NoError(t, err)
	logged := one[int](t, a.d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'automation_outputs'`)
	w.sync(t)
	require.Equal(t, int64(1), one[int64](t, a.d, `SELECT folder_id FROM automation_outputs`), "the card moved to the nearest folder that stays")
	require.Equal(t, logged, one[int](t, a.d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'automation_outputs'`), "no echo")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM handback_applying`), "the marker is cleared")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_folders WHERE id = 10`))
	require.Equal(t, int64(1), one[int64](t, a.d, `SELECT parent_id FROM inbox_folders WHERE id = 11`))
	require.Equal(t, "deeper", one[string](t, a.d, `SELECT slug FROM inbox_folders WHERE id = 11`))
	require.Equal(t, int64(11), one[int64](t, a.d, `SELECT folder_id FROM inbox_folder_routes WHERE automation_id = ?`, daily))
	require.Equal(t, max(rev+1, 8), one[int](t, a.d, `SELECT revision FROM inbox_folder_state`))
}

// A prompt the owner returned to its default on the primary goes back to
// the default here, with a history row; the version only rises.
func TestAOHConfigPromptResetToDefault(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	w.sync(t)
	a := w.aoh
	v := one[int](t, a.d, `SELECT version FROM prompts WHERE id = ?`, prompts.DigestChannel)
	exec(t, w.mac.d, `UPDATE prompts SET customized = 0, template = ? WHERE id = ?`, prompts.DefaultFor(prompts.DigestChannel), prompts.DigestChannel)
	w.sync(t)
	require.Equal(t, prompts.DefaultFor(prompts.DigestChannel), one[string](t, a.d, `SELECT template FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, 0, one[int](t, a.d, `SELECT customized FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, v+1, one[int](t, a.d, `SELECT version FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, 2, one[int](t, a.d, `SELECT COUNT(*) FROM prompt_history WHERE prompt_id = ?`, prompts.DigestChannel))
}

// Recipe files: a recipe gone on the primary goes here; a name leaving the
// recipe folder and a symlinked folder are refused.
func TestAOHConfigRecipes(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	writeFile(t, filepath.Join(a.env.WorkspaceDir, "automations", "stale.md"), "old")
	writeFile(t, filepath.Join(a.env.WorkspaceDir, "automations", "keep.txt"), "not a recipe")
	writeFile(t, filepath.Join(a.env.WorkspaceDir, "automations", ".draft.md"), "a name the primary never sends")
	w.sync(t)
	_, err0 := os.Stat(filepath.Join(a.env.WorkspaceDir, "automations", ".draft.md"))
	require.NoError(t, err0)
	_, err := os.Stat(filepath.Join(a.env.WorkspaceDir, "automations", "stale.md"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(a.env.WorkspaceDir, "automations", "keep.txt"))
	require.NoError(t, err)

	for _, name := range []string{"../x.md", ".builtin/../../x.md", "a/b.md", ".hidden.md", "x.txt", ".builtin/a/b.md"} {
		_, _, _, err := writeRecipes(t.TempDir(), map[string]string{name: "x"})
		require.Error(t, err, name)
	}
	ws := t.TempDir()
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(ws, "automations")))
	_, _, _, err = writeRecipes(ws, map[string]string{"a.md": "x"})
	require.Error(t, err)
}

// Unreadable state is no state: the record is applied again.
func TestAOHConfigCorruptStateReapplies(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	automation(t, w.aoh.d, w.aoh.env.WorkspaceDir, "daily", "")
	w.sync(t)
	writeFile(t, filepath.Join(w.aoh.hub, StateFile), "{")
	exec(t, w.aoh.d, `DELETE FROM watch_list`)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, 1, one[int](t, w.aoh.d, `SELECT COUNT(*) FROM watch_list`))
}

// An apply that changes config.yaml or a built-in's owner copy, or removes
// an account, asks for a restart (the daemon reads them only at start);
// one that changes nothing it reads at start does not.
func TestAOHConfigRestartsOnStartupSettings(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	var reasons []string
	w.app.Restart = func(r string) { reasons = append(reasons, r) }
	w.sync(t)
	require.Len(t, reasons, 1, "config.yaml and .builtin changed")

	exec(t, w.mac.d, `UPDATE owner_instructions SET body = 'changed'`)
	w.sync(t)
	require.Len(t, reasons, 1, "a table change needs no restart")

	writeFile(t, w.mac.env.ConfigPath, "active_workspace: acme\nai:\n  provider: claude\n")
	w.sync(t)
	require.Len(t, reasons, 2)
}

// A re-apply of the same record writes no row it already holds: the
// applier compares before it updates.
func TestAOHConfigReapplyWritesNoUnchangedRow(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	w.sync(t)
	exec(t, a.d, `CREATE TABLE upd (n INTEGER)`)
	exec(t, a.d, `CREATE TRIGGER upd_watch AFTER UPDATE ON watch_list BEGIN INSERT INTO upd VALUES (1); END`)
	exec(t, a.d, `CREATE TRIGGER upd_owner AFTER UPDATE ON owner_instructions BEGIN INSERT INTO upd VALUES (1); END`)
	require.NoError(t, os.Remove(filepath.Join(a.hub, StateFile)))
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM upd`))
}

// An apply that fails after config.yaml was written still restarts the
// daemon: the retry finds the file current and would not ask again. A
// failing apply backs off like a partial one, and a removal on its own
// asks for a restart too.
func TestAOHConfigRestartSurvivesFailedApply(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	slackSignIn(t, w.aoh.d, 4)
	exec(t, w.mac.d, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
	var reasons []string
	w.app.Restart = func(r string) { reasons = append(reasons, r) }
	remove := w.app.RemoveAccount
	tries := 0
	w.app.RemoveAccount = func(ctx context.Context, source string, id int64) error {
		tries++
		return errors.New("the token file is not writable")
	}

	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f))
	require.Len(t, reasons, 1, "config.yaml was written before the error")
	done, err := Applied(w.aoh.hub)
	require.NoError(t, err)
	require.False(t, done, "an apply that failed part-way does not open the seed's gate")
	keys, err := wtconfig.ReadKeys(w.aoh.env.ConfigPath, []string{"ai.provider"})
	require.NoError(t, err)
	require.Equal(t, "codex", keys["ai.provider"])

	require.NoError(t, w.app.Tick(t.Context(), w.f), "within PartialRetry the failed record waits")
	require.Equal(t, 1, tries)

	w.app.RemoveAccount = remove
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, []string{"slack:4"}, w.removed)
	require.Len(t, reasons, 2, "the removal asks for its own restart")
	done, err = Applied(w.aoh.hub)
	require.NoError(t, err)
	require.True(t, done)
}

// A built-in's owner copy over the indexer's cap is shipped still over
// it, so the AOH's indexer refuses it like the primary's: never read as a
// removal that would bring back the shipped recipe the owner stopped.
func TestAOHConfigOversizeOwnerCopyStaysOversize(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	w.sync(t)
	raw := make([]byte, automations.MaxRecipeBytes/2+5)
	_, _ = rand.Read(raw)
	big := hex.EncodeToString(raw) // does not compress below half
	_, err := automations.ParseRecipe("triage", []byte(big), automations.Scope{Kind: automations.ScopePersonal})
	require.Error(t, err, "the primary's indexer refuses it")
	writeFile(t, filepath.Join(w.mac.env.WorkspaceDir, "automations", ".builtin", "triage.md"), big)
	w.sync(t)
	require.Less(t, w.lastRecordBytes(t), 64*1024, "the stand-in costs the record almost nothing")
	got, err := os.ReadFile(filepath.Join(w.aoh.env.WorkspaceDir, "automations", ".builtin", "triage.md"))
	require.NoError(t, err)
	require.Len(t, got, automations.MaxRecipeBytes+1)
	_, err = automations.ParseRecipe("triage", got, automations.Scope{Kind: automations.ScopePersonal})
	require.Error(t, err, "the AOH's indexer refuses it, as the primary's does")
}

// No restart between the recipe files and config.yaml: a built-in's owner
// copy may be written or gone while the switch that goes with it is not.
// The restart waits for config.yaml, then fires once.
func TestAOHConfigNoRestartBeforeConfigWritten(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	var reasons []string
	w.app.Restart = func(r string) { reasons = append(reasons, r) }
	writeFile(t, w.aoh.env.ConfigPath, "loop: &l [*l]\n")

	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f))
	_, err := os.Stat(filepath.Join(w.aoh.env.WorkspaceDir, "automations", ".builtin", "triage.md"))
	require.NoError(t, err, "the owner copy is written before config.yaml")
	require.Empty(t, reasons)

	writeFile(t, w.aoh.env.ConfigPath, "active_workspace: acme\n")
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Len(t, reasons, 1)
}
