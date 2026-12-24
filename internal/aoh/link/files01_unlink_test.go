package link

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/logcanary"
)

// TestFILES01_AOHUnlinkLogsNoKeys: a whole removal — a forged record the
// AOH ignores, the primary's unlink, the AOH's wipe — logs through both
// Unlinkers and keepers; no workspace key secret (before or after the
// rotation), no relay signing key and no host name (the owner's words)
// reaches the log, in any encoding.
func TestFILES01_AOHUnlinkLogsNoKeys(t *testing.T) {
	sink := logcanary.Capture(t)
	kf := newKeyFixture(t)
	u := newUnlinkers(t, kf)
	name := logcanary.Text("aoh.name")
	u.prim.Name = func() string { return name }
	for _, f := range []*func(string, ...any){&u.prim.Logf, &u.aoh.Logf, &kf.primK.Logf, &kf.aohK.Logf} {
		*f = sink.Logger().Printf
	}
	secrets := []peer.WorkspaceKey{current(t, kf.primK)}

	st, _, _ := Load(kf.aoh.dir)
	forged := st
	forged.PrimaryRelayAuthKey = kf.aoh.self.Identity.RelayAuth.Public().(ed25519.PublicKey)
	rec, err := SealRemoval(current(t, kf.aohK), forged, kf.clock, keySigner(kf.aoh.self.Identity.RelayAuth))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kf.aoh.view.Save(t.Context(), []transport.SaveItem{{Record: rec}}); err != nil {
		t.Fatal(err)
	}
	kf.tickAOH(t)
	u.tickAOH(t, kf)
	if !strings.Contains(sink.String(), "ignored") {
		t.Fatalf("the forged record was not logged: %q", sink.String())
	}

	request(t, kf.prim.dir, false)
	if u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatal("dropped before the rotation")
	}
	kf.tickPrim(t)
	secrets = append(secrets, current(t, kf.primK))
	if !u.tickPrim(t, kf, UnlinkFacts{T: kf.prim.view, Held: true}) {
		t.Fatalf("the primary did not drop: step %q", step(t, kf.prim.dir))
	}
	kf.tickAOH(t)
	if !u.tickAOH(t, kf) {
		t.Fatalf("the AOH did not finish: step %q", step(t, kf.aoh.dir))
	}

	out := sink.String()
	if out == "" {
		t.Fatal("nothing was logged: the test proves nothing")
	}
	sink.AssertClean(t)
	var banned []string
	for _, k := range secrets {
		banned = append(banned, string(k.Secret[:]), hex.EncodeToString(k.Secret[:]), base64.StdEncoding.EncodeToString(k.Secret[:]), base64.RawURLEncoding.EncodeToString(k.Secret[:]))
	}
	for _, priv := range []ed25519.PrivateKey{kf.prim.self.Identity.RelayAuth, kf.aoh.self.Identity.RelayAuth} {
		banned = append(banned, hex.EncodeToString(priv.Seed()), base64.StdEncoding.EncodeToString(priv.Seed()), base64.StdEncoding.EncodeToString(priv))
	}
	for _, b := range banned {
		if strings.Contains(out, b) {
			t.Fatalf("a key reached the log: %q", out)
		}
	}
}
