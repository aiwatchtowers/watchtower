package dbkey_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
)

// Environment of the two-process unlock helper (TestUnlock_TwoProcesses).
const (
	unlockHelperDirEnv    = "DBKEY_TEST_UNLOCK_DIR"
	unlockHelperFakeEnv   = "DBKEY_TEST_UNLOCK_FAKE"
	unlockHelperPhraseEnv = "DBKEY_TEST_UNLOCK_PHRASE"
	unlockHelperKeyEnv    = "DBKEY_TEST_UNLOCK_KEY"
)

const (
	recID    = "0123456789abcdef0123456789abcdef"
	otherID  = "fedcba9876543210fedcba9876543210"
	badInput = "!!not-a-phrase!!"
)

var restoredStamp = fixedNow.Format(time.RFC3339)

// runUnlockHelper is one process of TestUnlock_TwoProcesses: it unlocks
// the workspace on the shared file-backed Keychain and prints "already" or
// "installed".
func runUnlockHelper(dir string) int {
	f := dbkeytest.NewFileFakeKeychain(os.Getenv(unlockHelperFakeEnv), group)
	want, err := hex.DecodeString(os.Getenv(unlockHelperKeyEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res, err := dbkey.NewStore(f).Unlock(dir, []byte(os.Getenv(unlockHelperPhraseEnv)), func(k []byte) error {
		if !bytes.Equal(k, want) {
			return fmt.Errorf("%w: not the database's key", dbkey.ErrRecoveryOtherKey)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if res.AlreadyUnlocked {
		fmt.Println("already")
	} else {
		fmt.Println("installed")
	}
	return 0
}

// --- helpers ---

// recWorkspace is a mac workspace with an encrypted watchtower.db and a
// recovery file, moved to a new Mac: the Keychain is wiped and s is a new
// store on it.
type recWorkspace struct {
	dir    string
	f      *dbkeytest.FakeKeychain
	s      *dbkey.Store
	key    []byte
	phrase string
}

// seedMacKey writes a mac sidecar for id and puts key's SE key and wrapped
// item into f.
func seedMacKey(t *testing.T, f *dbkeytest.FakeKeychain, dir, id string, key []byte) {
	t.Helper()
	writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, id, dbkey.KindMac))
	seedItems(t, f, id, key)
}

func seedItems(t *testing.T, f *dbkeytest.FakeKeychain, id string, key []byte) {
	t.Helper()
	tag := dbkey.SETagPrefix + id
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
}

func randomKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, dbkey.KeyLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

// newRecWorkspaceOn builds the workspace on f (not yet wiped).
func newRecWorkspaceOn(t *testing.T, f *dbkeytest.FakeKeychain) recWorkspace {
	t.Helper()
	dir := t.TempDir()
	key := randomKey(t)
	seedMacKey(t, f, dir, recID, key)
	writeFile(t, dir, "watchtower.db", encryptedPage)
	old := dbkey.NewStore(f)
	old.SetNow(func() time.Time { return fixedNow })
	c, err := old.CreateRecovery(dir)
	if err != nil {
		t.Fatalf("CreateRecovery: %v", err)
	}
	s := dbkey.NewStore(f)
	s.SetNow(func() time.Time { return fixedNow })
	return recWorkspace{dir: dir, f: f, s: s, key: key, phrase: string(c.Phrase)}
}

// newRecWorkspace is a moved workspace: its Keychain wiped.
func newRecWorkspace(t *testing.T) recWorkspace {
	t.Helper()
	w := newRecWorkspaceOn(t, dbkeytest.NewFakeKeychain(group))
	w.f.Wipe()
	return w
}

// verifier checks the key against w's and counts the calls.
func (w recWorkspace) verifier(calls *int) func([]byte) error {
	return func(k []byte) error {
		*calls++
		if !bytes.Equal(k, w.key) {
			return fmt.Errorf("%w: the key does not open watchtower.db", dbkey.ErrRecoveryOtherKey)
		}
		return nil
	}
}

func (w recWorkspace) unlock(t *testing.T, phrase string) (dbkey.UnlockResult, error) {
	t.Helper()
	var calls int
	return w.s.Unlock(w.dir, []byte(phrase), w.verifier(&calls))
}

// recoveryFields reads dbkey.recovery as a map, to edit one field.
func recoveryFields(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, dbkey.RecoveryFile))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func writeRecoveryFields(t *testing.T, dir string, m map[string]any) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, dbkey.RecoveryFile, data)
}

func b64Random(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// snapshot maps each file in dir (the lock file aside) to its bytes.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.Name() == dbkey.LockFile {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(data)
	}
	return out
}

func requireSame(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("files changed: %v -> %v", slices.Sorted(mapKeys(before)), slices.Sorted(mapKeys(after)))
	}
	for name, data := range before {
		if after[name] != data {
			t.Fatalf("%s changed", name)
		}
	}
}

func mapKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// noSEKey: f holds no SE key for id.
func noSEKey(t *testing.T, f *dbkeytest.FakeKeychain, id string) bool {
	t.Helper()
	return errors.Is(f.DeleteSEKey(group, dbkey.SETagPrefix+id), dbkey.ErrKeyMissing)
}

