package dbkey_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

const (
	group = "test.group"
	// helperDirEnv switches the test binary into the two-process helper.
	helperDirEnv = "DBKEY_TEST_HELPER_DIR"
)

var (
	fixedNow   = time.Date(2026, 12, 12, 10, 15, 0, 0, time.UTC)
	fixedStamp = "20261212T101500Z"
	// encryptedPage is a stand-in for an encrypted database's first bytes.
	encryptedPage = bytes.Repeat([]byte{0x9c, 0x41, 0x07, 0xe2}, 8)
	plaintextPage = append([]byte("SQLite format 3\x00"), make([]byte, 16)...)
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(helperDirEnv); dir != "" {
		os.Exit(runHelper(dir))
	}
	// The recovery tests run on a cheap derivation; TestRecoveryFixture
	// and TestRecovery_RealKDFRoundTrip put the real one back.
	dbkey.UseFastKDF()
	if dir := os.Getenv(unlockHelperDirEnv); dir != "" {
		os.Exit(runUnlockHelper(dir))
	}
	os.Exit(m.Run())
}

// runHelper is the second process of TestForNew_TwoProcessesOneKey: the dev
// kind, as an unentitled build gets it.
func runHelper(dir string) int {
	key, err := dbkey.NewStore(dbkeytest.NoEntitlement()).ForNew(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sum := sha256.Sum256(key)
	fmt.Println(hex.EncodeToString(sum[:]))
	return 0
}

// --- helpers ---

func newMacStore(t *testing.T) (*dbkey.Store, *dbkeytest.FakeKeychain) {
	t.Helper()
	f := dbkeytest.NewFakeKeychain(group)
	s := dbkey.NewStore(f)
	s.SetNow(func() time.Time { return fixedNow })
	return s, f
}

func newDevStore() *dbkey.Store {
	s := dbkey.NewStore(dbkeytest.NoEntitlement())
	s.SetNow(func() time.Time { return fixedNow })
	return s
}

func sidecarJSON(t *testing.T, id string, kind dbkey.Kind) []byte {
	t.Helper()
	data, err := json.Marshal(dbkey.Sidecar{Format: dbkey.SidecarFormat, KeyID: id, Kind: kind,
		CreatedAt: "2026-12-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// seedMacItems puts an SE key and a wrapped item for id into f, and returns
// the plain key.
func seedMacItems(t *testing.T, f *dbkeytest.FakeKeychain, id string, keyLen int) []byte {
	t.Helper()
	tag := dbkey.SETagPrefix + id
	key := bytes.Repeat([]byte{0x5a}, keyLen)
	if err := f.CreateSEKey(group, tag); err != nil {
		t.Fatal(err)
	}
	blob, err := f.Wrap(group, tag, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.AddWrapped(group, id, blob); err != nil {
		t.Fatal(err)
	}
	return key
}

// seedMac is a working mac workspace: sidecar plus both Keychain items.
func seedMac(t *testing.T, f *dbkeytest.FakeKeychain, dir, id string) []byte {
	t.Helper()
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, id, dbkey.KindMac))
	return seedMacItems(t, f, id, dbkey.KeyLen)
}

func exists(t *testing.T, dir, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func countOp(f *dbkeytest.FakeKeychain, op string) int {
	n := 0
	for _, c := range f.Calls() {
		if name, _, _ := strings.Cut(c, ":"); name == op {
			n++
		}
	}
	return n
}

func ops(f *dbkeytest.FakeKeychain) []string {
	var out []string
	for _, c := range f.Calls() {
		name, _, _ := strings.Cut(c, ":")
		out = append(out, name)
	}
	return out
}

// requireNoChanges fails on any Keychain write after the first from calls.
func requireNoChanges(t *testing.T, f *dbkeytest.FakeKeychain, from int) {
	t.Helper()
	for _, c := range f.Calls()[from:] {
		switch name, _, _ := strings.Cut(c, ":"); name {
		case "CreateSEKey", "AddWrapped", "DeleteSEKey", "DeleteWrapped":
			t.Fatalf("unexpected Keychain write %s: %v", c, f.Calls()[from:])
		}
	}
}

func checkMode(t *testing.T, dir, name string) {
	t.Helper()
	fi, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode = %v, want 0600", name, fi.Mode().Perm())
	}
}

// --- Capability ---

func TestCapability(t *testing.T) {
	mac, _ := newMacStore(t)
	if k, err := mac.Capability(); err != nil || k != dbkey.KindMac {
		t.Fatalf("mac Capability = %q, %v", k, err)
	}
	if k, err := newDevStore().Capability(); err != nil || k != dbkey.KindDev {
		t.Fatalf("dev Capability = %q, %v", k, err)
	}
	if k, err := dbkey.NewStore(nil).Capability(); err != nil || k != dbkey.KindDev {
		t.Fatalf("nil Capability = %q, %v", k, err)
	}
	s, f := newMacStore(t)
	f.Fail("AccessGroup", &dbkey.OSStatusError{Op: "AccessGroup", Status: -34018})
	if _, err := s.Capability(); !errors.Is(err, dbkey.ErrKeychain) {
		t.Fatalf("Capability on a failing AccessGroup = %v, want it as is", err)
	}
}

// --- ForNew ---

func TestForNew_MacMintsOnceAndCaches(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	key, err := s.ForNew(dir)
	if err != nil {
		t.Fatalf("ForNew: %v", err)
	}
	if len(key) != dbkey.KeyLen {
		t.Fatalf("key is %d bytes", len(key))
	}
	sc, err := dbkey.ReadSidecar(dir)
	if err != nil {
		t.Fatalf("ReadSidecar: %v", err)
	}
	want := dbkey.Sidecar{Format: dbkey.SidecarFormat, KeyID: sc.KeyID, Kind: dbkey.KindMac,
		CreatedAt: "2026-12-12T10:15:00Z"}
	if sc != want {
		t.Fatalf("sidecar = %+v, want %+v", sc, want)
	}
	if exists(t, dir, dbkey.PendingFile) {
		t.Fatal("the pending file is left behind")
	}
	if got := ops(f); !slices.Equal(got, []string{"AccessGroup", "CreateSEKey", "Wrap", "AddWrapped"}) {
		t.Fatalf("mint calls = %v", got)
	}
	if ids, _ := f.ListWrapped(group); !slices.Equal(ids, []string{sc.KeyID}) {
		t.Fatalf("wrapped items = %v, want [%s]", ids, sc.KeyID)
	}
	checkMode(t, dir, dbkey.SidecarFile)
	checkMode(t, dir, dbkey.LockFile)

	n := len(f.Calls())
	again, err := s.ForNew(dir)
	if err != nil || !bytes.Equal(again, key) {
		t.Fatalf("second ForNew = %x, %v; want the same key", again, err)
	}
	existing, err := s.Existing(dir)
	if err != nil || !bytes.Equal(existing, key) {
		t.Fatalf("Existing = %x, %v; want the same key", existing, err)
	}
	if got := f.Calls()[n:]; len(got) != 0 {
		t.Fatalf("cached calls reached the Keychain: %v", got)
	}

	// A fresh Store (another process) loads the same key from the Keychain.
	other := dbkey.NewStore(f)
	if k, err := other.Existing(dir); err != nil || !bytes.Equal(k, key) {
		t.Fatalf("Existing in a new Store = %x, %v", k, err)
	}
}

func TestForNew_MacPendingWrittenFirst(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	f.FailNext("CreateSEKey", dbkey.ErrLocked)
	if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrLocked) {
		t.Fatalf("ForNew = %v, want ErrLocked", err)
	}
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("want the pending file written before CreateSEKey and no sidecar")
	}
	checkMode(t, dir, dbkey.PendingFile)
	// The next call recovers: no key behind the pending file, no database.
	if _, err := s.ForNew(dir); err != nil {
		t.Fatalf("ForNew after a failed mint: %v", err)
	}
	if !exists(t, dir, dbkey.SidecarFile) || exists(t, dir, dbkey.PendingFile) {
		t.Fatal("want a sidecar and no pending file")
	}
}

func TestForNew_DevWithoutEntitlement(t *testing.T) {
	dir := t.TempDir()
	key, err := newDevStore().ForNew(dir)
	if err != nil {
		t.Fatalf("ForNew: %v", err)
	}
	sc, err := dbkey.ReadSidecar(dir)
	if err != nil || sc.Kind != dbkey.KindDev {
		t.Fatalf("sidecar = %+v, %v; want kind dev", sc, err)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, dbkey.DevKeyFile))
	if err != nil || !bytes.Equal(onDisk, key) || len(key) != dbkey.KeyLen {
		t.Fatalf("dbkey.dev = %x, %v; want the %d-byte key", onDisk, err, dbkey.KeyLen)
	}
	for _, name := range []string{dbkey.SidecarFile, dbkey.DevKeyFile, dbkey.LockFile} {
		checkMode(t, dir, name)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		switch e.Name() {
		case dbkey.SidecarFile, dbkey.DevKeyFile, dbkey.LockFile:
		default:
			t.Fatalf("unexpected file %s", e.Name())
		}
	}
	if k, err := newDevStore().Existing(dir); err != nil || !bytes.Equal(k, key) {
		t.Fatalf("Existing in a new Store = %x, %v", k, err)
	}
}

