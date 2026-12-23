package link

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
	"watchtower/internal/logcanary"
)

// TestFILES01_AOHKeyboxLogsNoKeys runs the keeper's paths — late pairing,
// rotations, an unlink, relay failures, a keybox that does not open — with
// its default logger, and checks that no log line and no error text
// carries a workspace secret of any epoch, a phone's name or relay id.
func TestFILES01_AOHKeyboxLogsNoKeys(t *testing.T) {
	sink := logcanary.Capture(t)
	kf := newKeyFixture(t)
	kf.primK.Logf, kf.aohK.Logf = nil, nil

	var errs []error
	note := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	p := newPhone(t, kf.f, logcanary.Text("phone.relay"))
	p.phone.Name = logcanary.Text("phone.name")
	pA := newPhone(t, kf.f, logcanary.Text("phone.relay.aoh"))
	pA.phone.Name = logcanary.Text("phone.name.aoh")
	kf.primM.pair(p.phone)
	kf.aohM.pair(pA.phone)
	kf.primM.epoch = 1

	kf.primR.addErr = errors.New("relay down")
	note(kf.primK.Tick(t.Context(), kf.primR))
	kf.aohR.addErr = transport.ErrZoneForbidden
	note(kf.aohK.Tick(t.Context(), kf.aohR))
	kf.clock = kf.clock.Add(refusedRetryEvery) // the refused grant is asked again
	kf.tickPrim(t)
	kf.tickAOH(t)

	// A keybox for the AOH that does not open (sealed by the AOH itself).
	aohID, err := secure.ParseID(kf.aohK.State.AOH.HubID)
	if err != nil {
		t.Fatal(err)
	}
	wrong := peer.NewWorkspaceKey()
	wrong.Epoch = 9
	bad, err := peer.SealKeybox(kf.zone, kf.aoh.self.Identity.Agreement.PublicKey(), aohID, aohID, wrong, kf.aoh.self.Identity.Signing)
	if err == nil {
		_, err = kf.aoh.relay.Save(t.Context(), []transport.SaveItem{{Record: bad}})
	}
	note(err)

	kf.rotateByHubEpoch(t)
	kf.tickPrim(t)
	note(kf.aohK.Tick(t.Context(), kf.aohR))
	kf.aohM.unlink(pA.phone.DeviceID)
	kf.aohR.removeErr = errors.New("relay down")
	note(kf.aohK.Tick(t.Context(), kf.aohR))
	kf.tickAOH(t)
	kf.tickPrim(t)
	kf.tickAOH(t)
	if len(errs) < 2 {
		t.Fatalf("only %d failure paths ran", len(errs))
	}
	if current(t, kf.primK).Epoch < 3 {
		t.Fatal("the rotations did not run")
	}

	var text strings.Builder
	text.WriteString(sink.String())
	for _, e := range errs {
		text.WriteString(e.Error())
		text.WriteByte('\n')
	}
	all := text.String()
	if !strings.Contains(all, "aoh keys:") {
		t.Fatal("the keeper logged nothing")
	}
	if strings.Contains(all, logcanary.Marker) {
		t.Fatalf("FILES-01: a phone's name or relay id reached a log or an error:\n%s", all)
	}
	for _, ks := range []*Keeper{kf.primK, kf.aohK} {
		for _, e := range ks.Keys.Epochs() {
			k, _ := ks.Keys.Key(e.Epoch)
			for _, enc := range []string{hex.EncodeToString(k.Secret[:]), base64.StdEncoding.EncodeToString(k.Secret[:]), base64.RawURLEncoding.EncodeToString(k.Secret[:])} {
				if strings.Contains(all, enc) {
					t.Fatalf("FILES-01: a workspace secret (epoch %d) reached a log or an error", e.Epoch)
				}
			}
		}
	}
	sink.AssertClean(t)
}