// recoveryMutations are the header edits that make ReadRecovery refuse the
// file (TestReadRecovery_Rejects; the fixture's corrupt cases).
func recoveryMutations(t *testing.T) []struct {
	name string
	edit func(m map[string]any) []byte
} {
	set := func(k string, v any) func(map[string]any) []byte {
		return func(m map[string]any) []byte {
			m[k] = v
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
	}
	return []struct {
		name string
		edit func(m map[string]any) []byte
	}{
		{"bad json", func(map[string]any) []byte { return []byte(`{"format":1,`) }},
		{"format 2", set("format", 2)},
		{"kdf scrypt", set("kdf", "scrypt")},
		{"aead chacha", set("aead", "chacha")},
		{"iterations 599999", set("iterations", 599_999)},
		{"iterations 5000001", set("iterations", 5_000_001)},
		{"salt 31 bytes", set("salt", b64Random(t, 31))},
		{"nonce 16 bytes", set("nonce", b64Random(t, 16))},
		{"ciphertext 47 bytes", set("ciphertext", b64Random(t, 47))},
		{"key id xyz", set("key_id", "xyz")},
		{"created_at not a time", set("created_at", "yesterday")},
		{"salt not base64", set("salt", "***")},
	}
}

// --- fixture ---

var recoveryFixturePath = filepath.Join("testdata", "recovery_fixture.json")

type recoveryFixture struct {
	Phrase   string        `json:"phrase"`
	DBKeyHex string        `json:"db_key_hex"`
	Sidecar  dbkey.Sidecar `json:"sidecar"`
	// File is dbkey.recovery's exact bytes.
	File  string                `json:"file"`
	Cases []recoveryFixtureCase `json:"cases"`
	// Phrases pins the normalization: Normalized "" means not a phrase.
	Phrases []phraseFixtureCase `json:"phrases"`
}

type recoveryFixtureCase struct {
	Name         string `json:"name"`
	File         string `json:"file"`
	SidecarKeyID string `json:"sidecar_key_id"`
	// Want is ready, corrupt or other_key.
	Want string `json:"want"`
}

type phraseFixtureCase struct {
	Input      string `json:"input"`
	Normalized string `json:"normalized"`
}

func generateRecoveryFixture(t *testing.T) recoveryFixture {
	t.Helper()
	dir := t.TempDir()
	f := dbkeytest.NewFakeKeychain(group)
	var idb [16]byte
	if _, err := rand.Read(idb[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(idb[:])
	key := randomKey(t)
	seedMacKey(t, f, dir, id, key)
	writeFile(t, dir, "watchtower.db", encryptedPage)
	s := dbkey.NewStore(f)
	c, err := s.CreateRecovery(dir)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(dir, dbkey.RecoveryFile))
	if err != nil {
		t.Fatal(err)
	}
	sc, err := dbkey.ReadSidecar(dir)
	if err != nil {
		t.Fatal(err)
	}
	fx := recoveryFixture{Phrase: string(c.Phrase), DBKeyHex: hex.EncodeToString(key), Sidecar: sc, File: string(file)}
	fx.Cases = append(fx.Cases,
		recoveryFixtureCase{Name: "ready", File: string(file), SidecarKeyID: id, Want: "ready"},
		recoveryFixtureCase{Name: "another database's file", File: string(file), SidecarKeyID: otherID, Want: "other_key"})
	for _, m := range recoveryMutations(t) {
		var fields map[string]any
		if err := json.Unmarshal(file, &fields); err != nil {
			t.Fatal(err)
		}
		fx.Cases = append(fx.Cases, recoveryFixtureCase{Name: m.name, File: string(m.edit(fields)), SidecarKeyID: id, Want: "corrupt"})
	}
	lower := strings.ToLower(fx.Phrase)
	canon := strings.ReplaceAll(fx.Phrase, "-", "")
	fx.Phrases = []phraseFixtureCase{
		{fx.Phrase, canon},
		{lower, canon},
		{strings.ReplaceAll(lower, "-", " "), canon},
		{"\t" + canon + " ", canon},
		{canon[:23], ""},
		{canon + "A", ""},
		{canon[:23] + "0", ""},
		{canon[:23] + "1", ""},
		{canon[:23] + "8", ""},
		{canon[:23] + "9", ""},
		{strings.ReplaceAll(fx.Phrase, "-", "_"), ""},
	}
	return fx
}

func TestRecoveryFixture(t *testing.T) {
	t.Cleanup(dbkey.UseRealKDF())
	if dbkey.UpdateFixtures() {
		data, err := json.MarshalIndent(generateRecoveryFixture(t), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(recoveryFixturePath, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(recoveryFixturePath)
	if err != nil {
		t.Fatalf("read fixture (regenerate with -update): %v", err)
	}
	var fx recoveryFixture
	if err := json.Unmarshal(data, &fx); err != nil {
		t.Fatal(err)
	}

	// Go opens the file with the phrase to the DB key.
	dir := t.TempDir()
	sc, err := json.Marshal(fx.Sidecar)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, dbkey.SidecarFile, sc)
	writeFile(t, dir, dbkey.RecoveryFile, []byte(fx.File))
	writeFile(t, dir, "watchtower.db", encryptedPage)
	s, _ := newMacStore(t)
	var got []byte
	if _, err := s.Unlock(dir, []byte(fx.Phrase), func(k []byte) error {
		got = slices.Clone(k)
		return nil
	}); err != nil {
		t.Fatalf("Unlock with the fixture's phrase: %v", err)
	}
	if hex.EncodeToString(got) != fx.DBKeyHex {
		t.Fatal("the fixture's file does not open to its db_key_hex")
	}

	if len(fx.Cases) < 3 {
		t.Fatalf("fixture has %d cases", len(fx.Cases))
	}
	for _, c := range fx.Cases {
		cdir := t.TempDir()
		writeFile(t, cdir, dbkey.SidecarFile, sidecarJSON(t, c.SidecarKeyID, dbkey.KindMac))
		writeFile(t, cdir, dbkey.RecoveryFile, []byte(c.File))
		cs, _ := newMacStore(t)
		if st := cs.Status(cdir); st.Recovery != c.Want {
			t.Errorf("case %q: Recovery = %q, want %q", c.Name, st.Recovery, c.Want)
		}
	}
	for _, p := range fx.Phrases {
		norm, err := dbkey.NormalizePhrase([]byte(p.Input))
		switch {
		case p.Normalized == "" && !errors.Is(err, dbkey.ErrNotAPhrase):
			t.Errorf("NormalizePhrase(%q) = %q, %v; want ErrNotAPhrase", p.Input, norm, err)
		case p.Normalized != "" && (err != nil || string(norm) != p.Normalized):
			t.Errorf("NormalizePhrase(%q) = %q, %v; want %q", p.Input, norm, err, p.Normalized)
		}
	}
}

// --- ReadRecovery ---

func TestReadRecovery_Rejects(t *testing.T) {
	w := newRecWorkspace(t)
	h, err := dbkey.ReadRecovery(w.dir)
	if err != nil {
		t.Fatalf("ReadRecovery of a good file: %v", err)
	}
	if h.Format != 1 || h.KeyID != recID || h.KDF != dbkey.RecoveryKDF || h.Iterations != dbkey.RecoveryIterations ||
		len(h.Salt) != dbkey.RecoverySaltLen || h.AEAD != dbkey.RecoveryAEAD || len(h.Nonce) != dbkey.RecoveryNonceLen ||
		h.CreatedAt != restoredStamp {
		t.Fatalf("header = %+v", h)
	}
	for _, m := range recoveryMutations(t) {
		t.Run(m.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, dbkey.RecoveryFile, m.edit(recoveryFields(t, w.dir)))
			if _, err := dbkey.ReadRecovery(dir); !errors.Is(err, dbkey.ErrRecoveryCorrupt) {
				t.Fatalf("ReadRecovery = %v, want ErrRecoveryCorrupt", err)
			}
		})
	}
	if _, err := dbkey.ReadRecovery(t.TempDir()); !errors.Is(err, dbkey.ErrRecoveryMissing) {
		t.Fatalf("ReadRecovery of no file = %v, want ErrRecoveryMissing", err)
	}
	// The bounds themselves are accepted.
	for _, n := range []int{dbkey.RecoveryMinIterations, dbkey.RecoveryMaxIterations} {
		m := recoveryFields(t, w.dir)
		m["iterations"] = n
		dir := t.TempDir()
		writeRecoveryFields(t, dir, m)
		if _, err := dbkey.ReadRecovery(dir); err != nil {
			t.Fatalf("iterations %d: %v", n, err)
		}
	}
}

func TestRecoveryAAD(t *testing.T) {
	h := dbkey.RecoveryHeader{Format: 1, KeyID: recID, KDF: "pbkdf2-sha256", Iterations: 600000,
		Salt: bytes.Repeat([]byte{1}, 32), AEAD: "aes-256-gcm", Nonce: bytes.Repeat([]byte{2}, 12),
		CreatedAt: "2026-12-14T09:00:00Z"}
	want := "watchtower-dbkey-recovery\n1\n" + recID + "\npbkdf2-sha256\n600000\n" +
		base64.StdEncoding.EncodeToString(h.Salt) + "\naes-256-gcm\n2026-12-14T09:00:00Z"
	if got := string(dbkey.RecoveryAAD(h)); got != want {
		t.Fatalf("AAD = %q, want %q", got, want)
	}
}

func TestRecovery_HeaderIsBound(t *testing.T) {
	edits := map[string]func(m map[string]any){
		"salt":       func(m map[string]any) { m["salt"] = b64Random(t, 32) },
		"iterations": func(m map[string]any) { m["iterations"] = 600_001 },
		"created_at": func(m map[string]any) { m["created_at"] = "2026-12-13T00:00:00Z" },
		"nonce":      func(m map[string]any) { m["nonce"] = b64Random(t, 12) },
		"ciphertext": func(m map[string]any) {
			ct, err := base64.StdEncoding.DecodeString(m["ciphertext"].(string))
			if err != nil {
				t.Fatal(err)
			}
			ct[5] ^= 1
			m["ciphertext"] = base64.StdEncoding.EncodeToString(ct)
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			w := newRecWorkspace(t)
			m := recoveryFields(t, w.dir)
			edit(m)
			writeRecoveryFields(t, w.dir, m)
			n := len(w.f.Calls())
			if _, err := w.unlock(t, w.phrase); !errors.Is(err, dbkey.ErrRecoveryPhrase) {
				t.Fatalf("Unlock after editing %s = %v, want ErrRecoveryPhrase", name, err)
			}
			requireNoChanges(t, w.f, n)
		})
	}
	t.Run("key_id", func(t *testing.T) {
		w := newRecWorkspace(t)
		m := recoveryFields(t, w.dir)
		m["key_id"] = otherID
		writeRecoveryFields(t, w.dir, m)
		// A malformed phrase: the key id is refused before the phrase is
		// even normalized, let alone derived from.
		if _, err := w.unlock(t, badInput); !errors.Is(err, dbkey.ErrRecoveryOtherKey) {
			t.Fatalf("Unlock with another key id = %v, want ErrRecoveryOtherKey", err)
		}
	})
}

// --- CreateRecovery ---

func TestCreateRecovery_RequiresMacKey(t *testing.T) {
	t.Run("dev", func(t *testing.T) {
		dir := t.TempDir()
		s := newDevStore()
		if _, err := s.ForNew(dir); err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, "watchtower.db", encryptedPage)
		if _, err := s.CreateRecovery(dir); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
			t.Fatalf("CreateRecovery on dev = %v, want ErrRecoveryNotNeeded", err)
		}
		if exists(t, dir, dbkey.RecoveryFile) {
			t.Fatal("a recovery file was written")
		}
	})
	t.Run("plaintext", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "watchtower.db", plaintextPage)
		s, f := newMacStore(t)
		if _, err := s.CreateRecovery(dir); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
			t.Fatalf("CreateRecovery on plaintext = %v, want ErrRecoveryNotNeeded", err)
		}
		if exists(t, dir, dbkey.RecoveryFile) || exists(t, dir, dbkey.LockFile) || len(f.Calls()) != 0 {
			t.Fatalf("plaintext: files or calls made: %v", f.Calls())
		}
	})
	t.Run("key missing", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		seedMacKey(t, f, dir, recID, randomKey(t))
		writeFile(t, dir, "watchtower.db", encryptedPage)
		f.Wipe()
		if _, err := s.CreateRecovery(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("CreateRecovery with the key gone = %v, want ErrKeyMissing", err)
		}
		if exists(t, dir, dbkey.RecoveryFile) {
			t.Fatal("a recovery file was written")
		}
	})
	t.Run("no sidecar beside an encrypted file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "watchtower.db", encryptedPage)
		s, _ := newMacStore(t)
		if _, err := s.CreateRecovery(dir); !errors.Is(err, dbkey.ErrKeyMissing) {
			t.Fatalf("CreateRecovery = %v, want ErrKeyMissing", err)
		}
	})
	t.Run("locked", func(t *testing.T) {
		dir := t.TempDir()
		s, f := newMacStore(t)
		seedMacKey(t, f, dir, recID, randomKey(t))
		f.Fail("GetWrapped", dbkey.ErrLocked)
		if _, err := s.CreateRecovery(dir); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("CreateRecovery while locked = %v, want ErrLocked", err)
		}
	})
}