func TestForNewWithoutAKeychainMakesADevKey(t *testing.T) {
	dir := t.TempDir()
	s := dbkey.NewStore(nil)
	key, err := s.ForNew(dir)
	if err != nil || len(key) != dbkey.KeyLen {
		t.Fatalf("ForNew = %d bytes, %v; want a key", len(key), err)
	}
	checkMode(t, dir, dbkey.DevKeyFile)
	if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.Kind != dbkey.KindDev {
		t.Fatalf("sidecar = %+v, %v; want kind dev", sc, err)
	}
	for name, again := range map[string]*dbkey.Store{"same store": s, "new store": dbkey.NewStore(nil)} {
		if got, err := again.ForNew(dir); err != nil || !bytes.Equal(got, key) {
			t.Errorf("%s: a second ForNew = %v; want the same key", name, err)
		}
	}
}

// A folder that came from a Mac to a platform with no Keychain. Its key can
// never load there: with no encrypted database that is a lost key; beside an
// encrypted one it stays the unentitled build's refusal and no file changes.
func TestForNewOnLinuxReplacesAMacSidecar(t *testing.T) {
	macFile := string(sidecarJSON(t, testKeyID, dbkey.KindMac))
	folders := map[string]map[string]string{
		"sidecar": {dbkey.SidecarFile: macFile, dbkey.RecoveryFile: "recovery"},
		// An encryption stopped on the Mac.
		"pending only":        {dbkey.PendingFile: macFile},
		"sidecar and pending": {dbkey.SidecarFile: macFile, dbkey.PendingFile: macFile},
	}
	for name, files := range folders {
		t.Run(name+", plaintext database", func(t *testing.T) {
			dir := t.TempDir()
			for file, data := range files {
				writeFile(t, dir, file, []byte(data))
			}
			writeFile(t, dir, "watchtower.db", plaintextPage)
			s := dbkey.NewStore(nil)
			s.SetNow(func() time.Time { return fixedNow })
			before := dirFiles(t, dir)
			if _, err := s.Existing(dir); err == nil {
				t.Fatal("Existing gave a key")
			}
			if after := dirFiles(t, dir); !maps.Equal(before, after) {
				t.Fatalf("a read changed the folder: %q -> %q", before, after)
			}
			key, err := s.ForNew(dir)
			if err != nil || len(key) != dbkey.KeyLen {
				t.Fatalf("ForNew = %d bytes, %v; want a new key", len(key), err)
			}
			after := dirFiles(t, dir)
			for file, data := range files {
				if file == dbkey.PendingFile {
					continue
				}
				if got := after[file+".stale-"+fixedStamp]; got != data {
					t.Errorf("%s set aside = %q, want %q", file, got, data)
				}
			}
			if exists(t, dir, dbkey.PendingFile) {
				t.Error("the Mac's pending key is still there")
			}
			if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.Kind != dbkey.KindDev || sc.KeyID == testKeyID {
				t.Fatalf("sidecar = %+v, %v; want a new dev key", sc, err)
			}
			if again, err := dbkey.NewStore(nil).Existing(dir); err != nil || !bytes.Equal(again, key) {
				t.Fatalf("Existing = %v; want the new key", err)
			}
		})
		for _, encrypted := range []string{"watchtower.db", "agentlog.db"} {
			t.Run(name+", encrypted "+encrypted, func(t *testing.T) {
				dir := t.TempDir()
				for file, data := range files {
					writeFile(t, dir, file, []byte(data))
				}
				writeFile(t, dir, "watchtower.db", plaintextPage)
				writeFile(t, dir, encrypted, encryptedPage)
				before := dirFiles(t, dir)
				s := dbkey.NewStore(nil)
				ask := map[string]func(string) ([]byte, error){"ForNew": s.ForNew}
				if encrypted == "watchtower.db" {
					ask["Existing"] = s.Existing
				}
				for what, fn := range ask {
					_, err := fn(dir)
					if !errors.Is(err, dbkey.ErrOtherPlatform) || !errors.Is(err, dbkey.ErrNoEntitlement) ||
						errors.Is(err, dbkey.ErrKeyMissing) {
						t.Errorf("%s = %v, want ErrOtherPlatform and no ErrKeyMissing", what, err)
					}
				}
				if after := dirFiles(t, dir); !maps.Equal(before, after) {
					t.Fatalf("dir changed: %q -> %q", before, after)
				}
			})
		}
	}
}

