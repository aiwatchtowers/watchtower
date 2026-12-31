package journal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAOH_FreshSeenAndRulesAreRemapped: the quiet start tables name accounts
// by the writer's local ids, so the receiver maps them (spec §1.1): a
// remembered record's account by its source, a CalDAV or ICS event id in
// ref like calendar_events.id, and each sender and channel of a rule. Mail
// addresses, project keys, kinds and the label are never touched.
func TestAOH_FreshSeenAndRulesAreRemapped(t *testing.T) {
	seen := func(source string, account int64, kind, ref string) Row {
		key, err := json.Marshal([]any{source, account, kind, ref})
		require.NoError(t, err)
		return Row{Table: "inbox_fresh_seen", NKey: key, Cols: map[string]any{
			"source": source, "account_id": json.Number(strconv.FormatInt(account, 10)), "kind": kind, "ref": ref, "version": "v1",
		}}
	}
	rows := []struct {
		name        string
		row         Row
		wantAccount string
		wantRef     string
	}{
		{"caldav event", seen("calendar", 4, "event", "caldav:4:cal:ev"), "104", "caldav:104:cal:ev"},
		{"ics event", seen("calendar", 4, "event", "ics:4:ev"), "104", "ics:104:ev"},
		{"google event", seen("google", 5, "event", "ev1"), "105", "ev1"},
		{"google mail", seen("google", 5, "mail", "18c2f0"), "105", "18c2f0"},
		{"imap mail", seen("imap", 2, "mail", "7:INBOX:41"), "102", "7:INBOX:41"},
		{"jira issue", seen("jira", 3, "issue", "DEMO-1"), "103", "DEMO-1"},
		{"linear comment", seen("linear", 6, "comment", "c1"), "106", "c1"},
		{"event of a calendar with no account", seen("google", 0, "event", "ev2"), "0", "ev2"},
		{"the brief of a day", seen("google", 0, "brief", "2026-12-31"), "0", "2026-12-31"},
		{"the moment of the clearing", seen("google", 0, "cleared", "inbox"), "0", "inbox"},
		{"only an event's ref is a calendar id", seen("imap", 2, "mail", "ics:4:ev"), "102", "ics:4:ev"},
	}
	for _, c := range rows {
		t.Run(c.name, func(t *testing.T) {
			got, err := mapRowAccounts(c.row, plus100, nil)
			require.NoError(t, err)
			assert.Equal(t, c.wantAccount, asText(got.Cols["account_id"]))
			assert.Equal(t, c.wantRef, got.Cols["ref"])
			assert.Equal(t, c.row.Cols["source"], got.Cols["source"])
			assert.Equal(t, c.row.Cols["kind"], got.Cols["kind"])
			assert.Equal(t, "v1", got.Cols["version"])
			var key []any
			d := json.NewDecoder(bytes.NewReader(got.NKey))
			d.UseNumber()
			require.NoError(t, d.Decode(&key))
			require.Len(t, key, 4)
			assert.Equal(t, c.wantAccount, asText(key[1]), "the natural key carries the mapped account")
			assert.Equal(t, c.wantRef, key[3], "the natural key carries the mapped ref")
		})
	}

	// A delete ships the natural key alone.
	t.Run("delete by key", func(t *testing.T) {
		got, err := mapRowAccounts(Row{Table: "inbox_fresh_seen", Op: "delete", NKey: json.RawMessage(`["calendar",4,"event","caldav:4:cal:ev"]`)}, plus100, nil)
		require.NoError(t, err)
		assert.JSONEq(t, `["calendar",104,"event","caldav:104:cal:ev"]`, string(got.NKey))
	})
	t.Run("own account", func(t *testing.T) {
		refs, err := rowAccountRefs(seen("calendar", 4, "event", "caldav:4:cal:ev"))
		require.NoError(t, err)
		assert.Equal(t, []BatchAccount{{Source: "calendar", ID: 4}}, refs)
		refs, err = rowAccountRefs(seen("google", 5, "mail", "18c2f0"))
		require.NoError(t, err)
		assert.Equal(t, []BatchAccount{{Source: "google", ID: 5}}, refs)
	})

	rule := map[string]any{
		"rule_key": "r1",
		"action":   "fold",
		"senders":  `["3:U1", "Lead@Example.com", "4:U2"]`,
		"channels": `["3:C1", "gmail:5:thr", "imap:2:7:INBOX"]`,
		"projects": `["jira:DEMO", "linear:ENG"]`,
		"kinds":    `["dm", "email"]`,
		"label":    "3:PM sync",
		"origin":   "words",
		"position": json.Number("2"),
	}
	t.Run("rule", func(t *testing.T) {
		got, err := MapConfigAccounts("inbox_rules", rule, plus100)
		require.NoError(t, err)
		assert.JSONEq(t, `["103:U1", "Lead@Example.com", "104:U2"]`, asText(got["senders"]))
		assert.JSONEq(t, `["103:C1", "gmail:105:thr", "imap:102:7:INBOX"]`, asText(got["channels"]))
		for _, c := range []string{"rule_key", "action", "projects", "kinds", "label", "origin", "position"} {
			assert.Equal(t, rule[c], got[c], c)
		}
	})
	t.Run("rule accounts", func(t *testing.T) {
		refs, err := rowAccountRefs(Row{Table: "inbox_rules", Cols: rule})
		require.NoError(t, err)
		assert.Equal(t, []BatchAccount{{Source: "google", ID: 5}, {Source: "imap", ID: 2}, {Source: "slack", ID: 3}, {Source: "slack", ID: 4}}, refs)
	})
	t.Run("an unchanged rule keeps its text", func(t *testing.T) {
		same := func(_ string, id int64) (int64, error) { return id, nil }
		got, err := MapConfigAccounts("inbox_rules", rule, same)
		require.NoError(t, err)
		assert.Equal(t, rule["senders"], got["senders"])
		assert.Equal(t, rule["channels"], got["channels"])
	})

	// An account gone on the receiver: its ids leave the arrays, as they
	// leave every other list of namespaced ids. A rule is "any" when an
	// array is empty, so a rule whose named senders or channels are all
	// gone would match everybody: that rule does not land.
	gone := func(ids ...int64) accountFn {
		return func(source string, id int64) (int64, error) {
			for _, g := range ids {
				if source == "slack" && id == g {
					return 0, errAccountGone
				}
			}
			return id + 100, nil
		}
	}
	t.Run("a gone account leaves the arrays", func(t *testing.T) {
		got, err := MapConfigAccounts("inbox_rules", rule, gone(4))
		require.NoError(t, err)
		assert.JSONEq(t, `["103:U1", "Lead@Example.com"]`, asText(got["senders"]))
		assert.JSONEq(t, `["103:C1", "gmail:105:thr", "imap:102:7:INBOX"]`, asText(got["channels"]))
	})
	t.Run("a rule left naming nobody does not land", func(t *testing.T) {
		only := map[string]any{"rule_key": "r2", "action": "fold", "senders": `["4:U2"]`, "channels": `[]`, "projects": `[]`, "kinds": `[]`}
		got, err := MapConfigAccounts("inbox_rules", only, gone(4))
		require.True(t, errors.Is(err, ErrAccountRefGone), "got %v, %v", got, err)
		only["senders"], only["channels"], only["kinds"] = `["3:U1"]`, `["4:C9"]`, `["dm"]`
		_, err = MapConfigAccounts("inbox_rules", only, gone(4))
		require.True(t, errors.Is(err, ErrAccountRefGone), "an emptied channels array widens the rule too: %v", err)
	})
	t.Run("an account not mapped yet stops the row", func(t *testing.T) {
		pending := errors.New("not mapped yet")
		_, err := MapConfigAccounts("inbox_rules", rule, func(source string, id int64) (int64, error) {
			if source == "slack" && id == 4 {
				return 0, pending
			}
			return id + 100, nil
		})
		require.ErrorIs(t, err, pending)
	})
	t.Run("text that is not a JSON array is kept", func(t *testing.T) {
		odd := map[string]any{"rule_key": "r3", "action": "top", "senders": `["3:U1"`, "channels": `{"id":"3:C1"}`}
		got, err := MapConfigAccounts("inbox_rules", odd, plus100)
		require.NoError(t, err)
		assert.Equal(t, odd["senders"], got["senders"])
		assert.Equal(t, odd["channels"], got["channels"])
	})
}