// Unlock refuses a phrase beside a plaintext database, so none is made there.
func TestCreateRecoveryRefusesBesideAPlaintextDatabase(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	seedMacKey(t, f, dir, recID, randomKey(t))
	writeFile(t, dir, "watchtower.db", plaintextPage)
	from := len(f.Calls())
	before := dirNames(t, dir)
	_, err := s.CreateRecovery(dir)
	if !errors.Is(err, dbkey.ErrRecoveryNotNeeded) || !strings.Contains(err.Error(), "encrypt the database first") {
		t.Fatalf("CreateRecovery = %v, want the refusal to say what to do first", err)
	}
	if after := dirNames(t, dir); !slices.Equal(before, after) {
		t.Fatalf("files %v -> %v", before, after)
	}
	if calls := f.Calls()[from:]; len(calls) != 0 {
		t.Fatalf("Keychain calls %v", calls)
	}
	// Once it is encrypted, the phrase is made.
	writeFile(t, dir, "watchtower.db", encryptedPage)
	if _, err := s.CreateRecovery(dir); err != nil {
		t.Fatalf("CreateRecovery beside an encrypted database: %v", err)
	}
}

func TestRecovery_RealKDFRoundTrip(t *testing.T) {
	t.Cleanup(dbkey.UseRealKDF())
	w := newRecWorkspace(t)
	if !phraseShape.MatchString(w.phrase) {
		t.Fatalf("phrase %q", w.phrase)
	}
	checkMode(t, w.dir, dbkey.RecoveryFile)
	if res, err := w.unlock(t, w.phrase); err != nil || !res.SidecarWritten {
		t.Fatalf("Unlock = %+v, %v", res, err)
	}
}