// An unentitled Mac build beside a Mac's key still reports the plain
// ErrNoEntitlement and changes no file: the signed app there can load it.
func TestForNewWithoutTheEntitlementKeepsAMacKey(t *testing.T) {
	for _, file := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
		t.Run(file, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, file, sidecarJSON(t, testKeyID, dbkey.KindMac))
			writeFile(t, dir, "watchtower.db", plaintextPage)
			before := dirFiles(t, dir)
			_, err := newDevStore().ForNew(dir)
			if !errors.Is(err, dbkey.ErrNoEntitlement) || errors.Is(err, dbkey.ErrOtherPlatform) {
				t.Errorf("ForNew = %v, want the plain ErrNoEntitlement", err)
			}
			if after := dirFiles(t, dir); !maps.Equal(before, after) {
				t.Fatalf("dir changed: %q -> %q", before, after)
			}
		})
	}
}

func TestForNew_TwoRacersOneKey(t *testing.T) {
	dir := t.TempDir()
	f := dbkeytest.NewFakeKeychain(group)
	stores := []*dbkey.Store{dbkey.NewStore(f), dbkey.NewStore(f)}
	keys := make([][]byte, len(stores))
	errs := make([]error, len(stores))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			keys[i], errs[i] = s.ForNew(dir)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racer %d: %v", i, err)
		}
	}
	if !bytes.Equal(keys[0], keys[1]) {
		t.Fatal("the racers got different keys")
	}
	if n := countOp(f, "CreateSEKey"); n != 1 {
		t.Fatalf("%d CreateSEKey calls, want 1", n)
	}
}

func TestForNew_TwoProcessesOneKey(t *testing.T) {
	dir := t.TempDir()
	type proc struct {
		cmd  *exec.Cmd
		out  bytes.Buffer
		errb bytes.Buffer
		wait func() error
	}
	procs := make([]*proc, 2)
	for i := range procs {
		p := &proc{cmd: exec.Command(os.Args[0], "-test.run=^$")}
		p.cmd.Env = append(os.Environ(), helperDirEnv+"="+dir)
		p.cmd.Stdout = &p.out
		p.cmd.Stderr = &p.errb
		p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- p.cmd.Wait() }()
		var once sync.Once
		var waitErr error
		p.wait = func() error {
			once.Do(func() { waitErr = <-done })
			return waitErr
		}
		pid := p.cmd.Process.Pid
		t.Cleanup(func() {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = p.wait()
		})
		procs[i] = p
	}
	var sums []string
	for i, p := range procs {
		if err := p.wait(); err != nil {
			t.Fatalf("helper %d: %v\n%s", i, err, p.errb.String())
		}
		sums = append(sums, strings.TrimSpace(p.out.String()))
	}
	if len(sums[0]) != 64 || sums[0] != sums[1] {
		t.Fatalf("helpers printed %q and %q, want one key's SHA-256", sums[0], sums[1])
	}
	key, err := newDevStore().Existing(dir)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(key); hex.EncodeToString(sum[:]) != sums[0] {
		t.Fatal("the helpers' key is not the workspace's key")
	}
}

func TestForNew_LockTimeout(t *testing.T) {
	dir := t.TempDir()
	lf, err := os.OpenFile(filepath.Join(dir, dbkey.LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lf.Close() })
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	s, f := newMacStore(t)
	s.SetLockWait(50 * time.Millisecond)
	if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrCreateBusy) {
		t.Fatalf("ForNew under a held lock = %v, want ErrCreateBusy", err)
	}
	if _, err := s.Mint(dir); !errors.Is(err, dbkey.ErrCreateBusy) {
		t.Fatalf("Mint under a held lock = %v, want ErrCreateBusy", err)
	}
	if len(f.Calls()) != 0 || exists(t, dir, dbkey.PendingFile) {
		t.Fatal("a call that never got the lock did work")
	}
}

func TestMint_PendingThenCommit(t *testing.T) {
	dir := t.TempDir()
	s, _ := newMacStore(t)
	p, err := s.Mint(dir)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
		t.Fatal("before Commit: want the pending file only")
	}
	if len(p.Key()) != dbkey.KeyLen || p.Sidecar().Kind != dbkey.KindMac {
		t.Fatalf("pending key %d bytes, sidecar %+v", len(p.Key()), p.Sidecar())
	}
	if err := p.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if exists(t, dir, dbkey.PendingFile) {
		t.Fatal("Commit left the pending file")
	}
	sc, err := dbkey.ReadSidecar(dir)
	if err != nil || sc != p.Sidecar() {
		t.Fatalf("sidecar = %+v, %v; want %+v", sc, err, p.Sidecar())
	}
	if k, err := dbkey.NewStore(nil).Existing(dir); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("Existing without a Keychain = %x, %v", k, err)
	}
	if k, err := s.Existing(dir); err != nil || !bytes.Equal(k, p.Key()) {
		t.Fatalf("Existing = %x, %v; want the minted key", k, err)
	}
	if _, err := s.Mint(dir); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("Mint over a sidecar = %v, want fs.ErrExist", err)
	}
}

// --- crash recovery ---

