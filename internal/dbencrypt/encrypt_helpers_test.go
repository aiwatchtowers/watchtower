package dbencrypt

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

const (
	testGroup   = "test.group"
	testVersion = "1.0.0"
	// helperEnv switches the test binary into a helper process: its value
	// is the mode, helperPathEnv the database it opens.
	helperEnv     = "DBENCRYPT_TEST_HELPER"
	helperPathEnv = "DBENCRYPT_TEST_HELPER_PATH"
	// seededRows is how many rows the fixture puts in each big table.
	seededRows = 25
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(runHelper(mode, os.Getenv(helperPathEnv)))
	}
	code := m.Run()
	if templateDir != "" {
		_ = os.RemoveAll(templateDir)
	}
	os.Exit(code)
}

// errCrash is what a crash hook panics with: the run stops dead, as a
// killed process would, and cleans nothing up.
var errCrash = errors.New("simulated crash")

// ws is a test workspace: its directory, the fake Keychain and the store
// installed as the process's key source.
type ws struct {
	t     *testing.T
	dir   string
	kc    *dbkeytest.FakeKeychain
	store *dbkey.Store
}

// plainWorkspace builds a plaintext watchtower.db (migrated, seededRows in
// messages, chat_messages and memory_nodes) and a plaintext agentlog.db with
// no key source, then installs a store on a fresh fake Keychain (mac
// capability) as the key source. The free disk space reads as plenty.
func plainWorkspace(t *testing.T) *ws {
	t.Helper()
	dir := t.TempDir()
	tmpl := template(t)
	for _, name := range Files {
		data, err := os.ReadFile(filepath.Join(tmpl, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := &ws{t: t, dir: dir, kc: dbkeytest.NewFakeKeychain(testGroup)}
	w.install(dbkey.NewStore(w.kc))
	restore := db.SetFreeDiskBytesForTest(func(string) (int64, error) { return 1 << 50, nil })
	t.Cleanup(restore)
	return w
}

// templateDir holds the plaintext fixture, built once per test binary (a
// migration per workspace would cost a second each).
var (
	templateOnce sync.Once
	templateDir  string
	templateErr  error
)

func template(t *testing.T) string {
	t.Helper()
	templateOnce.Do(func() {
		if templateDir, templateErr = os.MkdirTemp("", "dbencrypt-fixture-"); templateErr != nil {
			return
		}
		withoutKeySource(t, func() {
			seedWatchtower(t, filepath.Join(templateDir, Files[0]))
			seedAgentlog(t, filepath.Join(templateDir, Files[1]))
		})
		for _, name := range Files {
			for _, c := range []string{"-wal", "-shm"} {
				if _, err := os.Lstat(filepath.Join(templateDir, name+c)); err == nil {
					templateErr = fmt.Errorf("the fixture left %s%s", name, c)
				}
			}
		}
	})
	if templateErr != nil {
		t.Fatal(templateErr)
	}
	return templateDir
}

// withoutKeySource runs fn with no key source installed.
func withoutKeySource(t *testing.T, fn func()) {
	t.Helper()
	prev := db.SetKeySource(nil)
	defer db.SetKeySource(prev)
	fn()
}

// install makes store the process's key source (F9: Options.Store is the
// installed source), restored when the test ends.
func (w *ws) install(store *dbkey.Store) {
	w.t.Helper()
	w.store = store
	prev := db.SetKeySource(store)
	w.t.Cleanup(func() { db.SetKeySource(prev) })
}

// restart is a new process on the same Keychain: a fresh store, no cached
// key.
func (w *ws) restart() { w.install(dbkey.NewStore(w.kc)) }

func (w *ws) opts() Options { return Options{Store: w.store, Version: testVersion} }

func (w *ws) path(name string) string { return filepath.Join(w.dir, name) }

func (w *ws) run() (Result, error) {
	w.t.Helper()
	return Run(context.Background(), w.dir, w.opts())
}

// mustRun runs and fails the test on an error.
func (w *ws) mustRun() Result {
	w.t.Helper()
	res, err := w.run()
	if err != nil {
		w.t.Fatalf("Run: %v (%+v)", err, res)
	}
	return res
}

// crashAt runs with a hook that crashes at stage for name, as a killed
// process: the run stops and cleans nothing up. A panic is kinder than
// SIGKILL: Run's defers still run (dbencrypt.lock is released, the source
// and copy handles are closed, which may checkpoint and remove the copy's
// -wal), whereas a killed process leaves the OS to drop its locks and
// descriptors with no SQLite close at all. The states the second run meets
// are the same files on disk; only a copy's -wal could differ, and the
// clean-up of a pre-swap copy removes it with its companions either way.
func (w *ws) crashAt(at stage, name string) {
	w.t.Helper()
	setHook(w.t, func(s stage, n string) error {
		if s == at && n == name {
			panic(errCrash)
		}
		return nil
	})
	crashed := func() (crashed bool) {
		defer func() {
			if p := recover(); p != nil {
				if p != errCrash { //nolint:errorlint // the panic value itself
					panic(p)
				}
				crashed = true
			}
		}()
		_, _ = w.run()
		return false
	}()
	hook = nil
	if !crashed {
		w.t.Fatalf("the run never reached %s for %s", at, name)
	}
}

func setHook(t *testing.T, h func(stage, string) error) {
	t.Helper()
	hook = h
	t.Cleanup(func() { hook = nil })
}

func seedWatchtower(t *testing.T, path string) {
	t.Helper()
	d, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer d.Close()
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 1, 1)`)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	for i := range seededRows {
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`INSERT INTO messages (channel_id, ts, text) VALUES ('acme:C1', ?, ?)`,
				[]any{fmt.Sprintf("%d.000100", 1700000000+i), fmt.Sprintf("message %d", i)}},
			{`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, 'user', ?, ?)`,
				[]any{conv, fmt.Sprintf("chat %d", i), i}},
			{`INSERT INTO memory_nodes (id, type, tier, path, content_hash, indexed_at) VALUES (?, 'entity', 'long', ?, 'h', '2026-01-01')`,
				[]any{fmt.Sprintf("ent_%d", i), fmt.Sprintf("e/%d.md", i)}},
		} {
			if _, err := d.Exec(stmt.q, stmt.args...); err != nil {
				t.Fatalf("%s: %v", stmt.q, err)
			}
		}
	}
}

func seedAgentlog(t *testing.T, path string) {
	t.Helper()
	d, err := agentlogdb.Open(path)
	if err != nil {
		t.Fatalf("agentlogdb.Open: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

// counts reads the big tables' row counts through the installed key
// source (keyed when the file is encrypted).
func (w *ws) counts() map[string]int {
	w.t.Helper()
	d, err := db.OpenExisting(w.path(Files[0]), 5*time.Second)
	if err != nil {
		w.t.Fatalf("OpenExisting: %v", err)
	}
	defer d.Close()
	out := map[string]int{}
	for _, table := range []string{"messages", "chat_messages", "memory_nodes"} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			w.t.Fatalf("%s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func (w *ws) assertRowsIntact() {
	w.t.Helper()
	for table, n := range w.counts() {
		if n != seededRows {
			w.t.Errorf("%s has %d rows, want %d", table, n, seededRows)
		}
	}
}

func (w *ws) state(name string) dbfile.State {
	w.t.Helper()
	s, err := dbfile.Classify(w.path(name))
	if err != nil {
		w.t.Fatal(err)
	}
	return s
}

func (w *ws) assertState(name string, want dbfile.State) {
	w.t.Helper()
	if got := w.state(name); got != want {
		w.t.Errorf("%s is %v, want %v", name, got, want)
	}
}

func (w *ws) exists(name string) bool {
	w.t.Helper()
	ok, err := exists(w.path(name))
	if err != nil {
		w.t.Fatal(err)
	}
	return ok
}

// assertNoLeftovers: no temp of either file or its companions, no pending
// key, no swap probe.
func (w *ws) assertNoLeftovers() {
	w.t.Helper()
	for _, name := range Files {
		for _, p := range withCompanions(name + SuffixEncrypting) {
			if w.exists(p) {
				w.t.Errorf("%s left behind", p)
			}
		}
	}
	for _, name := range []string{dbkey.PendingFile, probeNames[0], probeNames[1]} {
		if w.exists(name) {
			w.t.Errorf("%s left behind", name)
		}
	}
}

func (w *ws) sidecar() dbkey.Sidecar {
	w.t.Helper()
	sc, err := dbkey.ReadSidecar(w.dir)
	if err != nil {
		w.t.Fatalf("ReadSidecar: %v", err)
	}
	return sc
}

// pendingSidecar reads dbkey.json.pending.
func (w *ws) pendingSidecar() dbkey.Sidecar {
	w.t.Helper()
	data, err := os.ReadFile(w.path(dbkey.PendingFile))
	if err != nil {
		w.t.Fatal(err)
	}
	var sc dbkey.Sidecar
	if err := json.Unmarshal(data, &sc); err != nil {
		w.t.Fatal(err)
	}
	return sc
}

// seCreated is how many SE keys the fake ever created.
func (w *ws) seCreated() uint64 {
	w.t.Helper()
	n, err := w.kc.SECreated()
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

func (w *ws) calls(op string) int {
	n := 0
	for _, c := range w.kc.Calls() {
		if name, _, _ := strings.Cut(c, ":"); name == op {
			n++
		}
	}
	return n
}

// rewrap replaces the wrapped item of key id with another 32-byte key under
// the same SE key: the key loads, and it is not the file's.
func (w *ws) rewrap(id string) {
	w.t.Helper()
	tag := dbkey.SETagPrefix + id
	other := make([]byte, dbkey.KeyLen)
	for i := range other {
		other[i] = byte(0xa0 + i)
	}
	if err := w.kc.DeleteWrapped(testGroup, id); err != nil {
		w.t.Fatal(err)
	}
	blob, err := w.kc.Wrap(testGroup, tag, other)
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.kc.AddWrapped(testGroup, id, blob); err != nil {
		w.t.Fatal(err)
	}
}

func (w *ws) failures() int {
	w.t.Helper()
	n, _, _, err := readFailures(w.dir, w.store, testVersion)
	if err != nil {
		w.t.Fatalf("readFailures: %v", err)
	}
	return n
}

// notData are files a run may create that hold no data: the two lock files
// and the lock-metrics log.
var notData = []string{LockFile, dbkey.LockFile, "dblock.jsonl"}

// snapshot is every file in dir but notData, name → sha256 of its bytes.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if slices.Contains(notData, e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out
}

func assertSnapshot(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := snapshot(t, dir)
	for name, sum := range want {
		switch g, ok := got[name]; {
		case !ok:
			t.Errorf("%s is gone", name)
		case g != sum:
			t.Errorf("%s changed", name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s appeared", name)
		}
	}
}

// assertWAL reads the file's header: journal mode WAL is write and read
// version 2 (bytes 18 and 19), without opening SQLite.
func assertWAL(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	head := make([]byte, 20)
	if _, err := io.ReadFull(f, head); err != nil {
		t.Fatal(err)
	}
	if head[18] != 2 || head[19] != 2 {
		t.Errorf("%s is not in WAL mode (header bytes %d %d)", filepath.Base(path), head[18], head[19])
	}
}

// --- helper processes ---

// helper is a test-binary child in its own process group, reaped (the
// whole group killed and waited for) when the test ends.
type helper struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr strings.Builder
	done   chan error
}

func startHelper(t *testing.T, mode, path string) *helper {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := &helper{cmd: exec.Command(exe, "-test.run=^$"), done: make(chan error, 1)}
	h.cmd.Env = append(os.Environ(), helperEnv+"="+mode, helperPathEnv+"="+path)
	h.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h.cmd.Stderr = &h.stderr
	if h.stdin, err = h.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := h.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	h.stdout = bufio.NewReader(out)
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { h.done <- h.cmd.Wait() }()
	t.Cleanup(func() {
		_ = syscall.Kill(-h.cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			t.Errorf("helper %d not reaped", h.cmd.Process.Pid)
		}
	})
	return h
}

// waitLine reads the helper's next stdout line, failing on EOF.
func (h *helper) waitLine(t *testing.T) string {
	t.Helper()
	line, err := h.stdout.ReadString('\n')
	if err != nil {
		t.Fatalf("helper: %v (stderr %q)", err, h.stderr.String())
	}
	return strings.TrimSpace(line)
}

// wait waits for the helper to exit, up to d.
func (h *helper) wait(t *testing.T, d time.Duration) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.done <- err
		return err
	case <-time.After(d):
		t.Fatalf("helper still running after %v", d)
	}
	return nil
}

// runHelper is the child side. "reader" holds an open read transaction on
// the database and waits for stdin to close; "writer" opens it, reads,
// prints ready, waits for a line on stdin and then INSERTs, printing the
// error to stderr and exiting 1 when the INSERT fails.
func runHelper(mode, path string) int {
	if run, ok := restoreHelpers[mode]; ok {
		return run(path)
	}
	d, err := db.OpenExistingRW(path, 30*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer d.Close()
	in := bufio.NewReader(os.Stdin)
	switch mode {
	case "reader":
		tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer func() { _ = tx.Rollback() }()
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM messages`).Scan(&n); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Println("ready")
		_, _ = in.ReadString('\n')
		return 0
	case "writer":
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM messages`).Scan(&n); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Println("ready")
		if _, err := in.ReadString('\n'); err != nil && !errors.Is(err, io.EOF) {
			return 2
		}
		if _, err := d.Exec(`INSERT INTO db_maintenance (key, value) VALUES ('late', 'write')`); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
	return 2
}

// assertNotExist fails when path exists.
func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists (%v)", filepath.Base(path), err)
	}
}
