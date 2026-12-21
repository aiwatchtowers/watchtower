package link

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	"watchtower/internal/logcanary"
)

// TestFILES01_AOHLinkLogsNoCodes runs a link, a refused link and the code
// failures, and checks that no log line and no error text carries a link
// code or any part of one (rendezvous id, nonce, invite token), a SAS, the
// workspace link's invite token or a workspace secret.
func TestFILES01_AOHLinkLogsNoCodes(t *testing.T) {
	sink := logcanary.Capture(t)
	var secrets []string
	var errs []error
	note := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	collect := func(code string) string {
		lc, err := parseCode(code)
		if err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, code, lc.rendezvous, lc.token,
			hex.EncodeToString(lc.nonce[:]), base64.RawURLEncoding.EncodeToString(lc.nonce[:]), base64.StdEncoding.EncodeToString(lc.nonce[:]))
		return code
	}

	f := memfake.New(transport.KindRelay, nil)
	aoh, prim := newHost(t, f), newHost(t, f)
	o := yes()
	o.code = collect
	o.phones = []Phone{newPhone(t, f, "phone-relay-1").phone}
	r := linkOnce(t, aoh, prim, o)
	key := assertLinked(t, aoh, prim, r)
	secrets = append(secrets, hex.EncodeToString(key.Secret[:]), base64.StdEncoding.EncodeToString(key.Secret[:]))
	sas := []string{r.aohSAS}

	// A refused link and a dead code.
	f2 := memfake.New(transport.KindRelay, nil)
	aoh2, prim2 := newHost(t, f2), newHost(t, f2)
	o = yes()
	o.aohYes = false
	var refused string
	o.code = func(c string) string { refused = collect(c); return c }
	r = linkOnce(t, aoh2, prim2, o)
	note(r.aohErr)
	note(r.prErr)
	sas = append(sas, r.aohSAS)
	a := &Accept{HubDir: prim2.dir, Self: prim2.self, Relay: prim2.relay, Code: refused, Poll: testPoll,
		Confirm: func(context.Context, string) (bool, error) { return true, nil }}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := a.Run(ctx)
	note(err)
	_, err = (&Accept{Code: refused[:len(refused)-3] + "!!!"}).Run(t.Context())
	note(err)
	_, _, err = Open(t.TempDir())
	note(err)
	if len(errs) < 4 {
		t.Fatalf("only %d failure paths ran", len(errs))
	}
	if !errors.Is(r.aohErr, ErrRefused) {
		t.Fatalf("refused link: %v", r.aohErr)
	}

	var text strings.Builder
	for _, line := range strings.Split(sink.String(), "\n") {
		// Drop log's date and time prefix: a four-digit SAS can sit in it.
		if len(line) > 20 {
			line = line[20:]
		}
		text.WriteString(line + "\n")
	}
	for _, e := range errs {
		text.WriteString(e.Error() + "\n")
	}
	all := text.String()
	for _, s := range secrets {
		if s != "" && strings.Contains(all, s) {
			t.Fatalf("FILES-01: a link code, its parts or a workspace secret reached a log or an error:\n%s", all)
		}
	}
	for _, s := range sas {
		if s != "" && strings.Contains(all, s) {
			t.Fatalf("FILES-01: a SAS reached a log or an error:\n%s", all)
		}
	}
	if !strings.Contains(sink.String(), "aoh/link:") {
		t.Fatal("the link logged nothing: the check above proves nothing")
	}
	sink.AssertClean(t)
}