func TestRecover_CrashStates(t *testing.T) {
	const pendingID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tag := dbkey.SETagPrefix + pendingID

	t.Run("pending only", func(t *testing.T) {
		dir := t.TempDir()
		s, _ := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		if _, err := s.ForNew(dir); err != nil {
			t.Fatalf("ForNew: %v", err)
		}
		sc, _ := dbkey.ReadSidecar(dir)
		if sc.KeyID == pendingID || exists(t, dir, dbkey.PendingFile) {
			t.Fatalf("want a fresh key and no pending file, sidecar %+v", sc)
		}
	})

	t.Run("pending and SE key", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		if err := f.CreateSEKey(group, tag); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ForNew(dir); err != nil {
			t.Fatalf("ForNew: %v", err)
		}
		if countOp(f, "DeleteSEKey") != 1 {
			t.Fatalf("want the leftover SE key deleted: %v", f.Calls())
		}
		if err := f.CreateSEKey(group, tag); err != nil {
			t.Fatalf("the leftover SE key is still there: %v", err)
		}
		sc, _ := dbkey.ReadSidecar(dir)
		if sc.KeyID == pendingID {
			t.Fatal("want a fresh key")
		}
	})

	t.Run("pending, SE key and wrapped item are promoted", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		want := seedMacItems(t, f, pendingID, dbkey.KeyLen)
		n := len(f.Calls())
		key, err := s.ForNew(dir)
		if err != nil || !bytes.Equal(key, want) {
			t.Fatalf("ForNew = %x, %v; want the pending key", key, err)
		}
		sc, _ := dbkey.ReadSidecar(dir)
		if sc.KeyID != pendingID || exists(t, dir, dbkey.PendingFile) {
			t.Fatalf("sidecar %+v; want the pending key id and no pending file", sc)
		}
		requireNoChanges(t, f, n)
	})

	t.Run("pending with an encrypted database and the key gone", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		writeFile(t, dir, "watchtower.db", encryptedPage)
		if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("ForNew = %v, want ErrKeyMissing", err)
		}
		requireNoChanges(t, f, 0)
		if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("want the pending file kept and no sidecar")
		}
	})

	t.Run("dev pending and key file are promoted", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindDev))
		want := bytes.Repeat([]byte{3}, dbkey.KeyLen)
		writeFile(t, dir, dbkey.DevKeyFile, want)
		key, err := newDevStore().ForNew(dir)
		if err != nil || !bytes.Equal(key, want) {
			t.Fatalf("ForNew = %x, %v; want the pending dev key", key, err)
		}
		if sc, _ := dbkey.ReadSidecar(dir); sc.KeyID != pendingID {
			t.Fatalf("sidecar %+v, want the pending key id", sc)
		}
	})

	t.Run("dev pending without a key file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindDev))
		key, err := newDevStore().ForNew(dir)
		if err != nil || len(key) != dbkey.KeyLen {
			t.Fatalf("ForNew = %x, %v", key, err)
		}
		sc, _ := dbkey.ReadSidecar(dir)
		if sc.KeyID == pendingID || sc.Kind != dbkey.KindDev || exists(t, dir, dbkey.PendingFile) {
			t.Fatalf("sidecar %+v; want a fresh dev key", sc)
		}
	})

	t.Run("locked", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		seedMacItems(t, f, pendingID, dbkey.KeyLen)
		n := len(f.Calls())
		f.Fail("GetWrapped", dbkey.ErrLocked)
		if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("ForNew = %v, want ErrLocked", err)
		}
		for _, c := range f.Calls()[n:] {
			if name, _, _ := strings.Cut(c, ":"); name != "AccessGroup" && name != "GetWrapped" {
				t.Fatalf("unexpected call %s", c)
			}
		}
		if !exists(t, dir, dbkey.PendingFile) || exists(t, dir, dbkey.SidecarFile) {
			t.Fatal("want the pending file kept and no sidecar")
		}
	})

	t.Run("no entitlement", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, pendingID, dbkey.KindMac))
		if _, err := newDevStore().ForNew(dir); !errors.Is(err, dbkey.ErrNoEntitlement) {
			t.Fatalf("ForNew = %v, want ErrNoEntitlement", err)
		}
		for _, name := range []string{dbkey.DevKeyFile, dbkey.SidecarFile} {
			if exists(t, dir, name) {
				t.Fatalf("%s written on a mac workspace", name)
			}
		}
		if !exists(t, dir, dbkey.PendingFile) {
			t.Fatal("the pending file is gone")
		}
	})
}

// --- stale sidecar ---

func TestForNew_StaleSidecarWithoutFiles(t *testing.T) {
	cases := map[string][]byte{
		"key missing": sidecarJSON(t, testKeyID, dbkey.KindMac),
		"corrupt":     []byte(`{"format":`),
	}
	for name, sidecar := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s, _ := newMacStore(t)
			writeFile(t, dir, dbkey.SidecarFile, sidecar)
			writeFile(t, dir, dbkey.RecoveryFile, []byte("recovery"))
			key, err := s.ForNew(dir)
			if err != nil || len(key) != dbkey.KeyLen {
				t.Fatalf("ForNew = %x, %v", key, err)
			}
			setAside, err := os.ReadFile(filepath.Join(dir, dbkey.SidecarFile+".stale-"+fixedStamp))
			if err != nil || !bytes.Equal(setAside, sidecar) {
				t.Fatalf("set-aside sidecar = %q, %v", setAside, err)
			}
			if !exists(t, dir, dbkey.RecoveryFile+".stale-"+fixedStamp) || exists(t, dir, dbkey.RecoveryFile) {
				t.Fatal("want the recovery file set aside with the same stamp")
			}
			sc, err := dbkey.ReadSidecar(dir)
			if err != nil || sc.KeyID == testKeyID {
				t.Fatalf("sidecar = %+v, %v; want a fresh key", sc, err)
			}
		})
	}
}

// A key that is gone, or a damaged sidecar, beside an encrypted database of
// either name: refused, and nothing in the folder changes.
func TestForNewRefusesBesideAnEncryptedDatabase(t *testing.T) {
	devKey := strings.Repeat("k", dbkey.KeyLen)
	cases := []struct {
		name  string
		dev   bool
		files map[string]string // the key files
	}{
		{"mac key missing", false, map[string]string{
			dbkey.SidecarFile: string(sidecarJSON(t, testKeyID, dbkey.KindMac)),
		}},
		{"mac corrupt", false, map[string]string{dbkey.SidecarFile: `{"format":`}},
		{"mac no sidecar", false, nil},
		{"dev key missing", true, map[string]string{
			dbkey.SidecarFile: string(sidecarJSON(t, testKeyID, dbkey.KindDev)),
		}},
		{"dev corrupt", true, map[string]string{
			dbkey.SidecarFile: `{"format":`,
			dbkey.DevKeyFile:  devKey,
		}},
		// The key file may be the encrypted database's last copy of its key.
		{"dev no sidecar", true, map[string]string{dbkey.DevKeyFile: devKey}},
	}
	for _, name := range []string{"watchtower.db", "agentlog.db"} {
		for _, tc := range cases {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				s, f := newMacStore(t)
				if tc.dev {
					s = newDevStore()
				}
				for file, data := range tc.files {
					writeFile(t, dir, file, []byte(data))
				}
				if name == "agentlog.db" {
					writeFile(t, dir, "watchtower.db", plaintextPage)
				}
				writeFile(t, dir, name, encryptedPage)
				before := dirFiles(t, dir)
				if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
					t.Errorf("ForNew = %v, want ErrKeyMissing", err)
				}
				requireNoChanges(t, f, 0)
				if after := dirFiles(t, dir); !maps.Equal(before, after) {
					t.Fatalf("dir changed: %q -> %q", before, after)
				}
			})
		}
	}
}