func TestCreateRecovery_ReplaceRetiresOldPhrase(t *testing.T) {
	dir := t.TempDir()
	s, f := newMacStore(t)
	key := randomKey(t)
	seedMacKey(t, f, dir, recID, key)
	writeFile(t, dir, "watchtower.db", encryptedPage)
	first, err := s.CreateRecovery(dir)
	if err != nil || first.Replaced {
		t.Fatalf("first create = %+v, %v", first.Replaced, err)
	}
	h1, err := dbkey.ReadRecovery(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateRecovery(dir)
	if err != nil || !second.Replaced {
		t.Fatalf("second create Replaced = %v, %v", second.Replaced, err)
	}
	if bytes.Equal(first.Phrase, second.Phrase) {
		t.Fatal("the second create reused the phrase")
	}
	h2, err := dbkey.ReadRecovery(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(h1.Salt, h2.Salt) || bytes.Equal(h1.Nonce, h2.Nonce) {
		t.Fatal("the second create reused the salt or nonce")
	}
	f.Wipe()
	ns := dbkey.NewStore(f)
	ok := func(k []byte) error {
		if !bytes.Equal(k, key) {
			return dbkey.ErrRecoveryOtherKey
		}
		return nil
	}
	if _, err := ns.Unlock(dir, slices.Clone(first.Phrase), ok); !errors.Is(err, dbkey.ErrRecoveryPhrase) {
		t.Fatalf("the old phrase = %v, want ErrRecoveryPhrase", err)
	}
	if _, err := ns.Unlock(dir, slices.Clone(second.Phrase), ok); err != nil {
		t.Fatalf("the new phrase: %v", err)
	}
}

func TestCreateRecovery_NoSecretOnDisk(t *testing.T) {
	w := newRecWorkspace(t)
	data, err := os.ReadFile(filepath.Join(w.dir, dbkey.RecoveryFile))
	if err != nil {
		t.Fatal(err)
	}
	norm := strings.ReplaceAll(w.phrase, "-", "")
	for name, secret := range map[string][]byte{
		"raw key":     w.key,
		"hex key":     []byte(hex.EncodeToString(w.key)),
		"hex key (U)": []byte(strings.ToUpper(hex.EncodeToString(w.key))),
		"base64 key":  []byte(base64.StdEncoding.EncodeToString(w.key)),
		"phrase":      []byte(w.phrase),
		"normalized":  []byte(norm),
		"lowercase":   []byte(strings.ToLower(norm)),
	} {
		if bytes.Contains(data, secret) {
			t.Errorf("dbkey.recovery holds the %s", name)
		}
	}
	checkMode(t, w.dir, dbkey.RecoveryFile)
	if exists(t, w.dir, dbkey.RecoveryFile+".tmp") {
		t.Fatal("the temporary file was left")
	}
}

func TestCreateRecovery_CrashBeforeRenameKeepsOld(t *testing.T) {
	w := newRecWorkspaceOn(t, dbkeytest.NewFakeKeychain(group))
	old, err := os.ReadFile(filepath.Join(w.dir, dbkey.RecoveryFile))
	if err != nil {
		t.Fatal(err)
	}
	restore := dbkey.SetRename(func(string, string) error { return errors.New("crash") })
	_, err = w.s.CreateRecovery(w.dir)
	restore()
	if err == nil {
		t.Fatal("CreateRecovery succeeded with the rename failing")
	}
	now, err := os.ReadFile(filepath.Join(w.dir, dbkey.RecoveryFile))
	if err != nil || !bytes.Equal(old, now) {
		t.Fatalf("the old file changed (%v)", err)
	}
	if exists(t, w.dir, dbkey.RecoveryFile+".tmp") {
		t.Fatal("the temporary file was left")
	}
	// A leftover temporary file is replaced by the next create.
	writeFile(t, w.dir, dbkey.RecoveryFile+".tmp", []byte("junk"))
	if _, err := w.s.CreateRecovery(w.dir); err != nil {
		t.Fatalf("create over a leftover: %v", err)
	}
	if exists(t, w.dir, dbkey.RecoveryFile+".tmp") {
		t.Fatal("the leftover temporary file stayed")
	}
}

func TestForgetRecovery_PresentAndAbsent(t *testing.T) {
	w := newRecWorkspace(t)
	removed, err := w.s.ForgetRecovery(w.dir)
	if err != nil || !removed {
		t.Fatalf("ForgetRecovery = %v, %v; want true", removed, err)
	}
	if exists(t, w.dir, dbkey.RecoveryFile) {
		t.Fatal("the file is still there")
	}
	removed, err = w.s.ForgetRecovery(w.dir)
	if err != nil || removed {
		t.Fatalf("ForgetRecovery of nothing = %v, %v; want false, nil", removed, err)
	}
}

// --- Unlock ---

func TestUnlock_Success(t *testing.T) {
	w := newRecWorkspace(t)
	n := len(w.f.Calls())
	var calls int
	var seen []byte
	res, err := w.s.Unlock(w.dir, []byte(w.phrase), func(k []byte) error {
		calls++
		seen = slices.Clone(k)
		return nil
	})
	if err != nil || !res.SidecarWritten || res.AlreadyUnlocked {
		t.Fatalf("Unlock = %+v, %v", res, err)
	}
	if calls != 1 || !bytes.Equal(seen, w.key) {
		t.Fatalf("verify called %d times (with the key: %v)", calls, bytes.Equal(seen, w.key))
	}
	var creates, adds []string
	for _, c := range w.f.Calls()[n:] {
		switch op, arg, _ := strings.Cut(c, ":"); op {
		case "CreateSEKey":
			creates = append(creates, arg)
		case "AddWrapped":
			adds = append(adds, arg)
		}
	}
	if !slices.Equal(creates, []string{dbkey.SETagPrefix + recID}) || !slices.Equal(adds, []string{recID}) {
		t.Fatalf("creates %v, adds %v", creates, adds)
	}
	sc, err := dbkey.ReadSidecar(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	if sc.RestoredAt != restoredStamp || sc.CreatedAt != "2026-12-01T00:00:00Z" || sc.KeyID != recID || sc.Kind != dbkey.KindMac {
		t.Fatalf("sidecar = %+v", sc)
	}
	if !exists(t, w.dir, dbkey.RecoveryFile) {
		t.Fatal("dbkey.recovery was removed")
	}
	if exists(t, w.dir, dbkey.SidecarFile+".tmp") {
		t.Fatal("dbkey.json.tmp was left")
	}
	checkMode(t, w.dir, dbkey.SidecarFile)
	key, err := dbkey.NewStore(w.f).Existing(w.dir)
	if err != nil || !bytes.Equal(key, w.key) {
		t.Fatalf("Existing after unlock: %v (same key: %v)", err, bytes.Equal(key, w.key))
	}
}

// requireNothingWritten: no Keychain write since n, and the files as before.
func requireNothingWritten(t *testing.T, w recWorkspace, n int, before map[string]string) {
	t.Helper()
	requireNoChanges(t, w.f, n)
	requireSame(t, before, snapshot(t, w.dir))
}

// unlockFailure is one failing unlock: setup edits the moved workspace,
// phrase and verify replace the right ones when set.
type unlockFailure struct {
	setup  func(t *testing.T, w recWorkspace)
	phrase func(w recWorkspace) string
	verify func(calls *int) func([]byte) error
	want   error
}

// requireUnlockFails runs c: Unlock returns c.want, makes no Keychain write
// and leaves the files as they were; verify never runs unless c replaces it.
func requireUnlockFails(t *testing.T, c unlockFailure) {
	t.Helper()
	w := newRecWorkspace(t)
	if c.setup != nil {
		c.setup(t, w)
	}
	phrase := w.phrase
	if c.phrase != nil {
		phrase = c.phrase(w)
	}
	var calls int
	verify := w.verifier(&calls)
	if c.verify != nil {
		verify = c.verify(new(int))
	}
	before, n := snapshot(t, w.dir), len(w.f.Calls())
	if _, err := w.s.Unlock(w.dir, []byte(phrase), verify); !errors.Is(err, c.want) {
		t.Fatalf("Unlock = %v, want %v", err, c.want)
	}
	requireNothingWritten(t, w, n, before)
	if calls != 0 {
		t.Fatalf("verify ran %d times", calls)
	}
}

func TestUnlock_WrongPhrase(t *testing.T) {
	requireUnlockFails(t, unlockFailure{phrase: func(recWorkspace) string {
		p, err := dbkey.NewPhrase(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return string(p)
	}, want: dbkey.ErrRecoveryPhrase})
}

func TestUnlock_NotAPhrase(t *testing.T) {
	requireUnlockFails(t, unlockFailure{phrase: func(recWorkspace) string { return badInput }, want: dbkey.ErrNotAPhrase})
}

func TestUnlock_NoRecoveryFile(t *testing.T) {
	requireUnlockFails(t, unlockFailure{setup: func(t *testing.T, w recWorkspace) {
		if err := os.Remove(filepath.Join(w.dir, dbkey.RecoveryFile)); err != nil {
			t.Fatal(err)
		}
	}, want: dbkey.ErrRecoveryMissing})
}

func TestUnlock_CorruptFile(t *testing.T) {
	requireUnlockFails(t, unlockFailure{setup: func(t *testing.T, w recWorkspace) {
		writeFile(t, w.dir, dbkey.RecoveryFile, []byte("{not json"))
	}, want: dbkey.ErrRecoveryCorrupt})
}

func TestUnlock_OtherKeyID(t *testing.T) {
	requireUnlockFails(t, unlockFailure{setup: func(t *testing.T, w recWorkspace) {
		writeFile(t, w.dir, dbkey.SidecarFile, sidecarJSON(t, otherID, dbkey.KindMac))
	}, want: dbkey.ErrRecoveryOtherKey})
}

// TestUnlock_VerifyFails: a key verify reports as another database's
// (ErrRecoveryOtherKey) is other_key; nothing is written.
func TestUnlock_VerifyFails(t *testing.T) {
	requireUnlockFails(t, unlockFailure{verify: func(calls *int) func([]byte) error {
		return func([]byte) error {
			*calls++
			return fmt.Errorf("%w: file is not a database", dbkey.ErrRecoveryOtherKey)
		}
	}, want: dbkey.ErrRecoveryOtherKey})
}

// errVerifyIO is a verify failure that says nothing about the key.
var errVerifyIO = errors.New("database is locked")

// TestUnlock_VerifyOtherErrorIsNotOtherKey: any other verify failure (I/O,
// busy, no watchtower.db) comes back as itself, never as another
// database's file, and nothing is written.
func TestUnlock_VerifyOtherErrorIsNotOtherKey(t *testing.T) {
	w := newRecWorkspace(t)
	before, n := snapshot(t, w.dir), len(w.f.Calls())
	_, err := w.s.Unlock(w.dir, []byte(w.phrase), func([]byte) error { return errVerifyIO })
	if !errors.Is(err, errVerifyIO) || errors.Is(err, dbkey.ErrRecoveryOtherKey) {
		t.Fatalf("Unlock = %v, want the verify error and not ErrRecoveryOtherKey", err)
	}
	requireNothingWritten(t, w, n, before)
}

func TestUnlock_FileCheckedBeforePhrase(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, dir string)
		want  error
	}{
		"missing": {func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, dbkey.RecoveryFile)); err != nil {
				t.Fatal(err)
			}
		}, dbkey.ErrRecoveryMissing},
		"corrupt": {func(t *testing.T, dir string) {
			writeFile(t, dir, dbkey.RecoveryFile, []byte(`{"format":7}`))
		}, dbkey.ErrRecoveryCorrupt},
		"other key": {func(t *testing.T, dir string) {
			writeFile(t, dir, dbkey.SidecarFile, sidecarJSON(t, otherID, dbkey.KindMac))
		}, dbkey.ErrRecoveryOtherKey},
	} {
		t.Run(name, func(t *testing.T) {
			w := newRecWorkspace(t)
			c.setup(t, w.dir)
			if _, err := w.unlock(t, badInput); !errors.Is(err, c.want) {
				t.Fatalf("Unlock = %v, want %v (the file's error, not the phrase's)", err, c.want)
			}
			if _, err := w.s.UnlockPrecheck(w.dir, w.verifier(new(int))); !errors.Is(err, c.want) {
				t.Fatalf("UnlockPrecheck = %v, want %v", err, c.want)
			}
		})
	}
}

