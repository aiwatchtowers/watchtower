package secretstore_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fileNames lists dir's files but the locks.
func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".lock") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestMoveAllTakesOnlyAccountFiles(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	writeFile(t, dir, "jira_token_12.json", "a")
	others := []string{
		"google_token.json", "jira_token_01.json", "jira_token_x.json", "my_jira_token_1.json",
		"jira_token_1.json.bak", "jira_token_99999999999999999999.json",
	}
	for _, other := range others {
		writeFile(t, dir, other, "b")
	}
	if n := secretstore.MoveAll(dir, t.Logf); n != 1 {
		t.Fatalf("MoveAll = %d, want 1", n)
	}
	if left := fileNames(t, dir); len(left) != len(others) || strings.Contains(strings.Join(left, " "), "_12") {
		t.Fatalf("left: %v", left)
	}
	if n := secretstore.MoveAll(filepath.Join(dir, "missing"), t.Errorf); n != 0 {
		t.Fatalf("MoveAll of no folder = %d", n)
	}
}

// With no backend nothing is read from a file and none is touched.
func TestNoBackendNeverFallsBackToTheOldFile(t *testing.T) {
	previous := secretstore.SetBackend(nil)
	t.Cleanup(func() { secretstore.SetBackend(previous) })
	dir := t.TempDir()
	writeFile(t, dir, "slack_token_1.json", "acme-sample")
	i := secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1}
	if v, err := i.Load(); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("Load = %q, %v", v, err)
	}
	if _, err := i.Exists(); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("Exists = %v", err)
	}
	for name, err := range map[string]error{
		"Save":       i.Save([]byte("x")),
		"Delete":     i.Delete(),
		"ImportFile": i.ImportFile(filepath.Join(dir, "slack_token_1.json")),
		"CopyFile":   i.CopyFile(filepath.Join(dir, "slack_token_1.json")),
	} {
		if !errors.Is(err, secretstore.ErrUnavailable) {
			t.Fatalf("%s = %v", name, err)
		}
	}
	var lines []string
	n := secretstore.MoveAll(dir, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	if n != 0 || len(lines) != 1 || strings.Contains(lines[0], "acme") {
		t.Fatalf("MoveAll = %d, log %q", n, lines)
	}
	if got := fileNames(t, dir); len(got) != 1 {
		t.Fatalf("files = %v", got)
	}
}

func TestImportFile(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.GoogleToken, AccountID: 1}
	old := filepath.Join(dir, "gmail_token.json")
	if err := i.ImportFile(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ImportFile of nothing = %v, want fs.ErrNotExist", err)
	}
	writeFile(t, dir, "gmail_token.json", "acme-sample")
	if err := i.ImportFile(old); err != nil {
		t.Fatal(err)
	}
	if got, err := i.Load(); err != nil || string(got) != "acme-sample" {
		t.Fatalf("Load = %q, %v", got, err)
	}
	if got := fileNames(t, dir); len(got) != 0 {
		t.Fatalf("files = %v, want none", got)
	}
}

// CopyFile saves the value and leaves the file to its caller.
func TestCopyFile(t *testing.T) {
	secretstoretest.Install(t)
	b := secretstoretest.InstallFailing(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.GoogleToken, AccountID: 1}
	old := filepath.Join(dir, "google_token.json")
	if err := i.CopyFile(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("CopyFile of nothing = %v, want fs.ErrNotExist", err)
	}
	writeFile(t, dir, "google_token.json", "acme-sample")
	b.PutErr = errors.New("disk is full")
	if err := i.CopyFile(old); !errors.Is(err, b.PutErr) {
		t.Fatalf("CopyFile = %v, want the backend's error", err)
	}
	b.PutErr = nil
	if err := i.CopyFile(old); err != nil {
		t.Fatal(err)
	}
	if got, err := i.Load(); err != nil || string(got) != "acme-sample" {
		t.Fatalf("Load = %q, %v", got, err)
	}
	if got := fileNames(t, dir); len(got) != 1 {
		t.Fatalf("files = %v, want the old one", got)
	}
}

// A file that cannot be read never turns into "there is no sign-in".
func TestUnreadableOldFileIsNotSignedOut(t *testing.T) {
	b := secretstoretest.Install(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "slack_token_1.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	i := secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1}
	if _, err := i.Load(); !errors.Is(err, secretstore.ErrUnavailable) || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load = %v, want ErrUnavailable", err)
	}
	if has, err := i.Exists(); err != nil || !has {
		t.Fatalf("Exists = %v, %v", has, err)
	}
	if err := i.Save([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if v, _, err := b.Get(dir, i.Kind, i.AccountID); err != nil || string(v) != "new" {
		t.Fatalf("Get = %q, %v", v, err)
	}
}