// A damaged dbkey.json beside a pending key: the pending key is looked at
// before any file moves.
func TestForNewResolvesThePendingKeyBeforeSettingFilesAside(t *testing.T) {
	const damaged = `{"format":`
	t.Run("a usable dev key is used", func(t *testing.T) {
		dir := t.TempDir()
		want := bytes.Repeat([]byte{3}, dbkey.KeyLen)
		writeFile(t, dir, dbkey.SidecarFile, []byte(damaged))
		writeFile(t, dir, dbkey.RecoveryFile, []byte("recovery"))
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
		writeFile(t, dir, dbkey.DevKeyFile, want)
		writeFile(t, dir, "watchtower.db", plaintextPage)
		s := newDevStore()
		key, err := s.ForNew(dir)
		if err != nil || !bytes.Equal(key, want) {
			t.Fatalf("ForNew = %v; want the pending key", err)
		}
		if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.KeyID != testKeyID {
			t.Fatalf("sidecar = %+v, %v; want the pending key's", sc, err)
		}
		if again, err := s.Existing(dir); err != nil || !bytes.Equal(again, want) {
			t.Fatalf("Existing = %v; want the pending key", err)
		}
		after := dirFiles(t, dir)
		for name, data := range map[string]string{dbkey.SidecarFile: damaged, dbkey.RecoveryFile: "recovery"} {
			if got := after[name+".stale-"+fixedStamp]; got != data {
				t.Errorf("%s set aside = %q, want %q", name, got, data)
			}
		}
	})
	t.Run("a damaged dev key is replaced", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, dbkey.SidecarFile, []byte(damaged))
		writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
		writeFile(t, dir, dbkey.DevKeyFile, []byte("short"))
		key, err := newDevStore().ForNew(dir)
		if err != nil || len(key) != dbkey.KeyLen {
			t.Fatalf("ForNew = %d bytes, %v; want a new key", len(key), err)
		}
		if got := dirFiles(t, dir)[dbkey.DevKeyFile+".stale-"+fixedStamp]; got != "short" {
			t.Fatalf("dbkey.dev set aside = %q", got)
		}
	})
	for op, cause := range map[string]error{
		"GetWrapped": dbkey.ErrLocked,
		"Unwrap":     &dbkey.OSStatusError{Op: "find SE key", Status: -25291},
	} {
		t.Run("a failing "+op+" changes nothing", func(t *testing.T) {
			dir := t.TempDir()
			s, f := newMacStore(t)
			seedMacItems(t, f, testKeyID, dbkey.KeyLen)
			writeFile(t, dir, dbkey.SidecarFile, []byte(damaged))
			writeFile(t, dir, dbkey.RecoveryFile, []byte("recovery"))
			writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
			writeFile(t, dir, "watchtower.db", plaintextPage)
			from := len(f.Calls())
			f.Fail(op, cause)
			before := dirFiles(t, dir)
			if _, err := s.ForNew(dir); !errors.Is(err, cause) || errors.Is(err, dbkey.ErrKeyMissing) {
				t.Errorf("ForNew = %v, want %v", err, cause)
			}
			requireNoChanges(t, f, from)
			if after := dirFiles(t, dir); !maps.Equal(before, after) {
				t.Fatalf("dir changed: %q -> %q", before, after)
			}
		})
	}
}

// F10: with no encrypted database a lost key blocks nothing. The old key
// files are set aside, a new key is made, the database is not touched.
func TestForNewReplacesALostKeyBesideAPlaintextDatabase(t *testing.T) {
	macStore := func(t *testing.T) *dbkey.Store {
		s, _ := newMacStore(t)
		return s
	}
	devStore := func(*testing.T) *dbkey.Store { return newDevStore() }
	databases := map[string]string{
		"watchtower.db":     string(plaintextPage),
		"agentlog.db":       string(plaintextPage),
		"watchtower.db-wal": "wal",
	}
	cases := []struct {
		name  string
		store func(t *testing.T) *dbkey.Store
		files map[string]string // the old key files
	}{
		{"mac key missing", macStore, map[string]string{
			dbkey.SidecarFile:  string(sidecarJSON(t, testKeyID, dbkey.KindMac)),
			dbkey.RecoveryFile: "recovery",
		}},
		{"dev key missing", devStore, map[string]string{
			dbkey.SidecarFile: string(sidecarJSON(t, testKeyID, dbkey.KindDev)),
		}},
		{"sidecar damaged", devStore, map[string]string{
			dbkey.SidecarFile: `{"format":`,
			dbkey.DevKeyFile:  strings.Repeat("k", dbkey.KeyLen),
		}},
		{"dev key file damaged", devStore, map[string]string{
			dbkey.SidecarFile: string(sidecarJSON(t, testKeyID, dbkey.KindDev)),
			dbkey.DevKeyFile:  "short",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range tc.files {
				writeFile(t, dir, name, []byte(data))
			}
			for name, data := range databases {
				writeFile(t, dir, name, []byte(data))
			}
			s := tc.store(t)
			key, err := s.ForNew(dir)
			if err != nil || len(key) != dbkey.KeyLen {
				t.Fatalf("ForNew = %d bytes, %v; want a new key", len(key), err)
			}
			after := dirFiles(t, dir)
			for name, data := range tc.files {
				if got := after[name+".stale-"+fixedStamp]; got != data {
					t.Errorf("%s set aside = %q, want %q", name, got, data)
				}
			}
			for name, data := range databases {
				if after[name] != data {
					t.Errorf("%s changed", name)
				}
			}
			if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.KeyID == testKeyID {
				t.Fatalf("sidecar = %+v, %v; want a fresh key", sc, err)
			}
			if again, err := s.Existing(dir); err != nil || !bytes.Equal(again, key) {
				t.Fatalf("Existing = %v; want the new key", err)
			}
		})
	}
}

// F10: a key that may still be good is never replaced.
func TestForNewKeepsTheKeyFilesWhenTheKeychainIsLocked(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
	writeFile(t, dir, dbkey.RecoveryFile, []byte("recovery"))
	writeFile(t, dir, "watchtower.db", plaintextPage)
	f.Fail("GetWrapped", dbkey.ErrLocked)
	before := dirFiles(t, dir)
	if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrLocked) {
		t.Fatalf("ForNew = %v, want ErrLocked", err)
	}
	requireNoChanges(t, f, 0)
	if after := dirFiles(t, dir); !maps.Equal(before, after) {
		t.Fatalf("dir changed: %q -> %q", before, after)
	}
}

// A pending key that loads is the workspace's key, with no sidecar or beside
// one whose key is lost.
func TestForNewUsesThePendingKeyBesideAPlaintextDatabase(t *testing.T) {
	lostID := strings.Repeat("d", 32)
	for _, lostSidecar := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost sidecar %v", lostSidecar), func(t *testing.T) {
			dir := t.TempDir()
			s, f := newMacStore(t)
			want := seedMacItems(t, f, testKeyID, dbkey.KeyLen)
			writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
			writeFile(t, dir, "watchtower.db", plaintextPage)
			if lostSidecar {
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, lostID, dbkey.KindMac))
			}
			from := len(f.Calls())
			key, err := s.ForNew(dir)
			if err != nil || !bytes.Equal(key, want) {
				t.Fatalf("ForNew = %v; want the pending key", err)
			}
			requireNoChanges(t, f, from)
			if sc, err := dbkey.ReadSidecar(dir); err != nil || sc.KeyID != testKeyID {
				t.Fatalf("sidecar = %+v, %v; want the pending key's", sc, err)
			}
		})
	}
}