func TestUnlockPrecheck_StepsOneToFive(t *testing.T) {
	readOnly := func(t *testing.T, f *dbkeytest.FakeKeychain) {
		t.Helper()
		for _, op := range ops(f) {
			if op != "AccessGroup" && op != "GetWrapped" && op != "Unwrap" {
				t.Fatalf("precheck called %s: %v", op, f.Calls())
			}
		}
	}
	// prep is a moved workspace with no lock file and no calls yet.
	prep := func(t *testing.T) (recWorkspace, *dbkeytest.FakeKeychain) {
		t.Helper()
		w := newRecWorkspace(t)
		if err := os.Remove(filepath.Join(w.dir, dbkey.LockFile)); err != nil {
			t.Fatal(err)
		}
		f := dbkeytest.NewFakeKeychain(group)
		s := dbkey.NewStore(f)
		w.f, w.s = f, s
		return w, f
	}
	check := func(t *testing.T, w recWorkspace, f *dbkeytest.FakeKeychain, wantAlready bool, want error) {
		t.Helper()
		res, err := w.s.UnlockPrecheck(w.dir, w.verifier(new(int)))
		if !errors.Is(err, want) || (want == nil && err != nil) || res.AlreadyUnlocked != wantAlready {
			t.Fatalf("UnlockPrecheck = %+v, %v; want already=%v, %v", res, err, wantAlready, want)
		}
		if exists(t, w.dir, dbkey.LockFile) {
			t.Fatal("the precheck created dbkey.lock")
		}
		if f != nil {
			readOnly(t, f)
		}
	}
	t.Run("1 dev", func(t *testing.T) {
		w, f := prep(t)
		writeFile(t, w.dir, dbkey.SidecarFile, sidecarJSON(t, recID, dbkey.KindDev))
		check(t, w, f, false, dbkey.ErrRecoveryNotNeeded)
		if len(f.Calls()) != 0 {
			t.Fatalf("dev: Keychain calls %v", f.Calls())
		}
	})
	t.Run("1 plaintext", func(t *testing.T) {
		w, f := prep(t)
		writeFile(t, w.dir, "watchtower.db", plaintextPage)
		check(t, w, f, false, dbkey.ErrRecoveryNotNeeded)
		if len(f.Calls()) != 0 {
			t.Fatalf("plaintext: Keychain calls %v", f.Calls())
		}
	})
	t.Run("2 no entitlement", func(t *testing.T) {
		w, _ := prep(t)
		w.s = dbkey.NewStore(dbkeytest.NoEntitlement())
		check(t, w, nil, false, dbkey.ErrNoEntitlement)
	})
	t.Run("3 already unlocked", func(t *testing.T) {
		w, f := prep(t)
		seedItems(t, f, recID, w.key)
		check(t, w, nil, true, nil)
		for _, op := range ops(f)[3:] { // after the seeding's three calls
			if op != "AccessGroup" && op != "GetWrapped" && op != "Unwrap" {
				t.Fatalf("precheck called %s", op)
			}
		}
	})
	t.Run("3 a loaded key that does not open the database", func(t *testing.T) {
		w, f := prep(t)
		seedItems(t, f, recID, randomKey(t))
		check(t, w, nil, false, dbkey.ErrLoadedKeyWrong)
		_, err := w.s.UnlockPrecheck(w.dir, w.verifier(new(int)))
		if errors.Is(err, dbkey.ErrRecoveryOtherKey) {
			t.Fatalf("UnlockPrecheck = %v reads as another database's recovery file", err)
		}
	})
	t.Run("3 a check that fails for another reason", func(t *testing.T) {
		w, f := prep(t)
		seedItems(t, f, recID, w.key)
		busy := errors.New("database is locked")
		res, err := w.s.UnlockPrecheck(w.dir, func([]byte) error { return busy })
		if !errors.Is(err, busy) || errors.Is(err, dbkey.ErrLoadedKeyWrong) || res.AlreadyUnlocked {
			t.Fatalf("UnlockPrecheck = %+v, %v; want the check's error, not already unlocked", res, err)
		}
	})
	t.Run("4 missing", func(t *testing.T) {
		w, f := prep(t)
		if err := os.Remove(filepath.Join(w.dir, dbkey.RecoveryFile)); err != nil {
			t.Fatal(err)
		}
		check(t, w, f, false, dbkey.ErrRecoveryMissing)
	})
	t.Run("4 corrupt", func(t *testing.T) {
		w, f := prep(t)
		writeFile(t, w.dir, dbkey.RecoveryFile, []byte("[]"))
		check(t, w, f, false, dbkey.ErrRecoveryCorrupt)
	})
	t.Run("5 other key", func(t *testing.T) {
		w, f := prep(t)
		writeFile(t, w.dir, dbkey.SidecarFile, sidecarJSON(t, otherID, dbkey.KindMac))
		check(t, w, f, false, dbkey.ErrRecoveryOtherKey)
	})
	t.Run("ready", func(t *testing.T) {
		w, f := prep(t)
		check(t, w, f, false, nil)
	})
	t.Run("locked is not key loss", func(t *testing.T) {
		w, f := prep(t)
		f.Fail("GetWrapped", dbkey.ErrLocked)
		check(t, w, f, false, dbkey.ErrLocked)
	})
}