// TestAOH_InboxMessageSendersAreRemapped: a rule names a person by the
// namespaced Slack id, and matching reads the senders inside an item's
// mentions and unlisted_messages, so the receiver maps those like
// waiting_user_ids (spec §1.1). Only the sender is touched: a text that
// looks like an id stays. An empty value, the empty pair and a value that is not JSON
// pass as they are.
func TestAOH_InboxMessageSendersAreRemapped(t *testing.T) {
	spec, ok := Spec("inbox_items")
	require.True(t, ok)
	require.NotNil(t, spec.Account)
	assert.Contains(t, spec.Account.NamespacedEmbedded, "mentions:$[*].sender")
	assert.Contains(t, spec.Account.NamespacedEmbedded, "unlisted_messages:$[*].sender")
	assert.Contains(t, spec.Account.NamespacedEmbedded, "waiting_user_ids", "the mapping it had stays")

	item := func(mentions, unlisted string) Row {
		return Row{Table: "inbox_items", NKey: json.RawMessage(`[7]`), Cols: map[string]any{
			"id": json.Number("7"), "channel_id": "3:C1", "sender_user_id": "3:U1", "trigger_type": "mention",
			"waiting_user_ids": `["3:U1"]`, "mentions": mentions, "unlisted_messages": unlisted,
		}}
	}
	mapped := func(t *testing.T, mentions, unlisted string) (string, string) {
		t.Helper()
		got, err := mapRowAccounts(item(mentions, unlisted), plus100, nil)
		require.NoError(t, err)
		assert.Equal(t, "103:C1", got.Cols["channel_id"])
		assert.Equal(t, `["103:U1"]`, got.Cols["waiting_user_ids"])
		return asText(got.Cols["mentions"]), asText(got.Cols["unlisted_messages"])
	}

	t.Run("senders of both lists", func(t *testing.T) {
		mentions, unlisted := mapped(t,
			`[{"ts":"1.0","sender":"3:U1","trigger":"mention","text":"3:U9 said 4:C2"},{"ts":"2.0","sender":"4:U2","trigger":"dm","text":"b"}]`,
			`[{"sender":"3:U5","kind":"thread_reply"},{"sender":"4:U6","kind":"mention"}]`)
		assert.JSONEq(t, `[{"ts":"1.0","sender":"103:U1","trigger":"mention","text":"3:U9 said 4:C2"},{"ts":"2.0","sender":"104:U2","trigger":"dm","text":"b"}]`, mentions)
		assert.JSONEq(t, `[{"sender":"103:U5","kind":"thread_reply"},{"sender":"104:U6","kind":"mention"}]`, unlisted)
	})
	t.Run("the empty pair stays beside a mapped one", func(t *testing.T) {
		_, unlisted := mapped(t, `[]`, `[{"sender":"","kind":""},{"sender":"3:U5","kind":"mention"}]`)
		assert.JSONEq(t, `[{"sender":"","kind":""},{"sender":"103:U5","kind":"mention"}]`, unlisted)
	})
	for name, raw := range map[string]string{
		"an item from before the update": ``,
		"an empty list":                  `[]`,
		"only the empty pair":            `[{"sender":"","kind":""}]`,
		"not JSON":                       `[{"sender":"3:U5"`,
		"another shape":                  `{"sender":"3:U5"}`,
		"a mail address":                 `[{"sender":"Lead@Example.com","kind":"email"}]`,
	} {
		t.Run(name+" passes as it is", func(t *testing.T) {
			mentions, unlisted := mapped(t, raw, raw)
			assert.Equal(t, raw, mentions)
			assert.Equal(t, raw, unlisted)
		})
	}
	t.Run("the batch names the senders' accounts", func(t *testing.T) {
		refs, err := rowAccountRefs(item(`[{"ts":"1.0","sender":"4:U2","text":"a"}]`, `[{"sender":"5:U6","kind":"mention"}]`))
		require.NoError(t, err)
		assert.Equal(t, []BatchAccount{{Source: "slack", ID: 3}, {Source: "slack", ID: 4}, {Source: "slack", ID: 5}}, refs)
	})
}