// dirFiles is dir's files and their content, dbkey.lock left out.
func dirFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, name := range dirNames(t, dir) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	return files
}

// An encrypted watchtower.db with no sidecar and no pending file lost its
// key: ForNew must not mint a new one beside it (B2).
func TestForNew_EncryptedDatabaseWithoutSidecarRefuses(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	writeFile(t, dir, "watchtower.db", encryptedPage)
	before := dirNames(t, dir)
	if _, err := s.ForNew(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
		t.Fatalf("ForNew = %v, want ErrKeyMissing", err)
	}
	// dbkey.lock is the lock ForNew takes, not key material.
	if after := dirNames(t, dir); !slices.Equal(before, after) {
		t.Fatalf("dir changed: %v -> %v", before, after)
	}
	requireNoChanges(t, f, 0)
	if names, err := f.ListWrapped(group); err != nil || len(names) != 0 {
		t.Fatalf("Keychain items %v, %v; want none", names, err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Name() != dbkey.LockFile {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestForNew_StaleSidecarOtherErrorsLeaveIt(t *testing.T) {
	cases := []struct {
		name  string
		store func(t *testing.T) *dbkey.Store
		want  error
	}{
		{"locked", func(t *testing.T) *dbkey.Store {
			s, f := newMacStore(t)
			f.Fail("GetWrapped", dbkey.ErrLocked)
			return s
		}, dbkey.ErrLocked},
		{"no entitlement", func(*testing.T) *dbkey.Store { return newDevStore() }, dbkey.ErrNoEntitlement},
		{"os status", func(t *testing.T) *dbkey.Store {
			s, f := newMacStore(t)
			f.Fail("GetWrapped", &dbkey.OSStatusError{Op: "GetWrapped", Status: -25291})
			return s
		}, dbkey.ErrKeychain},
		// The blob is there but the SE key lookup fails: a Keychain fault,
		// not key loss, so the sidecar stays.
		{"unwrap os status", func(t *testing.T) *dbkey.Store {
			s, f := newMacStore(t)
			seedMacItems(t, f, testKeyID, dbkey.KeyLen)
			f.Fail("Unwrap", &dbkey.OSStatusError{Op: "find SE key", Status: -25291})
			return s
		}, dbkey.ErrKeychain},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
			_, err := tc.store(t).ForNew(dir)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ForNew = %v, want %v", err, tc.want)
			}
			if errors.Is(err, dbkey.ErrKeyMissing) {
				t.Fatalf("ForNew = %v: read as key loss", err)
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if e.Name() != dbkey.SidecarFile && e.Name() != dbkey.LockFile {
					t.Fatalf("unexpected file %s", e.Name())
				}
			}
		})
	}

	// The positive side: a blob the SE key rejects is key loss, so with no
	// database the sidecar is set aside and a fresh key minted.
	t.Run("unwrap rejected without a database", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		sidecar := sidecarJSON(t, testKeyID, dbkey.KindMac)
		writeFile(t, dir, dbkey.SidecarFile, sidecar)
		seedMacItems(t, f, testKeyID, dbkey.KeyLen)
		tag := dbkey.SETagPrefix + testKeyID
		if err := f.DeleteSEKey(group, tag); err != nil {
			t.Fatal(err)
		}
		if err := f.CreateSEKey(group, tag); err != nil { // another SE key: the blob no longer opens
			t.Fatal(err)
		}
		key, err := s.ForNew(dir)
		if err != nil || len(key) != dbkey.KeyLen {
			t.Fatalf("ForNew = %x, %v", key, err)
		}
		setAside, err := os.ReadFile(filepath.Join(dir, dbkey.SidecarFile+".stale-"+fixedStamp))
		if err != nil || !bytes.Equal(setAside, sidecar) {
			t.Fatalf("set-aside sidecar = %q, %v", setAside, err)
		}
		sc, err := dbkey.ReadSidecar(dir)
		if err != nil || sc.KeyID == testKeyID {
			t.Fatalf("sidecar = %+v, %v; want a fresh key", sc, err)
		}
	})
}

// --- Existing ---

