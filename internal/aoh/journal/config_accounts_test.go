package journal

import (
	"errors"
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
