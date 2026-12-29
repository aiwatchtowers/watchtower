package config

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/prompts"
)

// A host updated after the Mac: its older build stored the hash of a record
// whose newer tables it did not know, so the hash alone says "applied".
// The build's own fingerprint of what it applies is stored too; without one,
// or with another, the same record is applied once more, and only once.
func TestAOHConfigAppliesAgainAfterTheHostLearnsATable(t *testing.T) {
	for name, older := range map[string]func(sum string) string{
		"a state file of a build that kept no fingerprint": func(sum string) string { return `{"sum":"` + sum + `"}` },
		"a state file of a build that applied other tables": func(sum string) string {
			return `{"sum":"` + sum + `","once":true,"applies":"an older build"}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			seedPrimary(t, w)
			a := w.aoh
			slackSignIn(t, a.d, 1)
			automation(t, a.d, a.env.WorkspaceDir, "daily", "")
			w.sync(t)
			st, err := readState(a.hub)
			require.NoError(t, err)
			require.NotEmpty(t, st.Applies, "the state names what this build applies")

			// What the older build left: the record's hash, and no rule.
			writeFile(t, filepath.Join(a.hub, StateFile), older(st.Sum))
			exec(t, a.d, `DELETE FROM inbox_rules`)
			exec(t, a.d, `UPDATE inbox_setup SET state = 'new', fresh_start = 'none', fresh_start_at = 0`)
			done, err := Applied(a.hub)
			require.NoError(t, err)
			require.True(t, done, "the older build's state still reads as applied")

			require.NoError(t, w.app.Tick(t.Context(), w.f))
			require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`), "the unchanged record is applied again")
			require.Equal(t, "rules|done", one[string](t, a.d, `SELECT state || '|' || fresh_start FROM inbox_setup`))
			after, err := readState(a.hub)
			require.NoError(t, err)
			require.Equal(t, appliedState{Sum: st.Sum, Once: true, Applies: st.Applies}, after)
			done, err = Applied(a.hub)
			require.NoError(t, err)
			require.True(t, done)

			// Exactly one extra apply: the next tick writes nothing.
			exec(t, a.d, `DELETE FROM inbox_rules`)
			require.NoError(t, w.app.Tick(t.Context(), w.f))
			require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`), "a record applied by this build is not applied again")
		})
	}
}

// A crash in the extra apply: the state keeps saying that an apply once ran
// to its end (the seed's gate), and the record is tried again.
func TestAOHConfigExtraApplyThatFailsIsRetried(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	slackSignIn(t, a.d, 1)
	automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	w.sync(t)
	st, err := readState(a.hub)
	require.NoError(t, err)
	writeFile(t, filepath.Join(a.hub, StateFile), `{"sum":"`+st.Sum+`"}`)
	exec(t, a.d, `DELETE FROM inbox_rules`)
	exec(t, a.d, `CREATE TRIGGER boom BEFORE INSERT ON inbox_rules BEGIN SELECT RAISE(ABORT, 'crash'); END`)

	require.Error(t, w.app.Tick(t.Context(), w.f))
	mid, err := readState(a.hub)
	require.NoError(t, err)
	require.True(t, mid.Partial, "not taken for applied")
	done, err := Applied(a.hub)
	require.NoError(t, err)
	require.True(t, done, "an apply did run to its end once on this host")

	exec(t, a.d, `DROP TRIGGER boom`)
	require.NoError(t, w.app.Tick(t.Context(), w.f), "within PartialRetry the failed record waits")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))
}

// Build writes a key for every Config table, an empty array when it has no
// rows: the applier tells "no rows" from "a table this record does not know".
func TestAOHConfigRecordNamesEveryTable(t *testing.T) {
	w := newWorld(t)
	rec, err := Build(t.Context(), w.mac.env, accounts.Keys{WorkspaceKey: w.keys.k})
	require.NoError(t, err)
	exec(t, w.mac.d, `DELETE FROM inbox_setup`)
	exec(t, w.mac.d, `DELETE FROM inbox_folder_state`)
	empty, err := Build(t.Context(), w.mac.env, accounts.Keys{WorkspaceKey: w.keys.k})
	require.NoError(t, err)
	for _, table := range configTables() {
		for _, r := range []Record{rec, empty} {
			rows, ok := r.Tables[table]
			require.True(t, ok, "%s has no key in the record", table)
			raw, err := json.Marshal(rows)
			require.NoError(t, err)
			require.NotEqual(t, "null", string(raw), "%s is written as null", table)
		}
	}
	raw, err := json.Marshal(empty.Tables["inbox_rules"])
	require.NoError(t, err)
	require.Equal(t, "[]", string(raw))
}

// A record from an older Mac has no key for a table this host knows. That is
// not "the primary has no rows": the table is left as it is. An empty array
// still deletes.
func TestAOHConfigRecordWithoutATableLeavesIt(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	a := w.aoh
	slackSignIn(t, a.d, 1)
	daily := automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	w.sync(t)

	rec, err := Build(t.Context(), w.mac.env, accounts.Keys{WorkspaceKey: w.keys.k})
	require.NoError(t, err)
	absent := []string{"inbox_setup", "inbox_rules", "prompts", "inbox_folder_routes", "owner_instructions", "notification_settings"}
	for _, table := range absent {
		delete(rec.Tables, table)
	}
	// The same after a round through the record's own encoding.
	plain, _, err := encode(rec)
	require.NoError(t, err)
	rec, _, err = decode(plain)
	require.NoError(t, err)
	res, err := w.app.Apply(t.Context(), rec)
	require.NoError(t, err)
	require.False(t, res.Partial)

	require.Equal(t, "rules|done|3", one[string](t, a.d, `SELECT state || '|' || fresh_start || '|' || revision FROM inbox_setup WHERE id = 1`), "the setup row is not deleted")
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))
	require.Equal(t, 1, one[int](t, a.d, `SELECT customized FROM prompts WHERE id = ?`, prompts.DigestChannel), "a customised prompt is not reset")
	require.Equal(t, "my channel prompt", one[string](t, a.d, `SELECT template FROM prompts WHERE id = ?`, prompts.DigestChannel))
	require.Equal(t, int64(11), one[int64](t, a.d, `SELECT folder_id FROM inbox_folder_routes WHERE automation_id = ?`, daily), "a route is not deleted")
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM owner_instructions`))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM notification_settings`))
	require.Equal(t, 2, one[int](t, a.d, `SELECT COUNT(*) FROM watch_list`), "a table the record names is mirrored as before")

	// A null stands for the same: nothing known about the table.
	rec.Tables["inbox_rules"] = nil
	_, err = w.app.Apply(t.Context(), rec)
	require.NoError(t, err)
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))

	// An empty array is the primary saying it has no rows.
	for _, table := range []string{"inbox_rules", "prompts", "inbox_folder_routes", "owner_instructions"} {
		rec.Tables[table] = []map[string]any{}
	}
	_, err = w.app.Apply(t.Context(), rec)
	require.NoError(t, err)
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM owner_instructions`))
	require.Zero(t, one[int](t, a.d, `SELECT customized FROM prompts WHERE id = ?`, prompts.DigestChannel), "a prompt the primary no longer customises goes back to its default")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_folder_routes WHERE automation_id = ?`, daily))
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_setup`), "its key is still absent")
}