func TestExisting_Errors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store
		want  error
		check func(t *testing.T, f *dbkeytest.FakeKeychain, err error)
	}{
		{name: "no sidecar", want: dbkey.ErrKeyMissing,
			setup: func(_ *testing.T, _ string, f *dbkeytest.FakeKeychain) *dbkey.Store { return dbkey.NewStore(f) }},
		{name: "corrupt sidecar", want: dbkey.ErrSidecarCorrupt,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				writeFile(t, dir, dbkey.SidecarFile, []byte("{"))
				return dbkey.NewStore(f)
			}},
		{name: "access group fails", want: dbkey.ErrNoEntitlement,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("AccessGroup", &dbkey.OSStatusError{Op: "AccessGroup", Status: -34018})
				return dbkey.NewStore(f)
			},
			check: func(t *testing.T, f *dbkeytest.FakeKeychain, _ error) {
				calls := f.Calls()
				if last := calls[len(calls)-1]; last != "AccessGroup" || countOp(f, "GetWrapped") != 0 {
					t.Fatalf("calls after AccessGroup failed: %v", calls)
				}
			}},
		{name: "get wrapped locked", want: dbkey.ErrLocked,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("GetWrapped", dbkey.ErrLocked)
				return dbkey.NewStore(f)
			}},
		{name: "get wrapped missing", want: dbkey.ErrKeyMissing,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
				return dbkey.NewStore(f)
			}},
		{name: "unwrap rejected", want: dbkey.ErrKeyMissing,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("Unwrap", fmt.Errorf("%w: %w", dbkey.ErrUnwrapRejected, &dbkey.OSStatusError{Op: "unwrap", Status: -50}))
				return dbkey.NewStore(f)
			}},
		// Any other Unwrap failure (here the SE key lookup) is a Keychain
		// error, never key loss: only a rejected blob offers Start fresh.
		{name: "unwrap os status", want: dbkey.ErrKeychain,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("Unwrap", &dbkey.OSStatusError{Op: "find SE key", Status: -25291})
				return dbkey.NewStore(f)
			},
			check: func(t *testing.T, _ *dbkeytest.FakeKeychain, err error) {
				var st *dbkey.OSStatusError
				if errors.Is(err, dbkey.ErrKeyMissing) || !errors.As(err, &st) || st.Status != -25291 {
					t.Fatalf("want the OSStatusError carried and no key loss, got %v", err)
				}
			}},
		{name: "unwrap unknown error", want: dbkey.ErrKeychain,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("Unwrap", errors.New("something unexpected"))
				return dbkey.NewStore(f)
			},
			check: func(t *testing.T, _ *dbkeytest.FakeKeychain, err error) {
				if errors.Is(err, dbkey.ErrKeyMissing) {
					t.Fatalf("an unknown error reads as key loss: %v", err)
				}
			}},
		{name: "SE key wiped", want: dbkey.ErrKeyMissing,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				if err := f.DeleteSEKey(group, dbkey.SETagPrefix+testKeyID); err != nil {
					t.Fatal(err)
				}
				return dbkey.NewStore(f)
			}},
		{name: "unwrap locked", want: dbkey.ErrLocked,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("Unwrap", dbkey.ErrLocked)
				return dbkey.NewStore(f)
			}},
		{name: "os status", want: dbkey.ErrKeychain,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				seedMac(t, f, dir, testKeyID)
				f.Fail("GetWrapped", &dbkey.OSStatusError{Op: "GetWrapped", Status: -25291})
				return dbkey.NewStore(f)
			},
			check: func(t *testing.T, _ *dbkeytest.FakeKeychain, err error) {
				var st *dbkey.OSStatusError
				if !errors.As(err, &st) || st.Status != -25291 {
					t.Fatalf("want the OSStatusError carried, got %v", err)
				}
			}},
		{name: "31-byte key", want: dbkey.ErrKeychain,
			setup: func(t *testing.T, dir string, f *dbkeytest.FakeKeychain) *dbkey.Store {
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
				seedMacItems(t, f, testKeyID, dbkey.KeyLen-1)
				return dbkey.NewStore(f)
			},
			check: func(t *testing.T, _ *dbkeytest.FakeKeychain, err error) {
				if errors.Is(err, dbkey.ErrKeyMissing) {
					t.Fatalf("a short key is not key loss: %v", err)
				}
			}},
		{name: "dev key wrong size", want: dbkey.ErrSidecarCorrupt,
			setup: func(t *testing.T, dir string, _ *dbkeytest.FakeKeychain) *dbkey.Store {
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
				writeFile(t, dir, dbkey.DevKeyFile, make([]byte, 31))
				return newDevStore()
			}},
		{name: "dev key file missing", want: dbkey.ErrKeyMissing,
			setup: func(t *testing.T, dir string, _ *dbkeytest.FakeKeychain) *dbkey.Store {
				writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
				return newDevStore()
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f := dbkeytest.NewFakeKeychain(group)
			s := tc.setup(t, dir, f)
			key, err := s.Existing(dir)
			if !errors.Is(err, tc.want) || key != nil {
				t.Fatalf("Existing = %x, %v; want %v", key, err, tc.want)
			}
			if tc.check != nil {
				tc.check(t, f, err)
			}
		})
	}
}

func TestExisting_ErrorsAreNotCached(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	want := seedMac(t, f, dir, testKeyID)
	f.FailNext("GetWrapped", dbkey.ErrLocked)
	if _, err := s.Existing(dir); !errors.Is(err, dbkey.ErrLocked) {
		t.Fatalf("first Existing = %v, want ErrLocked", err)
	}
	if k, err := s.Existing(dir); err != nil || !bytes.Equal(k, want) {
		t.Fatalf("second Existing = %x, %v; want the key", k, err)
	}
}

func TestExisting_ReturnsCopies(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	want := seedMac(t, f, dir, testKeyID)
	first, err := s.Existing(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range first {
		first[i] ^= 0xff
	}
	second, err := s.Existing(dir)
	if err != nil || !bytes.Equal(second, want) {
		t.Fatalf("second Existing = %x, %v; want %x", second, err, want)
	}
}

func TestExisting_MacSidecarWithoutKeychain(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
	if _, err := dbkey.NewStore(nil).Existing(dir); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("Existing = %v, want ErrNoEntitlement", err)
	}
}

// --- Status ---

func TestStatus_NeverCarriesKey(t *testing.T) {
	var walk func(t reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Slice, reflect.Array:
			if typ.Elem().Kind() == reflect.Uint8 {
				t.Fatalf("%s is a byte %s", path, typ.Kind())
			}
			walk(typ.Elem(), path+"[]")
		case reflect.Struct:
			for i := range typ.NumField() {
				walk(typ.Field(i).Type, path+"."+typ.Field(i).Name)
			}
		case reflect.Pointer, reflect.Map:
			walk(typ.Elem(), path)
		default:
		}
	}
	walk(reflect.TypeFor[dbkey.Status](), "Status")

	cases := []struct {
		name     string
		setup    func(t *testing.T, dir string) *dbkey.Store
		kind     string
		keychain string
	}{
		{"ok", func(t *testing.T, dir string) *dbkey.Store {
			s, f := newMacStore(t)
			seedMac(t, f, dir, testKeyID)
			return s
		}, "mac", "ok"},
		{"locked", func(t *testing.T, dir string) *dbkey.Store {
			s, f := newMacStore(t)
			seedMac(t, f, dir, testKeyID)
			f.Fail("GetWrapped", dbkey.ErrLocked)
			return s
		}, "mac", "locked"},
		{"missing", func(t *testing.T, dir string) *dbkey.Store {
			s, _ := newMacStore(t)
			writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
			return s
		}, "mac", "missing"},
		{"no entitlement", func(t *testing.T, dir string) *dbkey.Store {
			writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
			return newDevStore()
		}, "mac", "no_entitlement"},
		{"unsupported", func(*testing.T, string) *dbkey.Store { return dbkey.NewStore(nil) }, "none", "unsupported"},
		{"corrupt", func(t *testing.T, dir string) *dbkey.Store {
			s, _ := newMacStore(t)
			writeFile(t, dir, dbkey.SidecarFile, []byte("{"))
			return s
		}, "none", "corrupt"},
		{"error", func(t *testing.T, dir string) *dbkey.Store {
			s, f := newMacStore(t)
			seedMac(t, f, dir, testKeyID)
			f.Fail("GetWrapped", &dbkey.OSStatusError{Op: "GetWrapped", Status: -25291})
			return s
		}, "mac", "error"},
		{"dev ok", func(t *testing.T, dir string) *dbkey.Store {
			writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, testKeyID, dbkey.KindDev))
			writeFile(t, dir, dbkey.DevKeyFile, make([]byte, dbkey.KeyLen))
			return newDevStore()
		}, "dev", "ok"},
		{"no sidecar", func(t *testing.T, _ string) *dbkey.Store {
			s, _ := newMacStore(t)
			return s
		}, "none", "ok"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st := tc.setup(t, dir).Status(dir)
			if st.Kind != tc.kind || st.Keychain != tc.keychain {
				t.Fatalf("Status = %+v, want kind %s, keychain %s", st, tc.kind, tc.keychain)
			}
			if tc.kind != "none" && (st.KeyID != testKeyID || st.CreatedAt != "2026-12-01T00:00:00Z") {
				t.Fatalf("Status = %+v, want the sidecar's id and time", st)
			}
		})
	}
}

