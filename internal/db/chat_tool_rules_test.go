package db

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestChatToolRules_AddIsIdempotent(t *testing.T) {
	d := openTestDB(t)
	for range 2 {
		if err := d.AddChatToolRule("Bash", "git log"); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.AddChatToolRule("WebFetch", "example.com"); err != nil {
		t.Fatal(err)
	}
	rules, err := d.ListChatToolRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[0].Tool != "Bash" || rules[0].Pattern != "git log" || rules[1].Pattern != "example.com" {
		t.Fatalf("rules = %+v", rules)
	}
	if _, err := time.Parse(time.RFC3339, rules[0].CreatedAt); err != nil {
		t.Errorf("created_at %q: %v", rules[0].CreatedAt, err)
	}
}

// Two Allow always presses at once (Mac and phone) leave one row: UNIQUE
// (tool, pattern) plus INSERT OR IGNORE, neither press fails.
func TestChatToolRules_ConcurrentAddsLeaveOneRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		h := a
		if i%2 == 1 {
			h = b
		}
		wg.Go(func() { errs[i] = h.AddChatToolRule("Edit", "/src/acme") })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("press %d: %v", i, err)
		}
	}
	rules, err := a.ListChatToolRules()
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
}

func TestChatToolRules_RefusesUnknownToolAndEmptyPattern(t *testing.T) {
	d := openTestDB(t)
	if err := d.AddChatToolRule("Write", "/src/acme"); err == nil {
		t.Error("Write is folded into Edit; a Write rule must be refused by the CHECK")
	}
	if err := d.AddChatToolRule("Bash", "  "); err == nil {
		t.Error("an empty pattern must be refused")
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 0 {
		t.Fatalf("rules = %+v", rules)
	}
}

func TestChatToolRules_Remove(t *testing.T) {
	d := openTestDB(t)
	if err := d.AddChatToolRule("Read", "/src/other"); err != nil {
		t.Fatal(err)
	}
	rules, err := d.ListChatToolRules()
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	ok, err := d.RemoveChatToolRule(rules[0].ID)
	if err != nil || !ok {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	ok, err = d.RemoveChatToolRule(rules[0].ID)
	if err != nil || ok {
		t.Fatalf("second remove = %v, %v; want false, nil", ok, err)
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 0 {
		t.Fatalf("rules after remove = %+v", rules)
	}
	// The same rule pressed again after a Remove is a new row.
	if err := d.AddChatToolRule("Read", "/src/other"); err != nil {
		t.Fatal(err)
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 1 || rules[0].ID == 0 {
		t.Fatalf("rules after re-add = %+v", rules)
	}
}

// A rule added while another process holds the write lock fails with a busy
// error the caller can show ("the rule was not saved"); nothing is written.
func TestChatToolRules_AddWhileLockedReturnsBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	holder, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	lockExclusively(t, holder)
	// As TestIsBusy: the opener may already meet the lock; either way the
	// press's write reports busy and writes nothing.
	rw, err := OpenExistingRW(path, time.Millisecond)
	if err == nil {
		t.Cleanup(func() { _ = rw.Close() })
		err = rw.AddChatToolRule("Bash", "git log")
	}
	if !IsBusy(err) {
		t.Fatalf("AddChatToolRule under a held lock = %v, want a busy error", err)
	}
}

// C8: ids are never reused, so a Remove of an id the owner saw in a stale
// list cannot delete a newer rule.
func TestChatToolRules_IDsNeverReused(t *testing.T) {
	d := openTestDB(t)
	if err := d.AddChatToolRule("Bash", "git log"); err != nil {
		t.Fatal(err)
	}
	rules, err := d.ListChatToolRules()
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	stale := rules[0].ID
	if ok, err := d.RemoveChatToolRule(stale); err != nil || !ok {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	if err := d.AddChatToolRule("Bash", "curl"); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.RemoveChatToolRule(stale); err != nil || ok {
		t.Fatalf("stale remove = %v, %v; want false, nil", ok, err)
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 1 || rules[0].ID == stale {
		t.Fatalf("rules = %+v", rules)
	}
}

// A Skill rule is one exact skill name (ask #2119).
func TestChatToolRules_AcceptsASkillRule(t *testing.T) {
	d := openTestDB(t)
	if err := d.AddChatToolRule("Skill", "keybindings-help"); err != nil {
		t.Fatalf("a Skill rule: %v", err)
	}
	if rules, _ := d.ListChatToolRules(); len(rules) != 1 || rules[0].Tool != "Skill" {
		t.Fatalf("rules = %+v", rules)
	}
}