func TestUnlock_AlreadyUnlocked(t *testing.T) {
	w := newRecWorkspaceOn(t, dbkeytest.NewFakeKeychain(group))
	// A recovery file that would fail to read: it is never read.
	writeFile(t, w.dir, dbkey.RecoveryFile, []byte("junk"))
	before, n := snapshot(t, w.dir), len(w.f.Calls())
	var calls int
	res, err := w.s.Unlock(w.dir, []byte(badInput), w.verifier(&calls))
	if err != nil || !res.AlreadyUnlocked || res.SidecarWritten {
		t.Fatalf("Unlock = %+v, %v; want already unlocked", res, err)
	}
	if calls != 1 {
		t.Fatalf("verify ran %d times, want once (step 3 checks the loaded key)", calls)
	}
	requireNothingWritten(t, w, n, before)
}

func TestUnlock_NotNeededForDevAndPlaintext(t *testing.T) {
	for _, entitled := range []bool{true, false} {
		store := func() *dbkey.Store {
			if entitled {
				s, _ := newMacStore(t)
				return s
			}
			return newDevStore()
		}
		t.Run(fmt.Sprintf("dev entitled=%v", entitled), func(t *testing.T) {
			dir := t.TempDir()
			if _, err := newDevStore().ForNew(dir); err != nil {
				t.Fatal(err)
			}
			writeFile(t, dir, "watchtower.db", encryptedPage)
			s := store()
			if _, err := s.UnlockPrecheck(dir, nil); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
				t.Fatalf("UnlockPrecheck = %v, want ErrRecoveryNotNeeded", err)
			}
			if _, err := s.Unlock(dir, []byte(badInput), nil); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
				t.Fatalf("Unlock = %v, want ErrRecoveryNotNeeded", err)
			}
		})
		t.Run(fmt.Sprintf("plaintext entitled=%v", entitled), func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "watchtower.db", plaintextPage)
			s := store()
			if _, err := s.UnlockPrecheck(dir, nil); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
				t.Fatalf("UnlockPrecheck = %v, want ErrRecoveryNotNeeded", err)
			}
			if _, err := s.Unlock(dir, []byte(badInput), nil); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
				t.Fatalf("Unlock = %v, want ErrRecoveryNotNeeded", err)
			}
		})
	}
}

func TestUnlock_NoEntitlementMakesNoCall(t *testing.T) {
	w := newRecWorkspace(t)
	// NoEntitlement panics on any call but AccessGroup.
	s := dbkey.NewStore(dbkeytest.NoEntitlement())
	if _, err := s.Unlock(w.dir, []byte(w.phrase), nil); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("Unlock = %v, want ErrNoEntitlement", err)
	}
	f := dbkeytest.NewFakeKeychain(group)
	f.Fail("AccessGroup", dbkey.ErrNoEntitlement)
	if _, err := dbkey.NewStore(f).Unlock(w.dir, []byte(w.phrase), nil); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("Unlock = %v, want ErrNoEntitlement", err)
	}
	if got := f.Calls(); !slices.Equal(got, []string{"AccessGroup"}) {
		t.Fatalf("calls %v, want AccessGroup only", got)
	}
	if _, err := dbkey.NewStore(nil).Unlock(w.dir, []byte(w.phrase), nil); !errors.Is(err, dbkey.ErrNoEntitlement) {
		t.Fatalf("Unlock with no Keychain = %v, want ErrNoEntitlement", err)
	}
}

