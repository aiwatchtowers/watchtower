package notify

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/catalog.json")

func kindIDs(pred func(Kind) bool) []string {
	var ids []string
	for _, k := range Kinds() {
		if pred(k) {
			ids = append(ids, k.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func sameIDs(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

var hubKinds = []string{"agent.ask", "agent.permission", "agent.session_stopped", "agent.session_failed", "agent.chat_answer"}

func TestNotify03_DefaultsMatchPreModuleBehaviour(t *testing.T) {
	sameIDs(t, "DefaultPhone kinds", kindIDs(func(k Kind) bool { return k.DefaultPhone }), hubKinds...)
	sameIDs(t, "HubNative kinds", kindIDs(func(k Kind) bool { return k.HubNative }), hubKinds...)
	sameIDs(t, "LockedMac kinds", kindIDs(func(k Kind) bool { return k.LockedMac }), "meeting.still_recording", "account.purge")
	for _, k := range Kinds() {
		if k.MacCapable && !k.DefaultMac {
			t.Errorf("%s is Mac-capable but off on the Mac by default", k.ID)
		}
		if !k.MacCapable && k.DefaultMac {
			t.Errorf("%s defaults on for the Mac it cannot reach", k.ID)
		}
		if !k.PhoneCapable && k.DefaultPhone {
			t.Errorf("%s defaults on for the phone it cannot reach", k.ID)
		}
		if k.LockedMac && !k.MacCapable {
			t.Errorf("%s is locked on a Mac it cannot reach", k.ID)
		}
	}
}

func TestCatalog_Table(t *testing.T) {
	kinds := Kinds()
	if len(kinds) != 24 {
		t.Fatalf("len(Kinds()) = %d, want 24", len(kinds))
	}
	want := Kind{ID: "agent.task_needs_you", Category: "agents", Title: "Task needs you", MacCapable: true, PhoneCapable: true, DefaultMac: true}
	if got, _ := Lookup(want.ID); got != want {
		t.Errorf("Lookup(%s) = %+v, want %+v", want.ID, got, want)
	}
	cats := map[string]bool{}
	for _, c := range Categories() {
		cats[c.ID] = true
	}
	wantCats := []string{"agents", "meetings", "briefing", "automations", "targets", "account"}
	for i, c := range Categories() {
		if i >= len(wantCats) || c.ID != wantCats[i] || c.Title == "" {
			t.Fatalf("Categories() = %+v, want ids %v in order with titles", Categories(), wantCats)
		}
	}
	if len(Categories()) != len(wantCats) {
		t.Fatalf("len(Categories()) = %d, want %d", len(Categories()), len(wantCats))
	}
	seen := map[string]bool{}
	for _, k := range kinds {
		if seen[k.ID] {
			t.Errorf("duplicate kind id %s", k.ID)
		}
		seen[k.ID] = true
		if !cats[k.Category] {
			t.Errorf("%s has unknown category %q", k.ID, k.Category)
		}
		if k.Title == "" {
			t.Errorf("%s has no title", k.ID)
		}
		if got, ok := Lookup(k.ID); !ok || got != k {
			t.Errorf("Lookup(%s) = %+v, %v", k.ID, got, ok)
		}
		if k.Capable(DeviceMac) != k.MacCapable || k.Capable(DevicePhone) != k.PhoneCapable {
			t.Errorf("%s Capable disagrees with its flags", k.ID)
		}
		if k.Default(DeviceMac) != k.DefaultMac || k.Default(DevicePhone) != k.DefaultPhone {
			t.Errorf("%s Default disagrees with its flags", k.ID)
		}
		if k.Capable(Device("watch")) || k.Default(Device("watch")) {
			t.Errorf("%s answers true for an unknown device", k.ID)
		}
	}
	if _, ok := Lookup("x.unknown"); ok {
		t.Error("Lookup of an unknown id must fail")
	}
	sameIDs(t, "Mac-incapable kinds", kindIDs(func(k Kind) bool { return !k.MacCapable }), "agent.chat_answer")
	sameIDs(t, "phone-incapable kinds", kindIDs(func(k Kind) bool { return !k.PhoneCapable }),
		"meeting.call_audio_silent", "targets.extract", "account.update", "account.phone_typing", "account.board_config",
		"account.local_sent")
}

func TestCatalog_Golden(t *testing.T) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(struct {
		Categories []Category `json:"categories"`
		Kinds      []Kind     `json:"kinds"`
	}{Categories(), Kinds()}); err != nil {
		t.Fatal(err)
	}
	got := buf.Bytes()
	path := filepath.Join("testdata", "catalog.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run with -update to create it): %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is stale; run go test ./internal/notify -run TestCatalog_Golden -update\n got:\n%s", path, got)
	}
}
