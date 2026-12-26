package peer

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/logcanary"
)

// TestFILES01_AOHPeerLogsNoKeys runs the package's paths, failures included,
// and checks that no log line and no error text carries a workspace secret
// (hex or base64), an account key, an acct_tag, an id tag or plain text.
func TestFILES01_AOHPeerLogsNoKeys(t *testing.T) {
	sink := logcanary.Capture(t)
	account := logcanary.Text("account.key")
	plain := logcanary.Text("journal.rows")

	dir := filepath.Join(t.TempDir(), ".hub")
	ks, err := OpenKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k1, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	k2, err := ks.Rotate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tag := AcctTag(k2, account, 3)
	idTag := AcctIDTag(k2, account)
	name := JournalName(baseline, piHost, 1, tag)

	var errs []error
	note := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	sealed, err := Seal(k2, name, []byte(plain))
	note(err)
	_, err = Open(ks, name, sealed)
	note(err)
	_, err = Open(ks, JournalName(baseline, macHost, 1, tag), sealed) // renamed
	note(err)
	_, err = Open(ks, name, sealed[:5]) // malformed
	note(err)
	_, _, _, _, err = ParseJournalName(name + "/" + account) // too many segments
	note(err)
	_, _, _, _, err = ParseJournalName("jr/b/h/01/" + tag)
	note(err)
	clash := NewWorkspaceKey()
	clash.Epoch = k1.Epoch
	note(ks.Add(t.Context(), clash))
	note(ks.Drop(t.Context(), k2.Epoch))
	note(ks.Drop(t.Context(), k1.Epoch))
	_, err = Open(ks, name, mustSeal(t, k1, name))
	note(err)
	ks.rename = func(string, string) error { return errors.New("rename failed") }
	_, err = ks.Rotate(t.Context())
	note(err)

	if err := os.Chmod(filepath.Join(dir, KeyRingFileName), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = OpenKeyStore(dir)
	note(err)
	if len(errs) < 8 {
		t.Fatalf("only %d failure paths ran", len(errs))
	}

	var text strings.Builder
	text.WriteString(sink.String())
	for _, e := range errs {
		text.WriteString(e.Error())
		text.WriteByte('\n')
	}
	all := text.String()
	if strings.Contains(all, logcanary.Marker) {
		t.Fatalf("FILES-01: an account key or plain text reached a log or an error:\n%s", all)
	}
	for _, k := range []WorkspaceKey{k1, k2, clash} {
		for _, enc := range []string{hexSecret(k), base64.StdEncoding.EncodeToString(k.Secret[:]), base64.RawURLEncoding.EncodeToString(k.Secret[:])} {
			if strings.Contains(all, enc) {
				t.Fatalf("FILES-01: a workspace secret (epoch %d) reached a log or an error", k.Epoch)
			}
		}
	}
	if strings.Contains(all, tag) || strings.Contains(all, idTag) {
		t.Fatal("FILES-01: an acct_tag or an id tag reached a log or an error")
	}
	sink.AssertClean(t)
}

func mustSeal(t *testing.T, k WorkspaceKey, name string) []byte {
	t.Helper()
	b, err := Seal(k, name, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}
