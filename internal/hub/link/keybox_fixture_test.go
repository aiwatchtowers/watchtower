package link

import (
	"bytes"
	"crypto/ed25519"
	"flag"
	"os"
	"testing"

	"watchtower/internal/hub/wire"
)

var updateKeyboxFixture = flag.Bool("update", false, "rewrite the Kit's hub keybox fixture")

// keyboxFixturePath is the Kit's copy of the hub's own keybox bytes; the
// Kit's HubKeyboxFixtureTests decode it as `Keybox` (#2574).
const keyboxFixturePath = "../../../WatchtowerKit/Tests/Fixtures/link/hub_keybox_all_allowed.json"

// TestKeyboxFixtureIsTheHubsBytes (#2574) pins the keybox a linked phone
// with every grant on reads, as the center builds it and wire.Marshal
// writes it, in the Kit's fixture: a field the hub adds, renames or retypes
// changes these bytes, and the Kit's decode test then reads the new shape.
// Only the epoch keys are replaced with fixed bytes (they are random draws).
func TestKeyboxFixtureIsTheHubsBytes(t *testing.T) {
	r := newRigWithHubID(t, "AAAAAAAA-0000-4000-8000-000000000001")
	p := phoneWith(t, ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize)))
	r.confirmLinked(p)
	for _, g := range []Grant{GrantTyping, GrantStartSessions, GrantPermissions, GrantChat} {
		if err := r.c.Allow(p.id.String(), g, true); err != nil {
			t.Fatalf("Allow %s: %v", g, err)
		}
	}
	kb := r.mustKeybox(p)
	if kb.Keys == nil {
		t.Fatal("a linked phone's keybox carries no keys")
	}
	const key = "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA"
	kb.Keys.DataKey, kb.Keys.AlertKey, kb.Keys.MetaKey = key, key, key
	got, err := wire.Marshal(kb)
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateKeyboxFixture {
		if err := os.WriteFile(keyboxFixturePath, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(keyboxFixturePath)
	if err != nil {
		t.Fatalf("read the fixture (go test ./internal/hub/link -run TestKeyboxFixtureIsTheHubsBytes -update writes it): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the hub's keybox bytes changed; rerun with -update and check the Kit still decodes them\n got: %s\nwant: %s", got, want)
	}
}