// TestAOH_QuietStartColumnsShip: the columns the quiet start adds to shipped
// tables travel with their rows (the folded mark, the kept message link).
func TestAOH_QuietStartColumnsShip(t *testing.T) {
	for table, cols := range map[string][]string{
		"inbox_items":  {"rule_action", "rule_key", "unlisted_messages"},
		"track_events": {"source_permalink"},
	} {
		spec, ok := Spec(table)
		require.True(t, ok, table)
		for _, c := range cols {
			assert.Containsf(t, spec.Columns, c, "%s.%s", table, c)
		}
	}
	for table, class := range map[string]Class{
		"inbox_rules": Config, "inbox_setup": Config, "inbox_fresh_seen": Journal, "module_state": HostLocal,
		"chat_conversations": Never,
	} {
		spec, ok := Spec(table)
		require.True(t, ok, table)
		assert.Equalf(t, class, spec.Class, "%s", table)
	}
}

// zeroGoneKeys is fakeKeys, except that account 0 answers the way the real
// keys answer for an id no account row has: gone.
type zeroGoneKeys struct{ fakeKeys }

func (k zeroGoneKeys) Tag(ctx context.Context, q RowQuerier, source string, id int64) (string, bool, error) {
	if id == 0 {
		return "", false, fmt.Errorf("%w: %s 0", ErrAccountKeyGone, source)
	}
	return k.fakeKeys.Tag(ctx, q, source, id)
}

func (k zeroGoneKeys) Key(ctx context.Context, q RowQuerier, source string, id int64) (string, int64, bool, error) {
	if id == 0 {
		return "", 0, false, fmt.Errorf("%w: %s 0", ErrAccountKeyGone, source)
	}
	return k.fakeKeys.Key(ctx, q, source, id)
}

// plus100Accounts maps the test key "<source>:<id>" to this host's id + 100.
type plus100Accounts struct{}