// A rule the owner deleted stops on the host at once, also while another
// rule waits for an account not mapped there: inbox_rules' key names no
// account, so a key the record no longer holds is known to be gone. A rule
// that waits keeps the version the host has. A table whose key carries the
// account (people_card_exclusions) still deletes nothing while partial.
func TestAOHConfigDeletedRuleGoesWhilePartial(t *testing.T) {
	w := newWorld(t)
	seedPrimary(t, w)
	m, a := w.mac, w.aoh
	slackSignIn(t, a.d, 1)
	automation(t, a.d, a.env.WorkspaceDir, "daily", "")
	// A second workspace on the Mac that the host has not signed in to.
	exec(t, m.d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (2, 'T2', '2:UB')`)
	require.NoError(t, accounts.Verify(t.Context(), m.d, "slack", 2, "T2:UB"))
	exec(t, m.d, `INSERT INTO inbox_rules (rule_key, action, kinds, label, origin, position, created_at)
		VALUES ('r2', 'fold', '["reaction"]', 'Fold reactions', 'words', 1, '2026-12-01T00:00:00Z')`)
	exec(t, m.d, `INSERT INTO inbox_rules (rule_key, action, kinds, label, origin, position, created_at)
		VALUES ('r3', 'fold', '["email"]', 'Fold mail', 'words', 2, '2026-12-01T00:00:00Z')`)
	w.sync(t)
	require.Equal(t, 3, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules`))
	exec(t, a.d, `INSERT INTO people_card_exclusions (user_id) VALUES ('9:UZ')`)

	// The owner deletes r2, changes r1 and r3, and adds r4; r1 and r4 now
	// name the workspace the host does not have, and so does a new
	// exclusion, which makes that table wait too.
	exec(t, m.d, `INSERT INTO people_card_exclusions (user_id) VALUES ('2:UQ')`)
	exec(t, m.d, `DELETE FROM inbox_rules WHERE rule_key = 'r2'`)
	exec(t, m.d, `UPDATE inbox_rules SET senders = '["2:UX"]', label = 'Colleague A first' WHERE rule_key = 'r1'`)
	exec(t, m.d, `UPDATE inbox_rules SET label = 'Fold all mail' WHERE rule_key = 'r3'`)
	exec(t, m.d, `INSERT INTO inbox_rules (rule_key, action, senders, label, origin, position, created_at)
		VALUES ('r4', 'top', '["2:UY"]', 'Colleague B first', 'words', 3, '2026-12-01T00:00:00Z')`)
	w.sync(t)

	st, err := readState(a.hub)
	require.NoError(t, err)
	require.True(t, st.Partial, "r1 and r4 wait for the account")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules WHERE rule_key = 'r2'`), "the deleted rule is gone although the apply is partial")
	require.Equal(t, "My lead first", one[string](t, a.d, `SELECT label FROM inbox_rules WHERE rule_key = 'r1'`), "a rule that waits keeps its present version")
	require.JSONEq(t, `["1:UB","lead@example.com"]`, one[string](t, a.d, `SELECT senders FROM inbox_rules WHERE rule_key = 'r1'`))
	require.Equal(t, "Fold all mail", one[string](t, a.d, `SELECT label FROM inbox_rules WHERE rule_key = 'r3'`), "a rule that names no account lands")
	require.Zero(t, one[int](t, a.d, `SELECT COUNT(*) FROM inbox_rules WHERE rule_key = 'r4'`), "a new rule that waits is not there yet")
	require.Equal(t, 1, one[int](t, a.d, `SELECT COUNT(*) FROM people_card_exclusions WHERE user_id = '9:UZ'`), "a table keyed by the account deletes nothing while partial")

	// The host signs in to the second workspace: everything lands.
	exec(t, a.d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (5, 'T2', '5:UB')`)
	require.NoError(t, accounts.Verify(t.Context(), a.d, "slack", 5, "T2:UB"))
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	require.Equal(t, `r1 ["5:UX"] Colleague A first|r3 [] Fold all mail|r4 ["5:UY"] Colleague B first`,
		one[string](t, a.d, `SELECT group_concat(r, '|') FROM (SELECT rule_key || ' ' || senders || ' ' || label AS r FROM inbox_rules ORDER BY rule_key)`))
	require.Equal(t, "1:UD,5:UQ", one[string](t, a.d, `SELECT group_concat(user_id) FROM (SELECT user_id FROM people_card_exclusions ORDER BY user_id)`),
		"once nothing waits, the table keyed by the account is mirrored whole")
}

