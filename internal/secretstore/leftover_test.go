package secretstore_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// makeFIFO makes a named pipe at path and serves empty reads from it until
// the test ends, so a reader that does open it gets an end of file and never
// waits.
func makeFIFO(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			w, err := os.OpenFile(path, os.O_WRONLY, 0) // waits for a reader
			if err != nil {
				return
			}
			_ = w.Close()
		}
	}()
	t.Cleanup(func() {
		stop.Store(true)
		r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // lets the writer go
		if err != nil {
			t.Errorf("releasing the pipe's writer: %v", err)
			return
		}
		<-done
		_ = r.Close()
	})
}

// A named pipe in a file's place would hold the daemon's start until someone
// writes to it: it is an unreadable file, and nothing reads it.
func TestOldFileThatIsNotARegularFile(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1}
	path := filepath.Join(dir, "slack_token_1.json")
	makeFIFO(t, path)
	var lines []string
	n := secretstore.MoveAll(dir, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	if n != 0 || len(lines) != 1 || !strings.Contains(lines[0], "slack_token") {
		t.Fatalf("MoveAll = %d, log %q; want one line on the pipe", n, lines)
	}
	if v, err := i.Load(); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("Load = %q, %v; want ErrUnavailable", v, err)
	}
	if err := i.ImportFile(path); err == nil {
		t.Fatal("ImportFile took a pipe")
	}
	if got := fileNames(t, dir); len(got) != 1 {
		t.Fatalf("files = %v, want the pipe", got)
	}
}

// stagingNames are the files an older Watchtower's save of name could leave
// when it stopped before the rename.
func stagingNames(name string) []string { return []string{name + ".tmp", name + ".tmp-1234567890"} }

// A half-written save holds a readable sign-in. It goes, and is never taken
// for one.
func TestMoveAllRemovesStagingFiles(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	for _, k := range secretstore.Kinds() {
		for _, name := range stagingNames(k.FileName(1)) {
			writeFile(t, dir, name, "acme-staged")
		}
	}
	writeFile(t, dir, "mcp_secret_2.json", "acme-sample")
	writeFile(t, dir, "mcp_secret_2.json.tmp", "acme-staged")
	others := []string{"acme_1.json.tmp", "mcp_secret_1.json.tmp-x", "mcp_secret_x.json.tmp"}
	for _, name := range others {
		writeFile(t, dir, name, "other")
	}
	if n := secretstore.MoveAll(dir, t.Errorf); n != 1 {
		t.Fatalf("MoveAll = %d, want the one real file", n)
	}
	if got := fileNames(t, dir); strings.Join(got, " ") != strings.Join(others, " ") {
		t.Fatalf("files = %v, want %v", got, others)
	}
	for _, k := range secretstore.Kinds() {
		if secretstoretest.Has(t, secretstore.Item{Dir: dir, Kind: k, AccountID: 1}) {
			t.Errorf("the staged %s became a sign-in", k)
		}
	}
	two := secretstore.Item{Dir: dir, Kind: secretstore.MCPSecret, AccountID: 2}
	if got, err := two.Load(); err != nil || string(got) != "acme-sample" {
		t.Fatalf("Load = %q, %v", got, err)
	}
}

// Whoever holds the account's lock may be writing the staging file.
func TestMoveAllKeepsAStagingFileInUse(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.MCPSecret, AccountID: 1}
	writeFile(t, dir, "mcp_secret_1.json.tmp", "acme-staged")
	unlock, err := i.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var lines []string
	n := secretstore.MoveAll(dir, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	if n != 0 || len(lines) != 1 || strings.Contains(lines[0], "acme") {
		t.Fatalf("MoveAll = %d, log %q; want one line", n, lines)
	}
	if got := fileNames(t, dir); len(got) != 1 {
		t.Fatalf("files = %v, want the staging file", got)
	}
}

func TestDeleteRemovesStagingFiles(t *testing.T) {
	secretstoretest.Install(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.MCPSecret, AccountID: 1}
	if err := i.Save([]byte("acme-sample")); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(stagingNames("mcp_secret_1.json"), "mcp_secret_12.json.tmp") {
		writeFile(t, dir, name, "acme-staged")
	}
	if err := i.Delete(); err != nil {
		t.Fatal(err)
	}
	if got := fileNames(t, dir); len(got) != 1 || got[0] != "mcp_secret_12.json.tmp" {
		t.Fatalf("files = %v, want the other account's alone", got)
	}
	// One that cannot go stops the delete, as the old file does.
	if err := i.Save([]byte("acme-sample")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "mcp_secret_1.json.tmp", "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := i.Delete(); err == nil {
		t.Fatal("Delete left a staging file without an error")
	}
	if !secretstoretest.Has(t, i) {
		t.Fatal("the row went although the delete failed")
	}
}

// A delete that stops half-way leaves the newer row, never the older file:
// the next Load would make a sign-in of it again.
func TestDeleteTakesTheOldFileFirst(t *testing.T) {
	secretstoretest.Install(t)
	b := secretstoretest.InstallFailing(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1}
	if err := i.Save([]byte("new")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "slack_token_1.json", "old")
	b.DeleteErr = secretstore.ErrUnavailable
	if err := i.Delete(); !errors.Is(err, secretstore.ErrUnavailable) {
		t.Fatalf("Delete = %v, want the backend's error", err)
	}
	if got := fileNames(t, dir); len(got) != 0 {
		t.Fatalf("files = %v, want none", got)
	}
	if v, _, err := b.Get(dir, i.Kind, i.AccountID); err != nil || string(v) != "new" {
		t.Fatalf("the row = %q, %v", v, err)
	}
	b.DeleteErr = nil
	if err := i.Delete(); err != nil {
		t.Fatal(err)
	}
	if v, err := i.Load(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Load after Delete = %q, %v", v, err)
	}
}

// A file that cannot be deleted is an error, and the row stays.
func TestDeleteKeepsTheRowWhenTheOldFileStays(t *testing.T) {
	b := secretstoretest.Install(t)
	dir := t.TempDir()
	i := secretstore.Item{Dir: dir, Kind: secretstore.SlackToken, AccountID: 1}
	if err := i.Save([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "slack_token_1.json", "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := i.Delete(); err == nil || !strings.Contains(err.Error(), "slack_token") {
		t.Fatalf("Delete = %v, want an error naming the sign-in", err)
	}
	if v, _, err := b.Get(dir, i.Kind, i.AccountID); err != nil || string(v) != "new" {
		t.Fatalf("the row = %q, %v", v, err)
	}
}
