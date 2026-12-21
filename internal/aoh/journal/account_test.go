package journal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// plus100 maps every writer account id n to n+100, so a value left
// unmapped shows.
func plus100(_ string, id int64) (int64, error) { return id + 100, nil }

// Every account reference form the AccountRefs name is rewritten:
// rule-shaped keys, ids inside JSON, by-kind ids, the natural key.
func TestAOHMapRowAccountsRewritesEveryForm(t *testing.T) {
	cases := []struct {
		name string
		row  Row
		want map[string]any
		key  string
	}{
		{"inbox gmail key", Row{Table: "inbox_items", Cols: map[string]any{"channel_id": "gmail:3:thr", "sender_user_id": "a@example.com", "waiting_user_ids": `["3:U1"]`}},
			map[string]any{"channel_id": "gmail:103:thr", "sender_user_id": "a@example.com", "waiting_user_ids": `["103:U1"]`}, ""},
		{"inbox slack key", Row{Table: "inbox_items", Cols: map[string]any{"channel_id": "3:C1", "sender_user_id": "3:U1"}},
			map[string]any{"channel_id": "103:C1", "sender_user_id": "103:U1"}, ""},
		{"inbox caldav key", Row{Table: "inbox_items", Cols: map[string]any{"channel_id": "caldav:4:cal:ev"}},
			map[string]any{"channel_id": "caldav:104:cal:ev"}, ""},
		{"caldav event and its calendar", Row{Table: "calendar_events", NKey: json.RawMessage(`["caldav:4:cal:ev"]`), Cols: map[string]any{"id": "caldav:4:cal:ev", "calendar_id": "caldav:4:cal"}},
			map[string]any{"id": "caldav:104:cal:ev", "calendar_id": "caldav:104:cal"}, `["caldav:104:cal:ev"]`},
		{"ics event and its calendar", Row{Table: "calendar_events", Cols: map[string]any{"id": "ics:4:ev", "calendar_id": "ics:4"}},
			map[string]any{"id": "ics:104:ev", "calendar_id": "ics:104"}, ""},
		{"google event's calendar passes", Row{Table: "calendar_events", Cols: map[string]any{"id": "ev1", "calendar_id": "primary@example.com"}},
			map[string]any{"id": "ev1", "calendar_id": "primary@example.com"}, ""},
		{"inbox jira key passes", Row{Table: "inbox_items", Cols: map[string]any{"channel_id": "PROJ-1"}},
			map[string]any{"channel_id": "PROJ-1"}, ""},
		{"learned scope with pipeline", Row{Table: "inbox_learned_rules", Cols: map[string]any{"scope_key": "inbox:channel:imap:2:5:INBOX"}},
			map[string]any{"scope_key": "inbox:channel:imap:102:5:INBOX"}, ""},
		{"learned sender", Row{Table: "inbox_learned_rules", Cols: map[string]any{"scope_key": "sender:3:U1"}},
			map[string]any{"scope_key": "sender:103:U1"}, ""},
		{"media gmail by kind", Row{Table: "media_items", Cols: map[string]any{"parent_kind": "gmail", "gmail_account_id": json.Number("5"), "parent_key": "gmail:5:m1", "scope": "gmail:5"}},
			map[string]any{"parent_kind": "gmail", "gmail_account_id": json.Number("105"), "parent_key": "gmail:105:m1", "scope": "gmail:105"}, ""},
		{"media slack", Row{Table: "media_items", Cols: map[string]any{"parent_kind": "slack", "slack_channel_id": "3:C1", "parent_key": "slack:3:C1:1.2", "scope": "slack:3"}},
			map[string]any{"parent_kind": "slack", "slack_channel_id": "103:C1", "parent_key": "slack:103:C1:1.2", "scope": "slack:103"}, ""},
		{"reaction context", Row{Table: "agent_actions", Cols: map[string]any{"context_type": "reaction", "context_id": "3:C1@1.2", "tool": "x", "args_json": "{}"}},
			map[string]any{"context_type": "reaction", "context_id": "103:C1@1.2", "tool": "x", "args_json": "{}"}, ""},
		{"slack send args", Row{Table: "agent_actions", Cols: map[string]any{"context_type": "inbox", "context_id": "7", "tool": "send_slack_message", "args_json": `{"account_id":3,"target":{"account_id":3},"candidates":[{"account_id":4}]}`}},
			map[string]any{"context_type": "inbox", "context_id": "7", "tool": "send_slack_message", "args_json": `{"account_id":103,"candidates":[{"account_id":104}],"target":{"account_id":103}}`}, ""},
		{"gmail natural key", Row{Table: "gmail_messages", NKey: json.RawMessage(`[5,"m1"]`), Cols: map[string]any{"account_id": json.Number("5"), "id": "m1"}},
			map[string]any{"account_id": json.Number("105"), "id": "m1"}, `[105,"m1"]`},
		{"zero id passes", Row{Table: "gmail_messages", Cols: map[string]any{"account_id": json.Number("0")}},
			map[string]any{"account_id": json.Number("0")}, ""},
		{"briefing paths only", Row{Table: "briefings", Cols: map[string]any{
			"user_id":    "3:U0",
			"team_pulse": `[{"user_id":"3:U1","signal":"2:QA checks passed"}]`,
			"coaching":   `[{"related_user_id":"3:U2","text":"4:PM sync"}]`,
			"attention":  `[{"source_type":"people","source_id":"3:U3"},{"source_type":"track","source_id":"5:T9"}]`,
		}},
			map[string]any{
				"user_id":    "103:U0",
				"team_pulse": `[{"signal":"2:QA checks passed","user_id":"103:U1"}]`,
				"coaching":   `[{"related_user_id":"103:U2","text":"4:PM sync"}]`,
				"attention":  `[{"source_id":"103:U3","source_type":"people"},{"source_id":"5:T9","source_type":"track"}]`,
			}, ""},
		{"track participants user_id only", Row{Table: "tracks", Cols: map[string]any{
			"participants": `[{"name":"3:QA lead","user_id":"3:U1","stance":"2:OK"}]`,
			"channel_ids":  `["3:C1","3:C2"]`,
		}},
			map[string]any{
				"participants": `[{"name":"3:QA lead","stance":"2:OK","user_id":"103:U1"}]`,
				"channel_ids":  `["103:C1","103:C2"]`,
			}, ""},
		{"message ref string", Row{Table: "reminders", Cols: map[string]any{"message_ref": "3:C1@1.2"}},
			map[string]any{"message_ref": "103:C1@1.2"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mapRowAccounts(c.row, plus100, nil)
			require.NoError(t, err)
			for k, v := range c.want {
				if s, ok := v.(string); ok && len(s) > 0 && (s[0] == '{' || s[0] == '[') {
					assert.JSONEq(t, s, fmt.Sprint(got.Cols[k]), k)
					continue
				}
				assert.Equal(t, v, got.Cols[k], k)
			}
			if c.key != "" {
				assert.JSONEq(t, c.key, string(got.NKey))
			}
		})
	}
}

