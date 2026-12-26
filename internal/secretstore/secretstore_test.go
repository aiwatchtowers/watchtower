package secretstore_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func TestItemWithoutABackendFails(t *testing.T) {
	previous := secretstore.SetBackend(nil)
	t.Cleanup(func() { secretstore.SetBackend(previous) })
	dir := t.TempDir()
	it := secretstore.Item{Dir: filepath.Join(dir, "acme"), Kind: secretstore.SlackToken, AccountID: 1}
	calls := map[string]func() error{
		"Load":          func() error { _, err := it.Load(); return err },
		"Save":          func() error { return it.Save([]byte("{}")) },
		"Delete":        it.Delete,
		"Exists":        func() error { _, err := it.Exists(); return err },
		"CheckWritable": it.CheckWritable,
		"Lock": func() error {
			unlock, err := it.Lock(context.Background())
			if err == nil {
				unlock()
			}
			return err
		},
	}
	for name, call := range calls {
		err := call()
		if !errors.Is(err, secretstore.ErrUnavailable) {
			t.Errorf("%s = %v, want ErrUnavailable", name, err)
		}
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, secretstore.ErrSignInAgain) {
			t.Errorf("%s = %v: reads as an absent or a lost sign-in", name, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the folder holds %v, %v; want nothing", entries, err)
	}
}

func TestKindFileNames(t *testing.T) {
	want := []string{
		"slack_token_7.json", "google_token_7.json", "google_credentials_7.json", "jira_token_7.json",
		"linear_token_7.json", "imap_credentials_7.json", "caldav_credentials_7.json", "mcp_secret_7.json",
		"jira_client_7.json", "linear_client_7.json", "outlook_client_7.json",
	}
	kinds := secretstore.Kinds()
	if len(kinds) != len(want) {
		t.Fatalf("Kinds() has %d kinds, want %d", len(kinds), len(want))
	}
	for i, k := range kinds {
		if got := k.FileName(7); got != want[i] {
			t.Errorf("%s.FileName(7) = %s, want %s", k, got, want[i])
		}
	}
}

func TestItemRoundTrip(t *testing.T) {
	secretstoretest.Install(t)
	it := secretstore.Item{Dir: t.TempDir(), Kind: secretstore.JiraToken, AccountID: 3}
	other := secretstore.Item{Dir: it.Dir, Kind: secretstore.JiraToken, AccountID: 4}

	if _, err := it.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load of nothing = %v, want fs.ErrNotExist", err)
	}
	if err := it.CheckWritable(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("CheckWritable of nothing = %v, want fs.ErrNotExist", err)
	}
	if err := it.Save([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := it.CheckWritable(); err != nil {
		t.Fatal(err)
	}
	if got, err := it.Load(); err != nil || string(got) != "one" {
		t.Fatalf("Load = %q, %v; want one", got, err)
	}
	if !secretstoretest.Has(t, it) || secretstoretest.Has(t, other) {
		t.Fatal("Exists must be true for the saved account only")
	}
	if err := it.Delete(); err != nil {
		t.Fatal(err)
	}
	if err := it.Delete(); err != nil {
		t.Fatalf("a second Delete = %v, want nil", err)
	}
	if secretstoretest.Has(t, it) {
		t.Fatal("the sign-in outlives its Delete")
	}
}

// The backend's failure reaches the caller of CheckWritable: a Load that
// works and a Save that does not is what it is for.
func TestCheckWritableReportsAFailedSave(t *testing.T) {
	b := secretstoretest.Install(t)
	it := secretstore.Item{Dir: t.TempDir(), Kind: secretstore.SlackToken, AccountID: 1}
	if err := it.Save([]byte("one")); err != nil {
		t.Fatal(err)
	}
	secretstore.SetBackend(readOnly{b})
	if err := it.CheckWritable(); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("CheckWritable = %v, want ErrUnavailable", err)
	}
}

type readOnly struct{ secretstore.Backend }

func (readOnly) Put(string, secretstore.Kind, int64, []byte, time.Time) (bool, error) {
	return false, secretstore.ErrUnavailable
}

func TestItemLock(t *testing.T) {
	secretstoretest.Install(t)
	it := secretstore.Item{Dir: filepath.Join(t.TempDir(), "acme"), Kind: secretstore.LinearToken, AccountID: 2}
	unlock, err := it.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(it.Dir, "linear_token_2.json.lock")); err != nil {
		t.Fatalf("the lock file keeps its old name: %v", err)
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := it.Lock(done); !errors.Is(err, context.Canceled) || !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("Lock while held = %v, want a cancelled ErrUnavailable", err)
	}
	unlock()
	again, err := it.Lock(context.Background())
	if err != nil {
		t.Fatalf("Lock after unlock: %v", err)
	}
	again()
}