// The fingerprint depends on the specs alone, and on every part of them the
// apply reads: a table, a column, the key, the account declaration (a rule,
// a namespaced column, the source, ZeroIsNone) and the remaps.
func TestAOHConfigFingerprintCoversTheMapping(t *testing.T) {
	base := func() map[string]journal.TableSpec {
		return map[string]journal.TableSpec{
			"inbox_rules": {
				Class: journal.Config, NaturalKey: []string{"rule_key"},
				Account: &journal.AccountRef{Rules: map[string]string{"senders": "@inbox_rule_ids", "channels": "@inbox_rule_ids"}},
				Columns: []string{"rule_key", "senders", "channels"},
			},
			"inbox_folder_routes": {
				Class: journal.Config, NaturalKey: []string{"automation_id"},
				Columns: []string{"automation_id", "folder_id"},
				Remap:   map[string]string{"automation_id": "automations", "folder_id": "inbox_folders"},
				RemapIf: map[string][2]string{"folder_id": {"kind", "owner"}, "automation_id": {"scope", "personal"}},
			},
		}
	}
	want := fingerprintOf(base())
	for range 50 {
		require.Equal(t, want, fingerprintOf(base()), "the same specs always give the same fingerprint")
	}
	require.Equal(t, appliesFingerprint(), appliesFingerprint())

	changes := map[string]func(m map[string]journal.TableSpec){
		"a rule of another name": func(m map[string]journal.TableSpec) {
			m["inbox_rules"].Account.Rules["senders"] = "@inbox_source_key"
		},
		"a rule added":   func(m map[string]journal.TableSpec) { m["inbox_rules"].Account.Rules["rule_key"] = "@inbox_rule_ids" },
		"a rule dropped": func(m map[string]journal.TableSpec) { delete(m["inbox_rules"].Account.Rules, "channels") },
		"no account declaration": func(m map[string]journal.TableSpec) {
			s := m["inbox_rules"]
			s.Account = nil
			m["inbox_rules"] = s
		},
		"a namespaced column": func(m map[string]journal.TableSpec) {
			m["inbox_rules"].Account.NamespacedColumns = []string{"senders"}
		},
		"an embedded column": func(m map[string]journal.TableSpec) {
			m["inbox_rules"].Account.NamespacedEmbedded = []string{"senders"}
		},
		"an id column with its source": func(m map[string]journal.TableSpec) {
			m["inbox_rules"].Account.Source, m["inbox_rules"].Account.IDColumn = "slack", "rule_key"
		},
		"zero is none":    func(m map[string]journal.TableSpec) { m["inbox_rules"].Account.ZeroIsNone = true },
		"a remap changed": func(m map[string]journal.TableSpec) { m["inbox_folder_routes"].Remap["folder_id"] = "targets" },
		"a remap dropped": func(m map[string]journal.TableSpec) { delete(m["inbox_folder_routes"].Remap, "folder_id") },
		"a remap condition": func(m map[string]journal.TableSpec) {
			m["inbox_folder_routes"].RemapIf["folder_id"] = [2]string{"kind", "root"}
		},
		"a remap condition dropped": func(m map[string]journal.TableSpec) {
			delete(m["inbox_folder_routes"].RemapIf, "folder_id")
		},
		"a column added": func(m map[string]journal.TableSpec) {
			s := m["inbox_rules"]
			s.Columns = append(s.Columns, "label")
			m["inbox_rules"] = s
		},
		"another key": func(m map[string]journal.TableSpec) {
			s := m["inbox_rules"]
			s.NaturalKey = []string{"senders"}
			m["inbox_rules"] = s
		},
		"a table added":   func(m map[string]journal.TableSpec) { m["inbox_setup"] = journal.TableSpec{Columns: []string{"id"}} },
		"a table dropped": func(m map[string]journal.TableSpec) { delete(m, "inbox_folder_routes") },
	}
	seen := map[string]string{want: "the base"}
	for name, change := range changes {
		m := base()
		change(m)
		got := fingerprintOf(m)
		require.NotEqual(t, want, got, name)
		require.Emptyf(t, seen[got], "%s gives the fingerprint of %s", name, seen[got])
		seen[got] = name
	}
}