// rowAccountRefs lists each account once, sorted; the projection row's
// own account counts.
func TestAOHRowAccountRefs(t *testing.T) {
	refs, err := rowAccountRefs(Row{Table: "tracks", Cols: map[string]any{"owner_user_id": "3:U1", "ball_on": "3:U2", "channel_ids": `["4:C1"]`}})
	require.NoError(t, err)
	assert.Equal(t, []BatchAccount{{Source: "slack", ID: 3}, {Source: "slack", ID: 4}}, refs)
	refs, err = rowAccountRefs(Row{Table: "email_accounts", Op: opProject, Cols: map[string]any{"id": json.Number("2"), "last_uid": json.Number("9")}})
	require.NoError(t, err)
	assert.Equal(t, []BatchAccount{{Source: "imap", ID: 2}}, refs)
	// A delete's key names its account through its own source field.
	refs, err = rowAccountRefs(Row{Table: "ideas_extraction_windows", Op: "delete", NKey: json.RawMessage(`["gmail",4,"w"]`)})
	require.NoError(t, err)
	assert.Equal(t, []BatchAccount{{Source: "google", ID: 4}}, refs)
}

// Every NamespacedEmbedded entry's JSON path parses.
func TestAOHNamespacedEmbeddedPathsParse(t *testing.T) {
	for name, spec := range Tables {
		if spec.Account == nil {
			continue
		}
		for _, e := range spec.Account.NamespacedEmbedded {
			if _, path, ok := strings.Cut(e, ":"); ok {
				_, err := parseJSONPath(path)
				assert.NoError(t, err, "%s %s", name, e)
			}
		}
	}
	_, err := parseJSONPath("$..x")
	assert.Error(t, err)
}
