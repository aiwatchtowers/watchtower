package journal

import (
	"errors"
	"slices"
	"testing"
)

func TestMapConfigAccounts(t *testing.T) {
	cols := map[string]any{
		"id":            int64(1),
		"slack_user_id": "3:U1",            // leak-check:allow
		"manager":       "4:U2",            // leak-check:allow
		"reports":       `["3:U5","4:U6"]`, // leak-check:allow
		"role":          "lead",
	}
	got, err := MapConfigAccounts("user_profile", cols, func(source string, id int64) (int64, error) {
		if source != "slack" {
			t.Fatalf("source %q", source)
		}
		if id == 4 {
			return 0, ErrAccountRefGone
		}
		return id + 10, nil
	})
	if !errors.Is(err, ErrAccountRefGone) || got != nil {
		t.Fatalf("a gone account in a column must end the row: %v %v", got, err)
	}
	cols["manager"] = ""
	got, err = MapConfigAccounts("user_profile", cols, func(_ string, id int64) (int64, error) {
		if id == 4 {
			return 0, ErrAccountRefGone
		}
		return id + 10, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["slack_user_id"] != "13:U1" || got["reports"] != `["13:U5"]` || got["role"] != "lead" { // leak-check:allow
		t.Fatalf("mapped %v", got)
	}
	if _, err := MapConfigAccounts("watch_list", map[string]any{"entity_id": "C1"}, nil); err != nil {
		t.Fatal(err)
	}
}

// KeyNamesAccount is read off the TableSpec: a key column that is an account
// id, a namespaced id, a rule's column or an account-bearing remap.
func TestKeyNamesAccount(t *testing.T) {
	for table, want := range map[string]bool{
		"watch_list":             true,  // entity_id is a namespaced Slack id
		"people_card_exclusions": true,  // user_id is a namespaced Slack id
		"inbox_rules":            false, // rule_key; the accounts are in senders and channels
		"inbox_setup":            false,
		"user_profile":           false, // id; the Slack ids are in other columns
		"owner_instructions":     false,
		"notification_routes":    false,
		"gmail_messages":         true, // account_id
		"inbox_fresh_seen":       true, // account_id, and ref remapped as a calendar id
		"calendar_events":        true, // id remapped as a calendar id
		"media_items":            true, // parent_key remapped as a media parent
		"automations":            false,
		"no_such_table":          false,
	} {
		if got := KeyNamesAccount(table); got != want {
			t.Errorf("KeyNamesAccount(%s) = %v, want %v", table, got, want)
		}
	}
	// Every Config table mirrored row by row is decided either way, and
	// the two that key by a Slack id are the only ones that do today.
	var keyed []string
	for name, spec := range Tables {
		if spec.Class == Config && KeyNamesAccount(name) {
			keyed = append(keyed, name)
		}
	}
	slices.Sort(keyed)
	if !slices.Equal(keyed, []string{"people_card_exclusions", "watch_list"}) {
		t.Errorf("Config tables whose key names an account: %v", keyed)
	}
}