func TestUnlock_SidecarMissing(t *testing.T) {
	t.Run("written after verify", func(t *testing.T) {
		w := newRecWorkspace(t)
		if err := os.Remove(filepath.Join(w.dir, dbkey.SidecarFile)); err != nil {
			t.Fatal(err)
		}
		var calls int
		res, err := w.s.Unlock(w.dir, []byte(w.phrase), func(k []byte) error {
			calls++
			if exists(t, w.dir, dbkey.SidecarFile) {
				t.Error("the sidecar was written before verify")
			}
			return w.verifier(new(int))(k)
		})
		if err != nil || !res.SidecarWritten || calls != 1 {
			t.Fatalf("Unlock = %+v, %v (verify %d)", res, err, calls)
		}
		sc, err := dbkey.ReadSidecar(w.dir)
		if err != nil {
			t.Fatal(err)
		}
		if sc.KeyID != recID || sc.Kind != dbkey.KindMac || sc.CreatedAt != restoredStamp || sc.RestoredAt != restoredStamp {
			t.Fatalf("sidecar %+v", sc)
		}
	})
	t.Run("verify fails", func(t *testing.T) {
		w := newRecWorkspace(t)
		if err := os.Remove(filepath.Join(w.dir, dbkey.SidecarFile)); err != nil {
			t.Fatal(err)
		}
		before, n := snapshot(t, w.dir), len(w.f.Calls())
		_, err := w.s.Unlock(w.dir, []byte(w.phrase), func([]byte) error { return fmt.Errorf("%w: no", dbkey.ErrRecoveryOtherKey) })
		if !errors.Is(err, dbkey.ErrRecoveryOtherKey) {
			t.Fatalf("Unlock = %v, want ErrRecoveryOtherKey", err)
		}
		requireNothingWritten(t, w, n, before)
	})
}

func TestUnlock_CrashStates(t *testing.T) {
	t.Run("SE key left over", func(t *testing.T) {
		w := newRecWorkspace(t)
		if err := w.f.CreateSEKey(group, dbkey.SETagPrefix+recID); err != nil {
			t.Fatal(err)
		}
		n := len(w.f.Calls())
		if res, err := w.unlock(t, w.phrase); err != nil || !res.SidecarWritten {
			t.Fatalf("Unlock = %+v, %v", res, err)
		}
		got := ops(w.f)[n:]
		if i, j := slices.Index(got, "DeleteSEKey"), slices.Index(got, "CreateSEKey"); i < 0 || j < i {
			t.Fatalf("calls %v: want the leftover deleted, then a new one", got)
		}
		if key, err := dbkey.NewStore(w.f).Existing(w.dir); err != nil || !bytes.Equal(key, w.key) {
			t.Fatalf("Existing: %v", err)
		}
	})
	t.Run("both items left over", func(t *testing.T) {
		w := newRecWorkspace(t)
		seedItems(t, w.f, recID, w.key)
		before, n := snapshot(t, w.dir), len(w.f.Calls())
		res, err := w.unlock(t, w.phrase)
		if err != nil || !res.AlreadyUnlocked {
			t.Fatalf("Unlock = %+v, %v; want already unlocked", res, err)
		}
		requireNothingWritten(t, w, n, before)
		if sc, _ := dbkey.ReadSidecar(w.dir); sc.RestoredAt != "" {
			t.Fatal("restored_at written for an unlock that did nothing")
		}
	})
	t.Run("CreateSEKey locked", func(t *testing.T) {
		w := newRecWorkspace(t)
		before := snapshot(t, w.dir)
		w.f.FailNext("CreateSEKey", dbkey.ErrLocked)
		if _, err := w.unlock(t, w.phrase); !errors.Is(err, dbkey.ErrLocked) {
			t.Fatalf("Unlock = %v, want ErrLocked", err)
		}
		requireSame(t, before, snapshot(t, w.dir))
		if !noSEKey(t, w.f, recID) {
			t.Fatal("an SE key was left")
		}
		if ids, _ := w.f.ListWrapped(group); len(ids) != 0 {
			t.Fatalf("items left: %v", ids)
		}
	})
	t.Run("AddWrapped fails", func(t *testing.T) {
		w := newRecWorkspace(t)
		before := snapshot(t, w.dir)
		w.f.FailNext("AddWrapped", &dbkey.OSStatusError{Op: "AddWrapped", Status: -25299})
		n := len(w.f.Calls())
		if _, err := w.unlock(t, w.phrase); !errors.Is(err, dbkey.ErrKeychain) {
			t.Fatalf("Unlock = %v, want the AddWrapped error", err)
		}
		got := ops(w.f)[n:]
		if got[len(got)-1] != "DeleteSEKey" {
			t.Fatalf("calls %v: want the new SE key deleted last", got)
		}
		requireSame(t, before, snapshot(t, w.dir))
		if !noSEKey(t, w.f, recID) {
			t.Fatal("the SE key just made was left")
		}
		// A re-run repairs it.
		if res, err := w.unlock(t, w.phrase); err != nil || !res.SidecarWritten {
			t.Fatalf("re-run = %+v, %v", res, err)
		}
	})
	t.Run("sidecar tmp left over", func(t *testing.T) {
		w := newRecWorkspace(t)
		writeFile(t, w.dir, dbkey.SidecarFile+".tmp", []byte("torn"))
		if _, err := w.unlock(t, w.phrase); err != nil {
			t.Fatal(err)
		}
		if exists(t, w.dir, dbkey.SidecarFile+".tmp") {
			t.Fatal("dbkey.json.tmp stayed")
		}
	})
}

func TestUnlock_TwoRacersOneInstall(t *testing.T) {
	w := newRecWorkspace(t)
	stores := []*dbkey.Store{dbkey.NewStore(w.f), dbkey.NewStore(w.f)}
	results := make([]dbkey.UnlockResult, len(stores))
	errs := make([]error, len(stores))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = s.Unlock(w.dir, []byte(w.phrase), func(k []byte) error {
				if !bytes.Equal(k, w.key) {
					return dbkey.ErrRecoveryOtherKey
				}
				return nil
			})
		}()
	}
	close(start)
	wg.Wait()
	already := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("racer %d: %v", i, err)
		}
		if results[i].AlreadyUnlocked {
			already++
		}
	}
	if already != 1 {
		t.Fatalf("results %+v: want one already unlocked", results)
	}
	if n := countOp(w.f, "CreateSEKey"); n != 2 { // one at setup, one install
		t.Fatalf("%d CreateSEKey calls, want 2 (setup + one install)", n)
	}
}

func TestUnlock_TwoProcesses(t *testing.T) {
	fakePath := filepath.Join(t.TempDir(), "keychain.json")
	w := newRecWorkspaceOn(t, dbkeytest.NewFileFakeKeychain(fakePath, group))
	w.f.Wipe()
	type proc struct {
		cmd  *exec.Cmd
		out  bytes.Buffer
		errb bytes.Buffer
		wait func() error
	}
	procs := make([]*proc, 2)
	for i := range procs {
		p := &proc{cmd: exec.Command(os.Args[0], "-test.run=^$")}
		p.cmd.Env = append(os.Environ(),
			unlockHelperDirEnv+"="+w.dir,
			unlockHelperFakeEnv+"="+fakePath,
			unlockHelperPhraseEnv+"="+w.phrase,
			unlockHelperKeyEnv+"="+hex.EncodeToString(w.key))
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
	var got []string
	for i, p := range procs {
		if err := p.wait(); err != nil {
			t.Fatalf("helper %d: %v\n%s", i, err, p.errb.String())
		}
		got = append(got, strings.TrimSpace(p.out.String()))
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"already", "installed"}) {
		t.Fatalf("helpers printed %q, want one install and one already unlocked", got)
	}
	// One SE key at setup, one install.
	if n, err := dbkeytest.NewFileFakeKeychain(fakePath, group).SECreated(); err != nil || n != 2 {
		t.Fatalf("SE keys created: %d, %v; want 2", n, err)
	}
	key, err := dbkey.NewStore(dbkeytest.NewFileFakeKeychain(fakePath, group)).Existing(w.dir)
	if err != nil || !bytes.Equal(key, w.key) {
		t.Fatalf("Existing after the race: %v", err)
	}
}