func TestStatus_OtherKeys(t *testing.T) {
	const (
		setAsideID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		staleID    = "cccccccccccccccccccccccccccccccc"
		strayID    = "11111111111111111111111111111111"
		pendingID  = "dddddddddddddddddddddddddddddddd"
	)
	dir := t.TempDir()
	s, f := newMacStore(t)
	seedMac(t, f, dir, testKeyID)
	for _, id := range []string{setAsideID, staleID, strayID, pendingID} {
		seedMacItems(t, f, id, dbkey.KeyLen)
	}
	writeFile(t, dir, dbkey.SidecarFile+".unreadable-"+fixedStamp, sidecarJSON(t, setAsideID, dbkey.KindMac))
	writeFile(t, dir, dbkey.SidecarFile+".stale-"+fixedStamp, sidecarJSON(t, staleID, dbkey.KindMac))
	writeFile(t, dir, dbkey.PendingFile+".unreadable-"+fixedStamp, sidecarJSON(t, pendingID, dbkey.KindMac))
	n := len(f.Calls())

	st := s.Status(dir)
	want := []dbkey.OtherKey{{KeyID: strayID}, {KeyID: setAsideID, SetAside: true}, {KeyID: staleID, SetAside: true},
		{KeyID: pendingID, SetAside: true}}
	if !slices.Equal(st.OtherKeys, want) || st.Keychain != "ok" {
		t.Fatalf("Status = %+v, want other keys %+v and keychain ok", st, want)
	}
	for _, c := range f.Calls()[n:] {
		for _, id := range []string{setAsideID, staleID, strayID, pendingID} {
			if strings.HasSuffix(c, id) {
				t.Fatalf("Status touched another key: %s", c)
			}
		}
	}

	f.Fail("ListWrapped", &dbkey.OSStatusError{Op: "ListWrapped", Status: -25291})
	st = s.Status(dir)
	if len(st.OtherKeys) != 0 || st.Keychain != "ok" {
		t.Fatalf("Status with ListWrapped failing = %+v, want no other keys and keychain ok", st)
	}
}

func TestStatus_PendingKeyIsNotOther(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	writeFile(t, dir, dbkey.PendingFile, sidecarJSON(t, testKeyID, dbkey.KindMac))
	seedMacItems(t, f, testKeyID, dbkey.KeyLen)
	if st := s.Status(dir); len(st.OtherKeys) != 0 || st.Kind != "none" {
		t.Fatalf("Status = %+v, want the pending key left out of other keys", st)
	}
}

// TestExisting_ConcurrentOnOneStore: the daemon opens watchtower.db and
// agentlog.db at once on one Store. Concurrent cache misses and hits must
// never hand out a zeroed or torn key.
func TestExisting_ConcurrentOnOneStore(t *testing.T) {
	for round := range 20 {
		dir := t.TempDir()
		f := dbkeytest.NewFakeKeychain(group)
		want := seedMac(t, f, dir, testKeyID)
		s := dbkey.NewStore(&slowKeychain{FakeKeychain: f})
		// Each caller loops, so cache hits interleave with the late misses
		// that store the same key again.
		const callers, calls = 16, 50
		bad := make([]string, callers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range calls {
					k, err := s.Existing(dir)
					if err != nil || !bytes.Equal(k, want) {
						bad[i] = fmt.Sprintf("Existing = %x, %v", k, err)
						return
					}
				}
			}()
		}
		close(start)
		wg.Wait()
		for i, b := range bad {
			if b != "" {
				t.Fatalf("round %d, caller %d: %s; want %x", round, i, b, want)
			}
		}
	}
}

// slowKeychain spreads the cache misses in time, so they land while other
// callers are reading the cached key.
type slowKeychain struct {
	*dbkeytest.FakeKeychain
	n atomic.Int64
}

func (k *slowKeychain) GetWrapped(group, account string) ([]byte, error) {
	time.Sleep(time.Duration(k.n.Add(1)%8) * 100 * time.Microsecond)
	return k.FakeKeychain.GetWrapped(group, account)
}

func TestExisting_CacheKeyIsAbsolute(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	want := seedMac(t, f, dir, testKeyID)
	if _, err := s.Existing(dir); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(dir))
	n := len(f.Calls())
	if k, err := s.Existing(filepath.Base(dir)); err != nil || !bytes.Equal(k, want) {
		t.Fatalf("Existing by a relative path = %x, %v", k, err)
	}
	if got := f.Calls()[n:]; len(got) != 0 {
		t.Fatalf("a relative spelling missed the cache: %v", got)
	}
}

func TestForNew_StaleDevSidecarKeepsItsKeyFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, dbkey.SidecarFile, []byte(`{"format":`))
	old := bytes.Repeat([]byte{9}, dbkey.KeyLen)
	writeFile(t, dir, dbkey.DevKeyFile, old)
	key, err := newDevStore().ForNew(dir)
	if err != nil || bytes.Equal(key, old) {
		t.Fatalf("ForNew = %x, %v; want a fresh key", key, err)
	}
	stamp := fixedNow.UTC().Format(dbkey.SetAsideStampLayout)
	kept, err := os.ReadFile(filepath.Join(dir, dbkey.DevKeyFile+".stale-"+stamp))
	if err != nil || !bytes.Equal(kept, old) {
		t.Fatalf("set-aside dev key = %x, %v; want the old key", kept, err)
	}
}

func TestSetAsideName(t *testing.T) {
	for name, want := range map[string]string{
		"watchtower.db":     "watchtower.db.unreadable-S",
		"watchtower.db-wal": "watchtower.db.unreadable-S-wal",
		"watchtower.db-shm": "watchtower.db.unreadable-S-shm",
		"agentlog.db-wal":   "agentlog.db.unreadable-S-wal",
		dbkey.SidecarFile:   dbkey.SidecarFile + ".unreadable-S",
		dbkey.RecoveryFile:  dbkey.RecoveryFile + ".unreadable-S",
		dbkey.PendingFile:   dbkey.PendingFile + ".unreadable-S",
	} {
		if got := dbkey.SetAsideName(name, "S"); got != want {
			t.Errorf("SetAsideName(%q) = %q, want %q", name, got, want)
		}
	}
}