func (plus100Accounts) Resolve(ctx context.Context, q RowQuerier, source, key string) (int64, AccountState, error) {
	id, st, err := sameAccounts{}.Resolve(ctx, q, source, key)
	if st == AccountMapped {
		id += 100
	}
	return id, st, err
}

// TestAOH_FreshSeenReachesTheHost: what the fresh start remembered on the
// Mac ships through the journal and lands under the host's account ids, so
// the host's detectors know what is old (spec §1.1). The row of a calendar
// that names no account (account 0) names no account for the journal
// either: it ships under the no-account tag and is not dropped as the row
// of an account gone here.
func TestAOH_FreshSeenReachesTheHost(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES
		('google', 5, 'mail', '18c2f0', ''),
		('google', 5, 'event', 'ev1', '100|200|confirmed|yes'),
		('calendar', 4, 'event', 'caldav:4:cal:ev', '100|200|confirmed|unknown'),
		('calendar', 6, 'event', 'ics:6:ev', '2026-01-05|2026-01-06|confirmed|no'),
		('google', 0, 'event', 'ev-of-no-account', '100|200|confirmed|yes'),
		('imap', 2, 'mail', '7:INBOX:41', ''),
		('jira', 3, 'issue', 'DEMO-1', '2026-01-05T10:00:00Z'),
		('linear', 7, 'comment', 'c1', '')`)
	w := testWriter(p)
	w.Keys = zeroGoneKeys{}
	s := &fakeSaver{}
	land := func() {
		t.Helper()
		for _, b := range send(t, w, s) {
			res, err := Apply(context.Background(), a, atAOH, b, plus100Accounts{})
			require.NoError(t, err)
			require.True(t, res.Applied, "%+v", res)
		}
	}
	rows := func() []string {
		t.Helper()
		rs, err := a.Query(`SELECT source || '/' || account_id || '/' || kind || '/' || ref || '/' || version FROM inbox_fresh_seen ORDER BY 1`)
		require.NoError(t, err)
		defer rs.Close()
		var out []string
		for rs.Next() {
			var r string
			require.NoError(t, rs.Scan(&r))
			out = append(out, r)
		}
		require.NoError(t, rs.Err())
		return out
	}

	land()
	assert.Equal(t, []string{
		"calendar/104/event/caldav:104:cal:ev/100|200|confirmed|unknown",
		"calendar/106/event/ics:106:ev/2026-01-05|2026-01-06|confirmed|no",
		"google/0/event/ev-of-no-account/100|200|confirmed|yes",
		"google/105/event/ev1/100|200|confirmed|yes",
		"google/105/mail/18c2f0/",
		"imap/102/mail/7:INBOX:41/",
		"jira/103/issue/DEMO-1/2026-01-05T10:00:00Z",
		"linear/107/comment/c1/",
	}, rows())
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_skipped WHERE tbl = 'inbox_fresh_seen'`), "no row was kept back")

	// The delete of an account's rows on the Mac lands on the host's rows
	// of that account, found by the mapped key.
	mustExec(t, p, `DELETE FROM inbox_fresh_seen WHERE source = 'calendar' AND account_id = 4`)
	mustExec(t, p, `DELETE FROM inbox_fresh_seen WHERE source = 'google' AND account_id = 0`)
	land()
	assert.Equal(t, []string{
		"calendar/106/event/ics:106:ev/2026-01-05|2026-01-06|confirmed|no",
		"google/105/event/ev1/100|200|confirmed|yes",
		"google/105/mail/18c2f0/",
		"imap/102/mail/7:INBOX:41/",
		"jira/103/issue/DEMO-1/2026-01-05T10:00:00Z",
		"linear/107/comment/c1/",
	}, rows())
}

// TestAOH_KeptEventMovesToAccountZero: the wipe of a Google account moves the
// remembered row of an event kept for a recording to account 0
// (db.PurgeSteps). The host gets the move: the row under 0 is there and the
// one under the account is gone.
func TestAOH_KeptEventMovesToAccountZero(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES ('google', 5, 'event', 'ev1', 'v')`)
	w := testWriter(p)
	w.Keys = zeroGoneKeys{}
	s := &fakeSaver{}
	land := func() {
		t.Helper()
		for _, b := range send(t, w, s) {
			res, err := Apply(context.Background(), a, atAOH, b, plus100Accounts{})
			require.NoError(t, err)
			require.True(t, res.Applied, "%+v", res)
		}
	}
	land()
	require.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM inbox_fresh_seen WHERE account_id = 105`))

	mustExec(t, p, `UPDATE inbox_fresh_seen SET account_id = 0 WHERE ref = 'ev1'`)
	land()
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM inbox_fresh_seen WHERE account_id = 0 AND ref = 'ev1' AND version = 'v'`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM inbox_fresh_seen`))
}