func TestUnlock_LockBusy(t *testing.T) {
	w := newRecWorkspace(t)
	lf, err := os.OpenFile(filepath.Join(w.dir, dbkey.LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lf.Close() })
	if err := unix.Flock(int(lf.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	w.s.SetLockWait(50 * time.Millisecond)
	n := len(w.f.Calls())
	if _, err := w.unlock(t, w.phrase); !errors.Is(err, dbkey.ErrCreateBusy) {
		t.Fatalf("Unlock under a held lock = %v, want ErrCreateBusy", err)
	}
	if len(w.f.Calls()) != n {
		t.Fatal("an unlock that never got the lock called the Keychain")
	}
	// A create needs the key to load first (it is checked before the lock).
	seedItems(t, w.f, recID, w.key)
	if _, err := w.s.CreateRecovery(w.dir); !errors.Is(err, dbkey.ErrCreateBusy) {
		t.Fatalf("CreateRecovery under a held lock = %v, want ErrCreateBusy", err)
	}
	if _, err := w.s.ForgetRecovery(w.dir); !errors.Is(err, dbkey.ErrCreateBusy) {
		t.Fatalf("ForgetRecovery under a held lock = %v, want ErrCreateBusy", err)
	}
}

func TestUnlock_ZeroesBuffers(t *testing.T) {
	zero := func(b []byte) bool { return !slices.ContainsFunc(b, func(c byte) bool { return c != 0 }) }
	w := newRecWorkspace(t)
	var calls int
	var seen []byte
	verify := func(k []byte) error {
		calls++
		seen = k // the slice itself, to see it zeroed after
		return w.verifier(new(int))(k)
	}
	wrong, err := dbkey.NewPhrase(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Unlock(w.dir, wrong, verify); !errors.Is(err, dbkey.ErrRecoveryPhrase) {
		t.Fatalf("wrong phrase = %v", err)
	}
	if !zero(wrong) {
		t.Fatal("the phrase was not zeroed on an error")
	}
	bad := []byte(badInput)
	if _, err := w.s.Unlock(w.dir, bad, verify); !errors.Is(err, dbkey.ErrNotAPhrase) || !zero(bad) {
		t.Fatalf("not a phrase: %v, zeroed %v", err, zero(bad))
	}
	right := []byte(w.phrase)
	if _, err := w.s.Unlock(w.dir, right, verify); err != nil {
		t.Fatal(err)
	}
	if !zero(right) {
		t.Fatal("the phrase was not zeroed on success")
	}
	if calls != 1 || !zero(seen) {
		t.Fatal("the decrypted key was not zeroed after the unlock")
	}
}

// --- Status ---

func TestStatus_Recovery(t *testing.T) {
	t.Run("ready, then restored", func(t *testing.T) {
		w := newRecWorkspaceOn(t, dbkeytest.NewFakeKeychain(group))
		st := w.s.Status(w.dir)
		if st.Recovery != "ready" || st.RecoveryCreatedAt != restoredStamp || st.RestoredAt != "" {
			t.Fatalf("status %+v", st)
		}
		requireNoSecret(t, st, w)
		w.f.Wipe()
		// A new process: w.s cached the key while Status read it.
		w.s = dbkey.NewStore(w.f)
		w.s.SetNow(func() time.Time { return fixedNow })
		if res, err := w.unlock(t, w.phrase); err != nil || !res.SidecarWritten {
			t.Fatalf("Unlock = %+v, %v", res, err)
		}
		st = dbkey.NewStore(w.f).Status(w.dir)
		if st.Recovery != "ready" || st.RestoredAt != restoredStamp || st.Keychain != "ok" {
			t.Fatalf("status after unlock %+v", st)
		}
		requireNoSecret(t, st, w)
	})
	t.Run("absent", func(t *testing.T) {
		s, f := newMacStore(t)
		dir := t.TempDir()
		seedMacKey(t, f, dir, recID, randomKey(t))
		if st := s.Status(dir); st.Recovery != "absent" || st.RecoveryCreatedAt != "" {
			t.Fatalf("status %+v", st)
		}
	})
	t.Run("corrupt", func(t *testing.T) {
		w := newRecWorkspace(t)
		writeFile(t, w.dir, dbkey.RecoveryFile, []byte("{}"))
		if st := w.s.Status(w.dir); st.Recovery != "corrupt" || st.RecoveryCreatedAt != "" {
			t.Fatalf("status %+v", st)
		}
	})
	t.Run("other_key", func(t *testing.T) {
		w := newRecWorkspace(t)
		writeFile(t, w.dir, dbkey.SidecarFile, sidecarJSON(t, otherID, dbkey.KindMac))
		st := w.s.Status(w.dir)
		if st.Recovery != "other_key" {
			t.Fatalf("status %+v", st)
		}
		requireNoSecret(t, st, w)
	})
	t.Run("plaintext workspace", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "watchtower.db", plaintextPage)
		s, _ := newMacStore(t)
		if st := s.Status(dir); st.Recovery != "absent" {
			t.Fatalf("status %+v", st)
		}
	})
}

// TestStatus_RecoveryUnreadable: a recovery file that exists but cannot be
// read (permissions, an I/O error) is "unreadable", not "corrupt" (spec §8.1
// Stage 3 additions, O16 m10).
func TestStatus_RecoveryUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000-mode file")
	}
	w := newRecWorkspaceOn(t, dbkeytest.NewFakeKeychain(group))
	path := filepath.Join(w.dir, dbkey.RecoveryFile)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
	if st := w.s.Status(w.dir); st.Recovery != "unreadable" || st.RecoveryCreatedAt != "" {
		t.Fatalf("status %+v", st)
	}
}

// requireNoSecret: no field of st carries the phrase or the ciphertext.
func requireNoSecret(t *testing.T, st dbkey.Status, w recWorkspace) {
	t.Helper()
	text := fmt.Sprintf("%#v", st)
	ct, _ := recoveryFields(t, w.dir)["ciphertext"].(string)
	for name, secret := range map[string]string{
		"phrase":     w.phrase,
		"normalized": strings.ReplaceAll(w.phrase, "-", ""),
		"ciphertext": ct,
		"key":        hex.EncodeToString(w.key),
	} {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("Status carries the %s", name)
		}
	}
}
