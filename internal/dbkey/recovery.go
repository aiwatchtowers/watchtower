package dbkey

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/dbfile"
)

// The recovery file's format (spec §5.8). Swift reads the header only, with
// the same rules (internal/dbkey/testdata/recovery_fixture.json pins them).
const (
	RecoveryFormat        = 1
	RecoveryKDF           = "pbkdf2-sha256"
	RecoveryIterations    = 600_000
	RecoveryMinIterations = 600_000
	RecoveryMaxIterations = 5_000_000
	RecoveryAEAD          = "aes-256-gcm"
	RecoverySaltLen       = 32
	RecoveryNonceLen      = 12
	RecoveryAADPrefix     = "watchtower-dbkey-recovery"
)

// recoveryCiphertextLen is the sealed DB key: 32 bytes and the 16-byte tag.
const recoveryCiphertextLen = KeyLen + 16

// recoveryTmpFile is the temporary file a create writes before its rename.
const recoveryTmpFile = RecoveryFile + ".tmp"

// sidecarTmpFile is the temporary file an unlock writes dbkey.json through.
const sidecarTmpFile = SidecarFile + ".tmp"

// mainDatabaseFile is the database an unlocked key must open.
const mainDatabaseFile = "watchtower.db"

// renameFile is os.Rename; a seam for the crash-before-rename test.
var renameFile = os.Rename

// deriveRecoveryKey is PBKDF2-HMAC-SHA256 to 32 bytes; a seam so tests can
// run on a cheaper derivation (the fixture test and one round trip keep the
// real one).
var deriveRecoveryKey = func(phrase string, salt []byte, iterations int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, phrase, salt, iterations, 32)
}

// RecoveryHeader is dbkey.recovery without its ciphertext. It holds no
// secret.
type RecoveryHeader struct {
	Format     int
	KeyID      string
	KDF        string
	Iterations int
	Salt       []byte
	AEAD       string
	Nonce      []byte
	// CreatedAt is RFC 3339 UTC.
	CreatedAt string
}

// recoveryJSON is the file on disk, in the spec's field order.
type recoveryJSON struct {
	Format     int    `json:"format"`
	KeyID      string `json:"key_id"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       string `json:"salt"`
	AEAD       string `json:"aead"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	CreatedAt  string `json:"created_at"`
}

// ReadRecovery reads dir/dbkey.recovery's header and checks every header
// rule. A missing file is ErrRecoveryMissing; one that breaks a rule is
// ErrRecoveryCorrupt. It never decrypts.
func ReadRecovery(dir string) (RecoveryHeader, error) {
	h, _, err := readRecovery(dir)
	return h, err
}

// readRecovery is ReadRecovery with the ciphertext.
func readRecovery(dir string) (RecoveryHeader, []byte, error) {
	data, err := os.ReadFile(filepath.Join(dir, RecoveryFile))
	if errors.Is(err, fs.ErrNotExist) {
		return RecoveryHeader{}, nil, fmt.Errorf("%w: %w", ErrRecoveryMissing, err)
	}
	if err != nil {
		return RecoveryHeader{}, nil, fmt.Errorf("dbkey: read %s: %w", RecoveryFile, err)
	}
	return parseRecovery(data)
}

func parseRecovery(data []byte) (RecoveryHeader, []byte, error) {
	var f recoveryJSON
	if err := json.Unmarshal(data, &f); err != nil {
		return RecoveryHeader{}, nil, fmt.Errorf("%w: %w", ErrRecoveryCorrupt, err)
	}
	corrupt := func(format string, args ...any) (RecoveryHeader, []byte, error) {
		return RecoveryHeader{}, nil, fmt.Errorf("%w: "+format, append([]any{ErrRecoveryCorrupt}, args...)...)
	}
	switch {
	case f.Format != RecoveryFormat:
		return corrupt("format %d", f.Format)
	case !validKeyID(f.KeyID):
		return corrupt("key id %q", f.KeyID)
	case f.KDF != RecoveryKDF:
		return corrupt("kdf %q", f.KDF)
	case f.AEAD != RecoveryAEAD:
		return corrupt("aead %q", f.AEAD)
	case f.Iterations < RecoveryMinIterations || f.Iterations > RecoveryMaxIterations:
		return corrupt("iterations %d", f.Iterations)
	}
	if _, err := time.Parse(time.RFC3339, f.CreatedAt); err != nil {
		return corrupt("created_at %q", f.CreatedAt)
	}
	salt, err := decodeExact(f.Salt, RecoverySaltLen)
	if err != nil {
		return corrupt("salt: %v", err)
	}
	nonce, err := decodeExact(f.Nonce, RecoveryNonceLen)
	if err != nil {
		return corrupt("nonce: %v", err)
	}
	ct, err := decodeExact(f.Ciphertext, recoveryCiphertextLen)
	if err != nil {
		return corrupt("ciphertext: %v", err)
	}
	h := RecoveryHeader{Format: f.Format, KeyID: f.KeyID, KDF: f.KDF, Iterations: f.Iterations,
		Salt: salt, AEAD: f.AEAD, Nonce: nonce, CreatedAt: f.CreatedAt}
	return h, ct, nil
}

// decodeExact decodes standard base64 that must be n bytes.
func decodeExact(s string, n int) ([]byte, error) {
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, err
	}
	if len(b) != n {
		return nil, fmt.Errorf("%d bytes, want %d", len(b), n)
	}
	return b, nil
}

// recoveryAAD is the AEAD's associated data: the prefix and every header
// field but the nonce, joined by "\n", so editing any of them makes the open
// fail.
func recoveryAAD(h RecoveryHeader) []byte {
	return []byte(strings.Join([]string{
		RecoveryAADPrefix,
		strconv.Itoa(h.Format),
		h.KeyID,
		h.KDF,
		strconv.Itoa(h.Iterations),
		base64.StdEncoding.EncodeToString(h.Salt),
		h.AEAD,
		h.CreatedAt,
	}, "\n"))
}

// recoveryAEAD derives the file key from the phrase (already normalized)
// and h's salt and iterations. Go strings cannot be zeroed, so the copy
// crypto/pbkdf2 takes of the phrase is left to the garbage collector; the
// derived key is zeroed by the caller through the returned clear func.
func recoveryAEAD(normalized []byte, h RecoveryHeader) (cipher.AEAD, func(), error) {
	kek, err := deriveRecoveryKey(string(normalized), h.Salt, h.Iterations)
	if err != nil {
		return nil, nil, fmt.Errorf("dbkey: derive the recovery key: %w", err)
	}
	done := func() { clear(kek) }
	block, err := aes.NewCipher(kek)
	if err != nil {
		done()
		return nil, nil, fmt.Errorf("dbkey: recovery cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		done()
		return nil, nil, fmt.Errorf("dbkey: recovery cipher: %w", err)
	}
	return gcm, done, nil
}

// openRecovery normalizes phrase and opens ct under h. A malformed phrase is
// ErrNotAPhrase (before any derivation); one that does not open is
// ErrRecoveryPhrase. The caller zeroes the returned key.
func openRecovery(h RecoveryHeader, ct, phrase []byte) ([]byte, error) {
	norm, err := NormalizePhrase(phrase)
	if err != nil {
		return nil, err
	}
	defer clear(norm)
	gcm, done, err := recoveryAEAD(norm, h)
	if err != nil {
		return nil, err
	}
	defer done()
	key, err := gcm.Open(nil, h.Nonce, ct, recoveryAAD(h))
	if err != nil {
		return nil, ErrRecoveryPhrase
	}
	if len(key) != KeyLen {
		clear(key)
		return nil, ErrRecoveryPhrase
	}
	return key, nil
}

// sealRecovery is the file bytes for key under phrase and h (whose nonce and
// salt the caller drew).
func sealRecovery(h RecoveryHeader, key, phrase []byte) ([]byte, error) {
	norm, err := NormalizePhrase(phrase)
	if err != nil {
		return nil, err
	}
	defer clear(norm)
	gcm, done, err := recoveryAEAD(norm, h)
	if err != nil {
		return nil, err
	}
	defer done()
	ct := gcm.Seal(nil, h.Nonce, key, recoveryAAD(h))
	data, err := json.Marshal(recoveryJSON{
		Format: h.Format, KeyID: h.KeyID, KDF: h.KDF, Iterations: h.Iterations,
		Salt:       base64.StdEncoding.EncodeToString(h.Salt),
		AEAD:       h.AEAD,
		Nonce:      base64.StdEncoding.EncodeToString(h.Nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
		CreatedAt:  h.CreatedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("dbkey: encode %s: %w", RecoveryFile, err)
	}
	return data, nil
}

// RecoveryCreated is what CreateRecovery made. Phrase is shown once and
// never stored; the caller zeroes it.
type RecoveryCreated struct {
	Phrase    []byte
	CreatedAt string
	// Replaced: a recovery file was there before, and its phrase no longer
	// opens this one.
	Replaced bool
}

// CreateRecovery seals the workspace's mac key under a new phrase in
// dir/dbkey.recovery, replacing any file there. A dev key or a plaintext
// database is ErrRecoveryNotNeeded; a key that does not load returns its
// error as is. The file is written under dbkey.lock through a temporary file,
// an fsync, a rename and a directory fsync.
func (s *Store) CreateRecovery(dir string) (RecoveryCreated, error) {
	// Checked before the lock too, so a workspace that needs no phrase
	// gets no lock file.
	key, _, err := s.recoverySource(dir)
	if err != nil {
		return RecoveryCreated{}, err
	}
	clear(key)
	unlock, err := s.lock(dir)
	if err != nil {
		return RecoveryCreated{}, err
	}
	defer unlock()
	key, sc, err := s.recoverySource(dir)
	if err != nil {
		return RecoveryCreated{}, err
	}
	defer clear(key)

	phrase, err := NewPhrase(s.rand)
	if err != nil {
		return RecoveryCreated{}, err
	}
	created, err := s.writeRecovery(dir, sc.KeyID, key, phrase)
	if err != nil {
		clear(phrase)
		return RecoveryCreated{}, err
	}
	return created, nil
}

// recoverySource is the key CreateRecovery seals and its sidecar: a mac
// key that loads. The caller zeroes the key.
func (s *Store) recoverySource(dir string) ([]byte, Sidecar, error) {
	sc, err := ReadSidecar(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		encrypted, eerr := encryptedPresent(dir)
		if eerr != nil {
			return nil, Sidecar{}, eerr
		}
		if !encrypted {
			return nil, Sidecar{}, fmt.Errorf("%w: the database is not encrypted", ErrRecoveryNotNeeded)
		}
		return nil, Sidecar{}, fmt.Errorf("%w: encrypted database without %s", ErrKeyMissing, SidecarFile)
	case err != nil:
		return nil, Sidecar{}, err
	case sc.Kind == KindDev:
		return nil, Sidecar{}, fmt.Errorf("%w: a development key moves with the folder", ErrRecoveryNotNeeded)
	}
	// A key beside a plaintext database seals the sign-ins only: the phrase
	// would open nothing the folder does not already show.
	state, err := dbfile.Classify(filepath.Join(dir, mainDatabaseFile))
	if err != nil {
		return nil, Sidecar{}, err
	}
	if state == dbfile.Plaintext {
		return nil, Sidecar{}, ErrRecoveryPlaintext
	}
	key, err := s.keyFor(dir, sc)
	if err != nil {
		return nil, Sidecar{}, err
	}
	return key, sc, nil
}

// writeRecovery seals key under phrase with a fresh salt and nonce and
// replaces dir/dbkey.recovery. The caller holds the lock.
func (s *Store) writeRecovery(dir, keyID string, key, phrase []byte) (RecoveryCreated, error) {
	h := RecoveryHeader{Format: RecoveryFormat, KeyID: keyID, KDF: RecoveryKDF,
		Iterations: RecoveryIterations, AEAD: RecoveryAEAD,
		Salt: make([]byte, RecoverySaltLen), Nonce: make([]byte, RecoveryNonceLen),
		CreatedAt: s.now().UTC().Format(time.RFC3339)}
	if _, err := io.ReadFull(s.rand, h.Salt); err != nil {
		return RecoveryCreated{}, fmt.Errorf("dbkey: random salt: %w", err)
	}
	if _, err := io.ReadFull(s.rand, h.Nonce); err != nil {
		return RecoveryCreated{}, fmt.Errorf("dbkey: random nonce: %w", err)
	}
	data, err := sealRecovery(h, key, phrase)
	if err != nil {
		return RecoveryCreated{}, err
	}
	path := filepath.Join(dir, RecoveryFile)
	replaced := false
	switch _, err := os.Lstat(path); {
	case err == nil:
		replaced = true
	case !errors.Is(err, fs.ErrNotExist):
		return RecoveryCreated{}, fmt.Errorf("dbkey: stat %s: %w", RecoveryFile, err)
	}
	if err := replaceFile(dir, RecoveryFile, recoveryTmpFile, data); err != nil {
		return RecoveryCreated{}, err
	}
	return RecoveryCreated{Phrase: phrase, CreatedAt: h.CreatedAt, Replaced: replaced}, nil
}

// replaceFile writes data to dir/tmp (0600, a leftover removed first),
// fsyncs it, renames it over dir/name and fsyncs dir. A failed rename removes
// the temporary file and leaves name as it was.
func replaceFile(dir, name, tmp string, data []byte) error {
	tmpPath := filepath.Join(dir, tmp)
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dbkey: remove %s: %w", tmp, err)
	}
	if err := writeNewFile(tmpPath, data); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := renameFile(tmpPath, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("dbkey: rename %s: %w", name, err)
	}
	return syncDir(dir)
}

// ForgetRecovery removes dir/dbkey.recovery under the lock and fsyncs dir.
// No file is removed false, nil.
func (s *Store) ForgetRecovery(dir string) (removed bool, err error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := os.Remove(filepath.Join(dir, RecoveryFile)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("dbkey: remove %s: %w", RecoveryFile, err)
	}
	return true, syncDir(dir)
}

// UnlockResult is what an unlock did.
type UnlockResult struct {
	// AlreadyUnlocked: the key already loads on this Mac; nothing was read
	// or written.
	AlreadyUnlocked bool
	// SidecarWritten: this unlock installed the key and rewrote dbkey.json.
	SidecarWritten bool
}

// unlockPlan is what steps 1–5 found: the recovery file to open and the
// sidecar it must match (hasSidecar false: none, the file's key id is used).
type unlockPlan struct {
	group      string
	sc         Sidecar
	hasSidecar bool
	header     RecoveryHeader
	ct         []byte
}

// UnlockPrecheck runs Unlock's steps 1–5 without the lock and writes
// nothing, so a caller learns of a recovery file that is missing, damaged or
// another key's (and of "not needed", "already unlocked" and a loaded key
// that does not open the database) before it asks for the phrase. verify is
// Unlock's. Unlock runs them again under the lock.
func (s *Store) UnlockPrecheck(dir string, verify func(key []byte) error) (UnlockResult, error) {
	_, already, err := s.unlockCheck(dir, verify)
	if err != nil {
		return UnlockResult{}, err
	}
	return UnlockResult{AlreadyUnlocked: already}, nil
}

// unlockCheck is steps 1–5 of an unlock (spec §5.8).
func (s *Store) unlockCheck(dir string, verify func(key []byte) error) (unlockPlan, bool, error) {
	// 1. Files only: a dev key or a plaintext database needs no phrase.
	sc, scErr := ReadSidecar(dir)
	hasSidecar := scErr == nil
	if hasSidecar && sc.Kind == KindDev {
		return unlockPlan{}, false, fmt.Errorf("%w: a development key moves with the folder", ErrRecoveryNotNeeded)
	}
	state, err := dbfile.Classify(filepath.Join(dir, mainDatabaseFile))
	if err != nil {
		return unlockPlan{}, false, err
	}
	if state == dbfile.Plaintext {
		return unlockPlan{}, false, fmt.Errorf("%w: the database is not encrypted", ErrRecoveryNotNeeded)
	}
	// 2. The entitlement, before any other Keychain call.
	group, err := s.accessGroup()
	if err != nil {
		return unlockPlan{}, false, err
	}
	// 3. A key that loads and opens watchtower.db: already unlocked. A key
	// that loads but does not open it is ErrLoadedKeyWrong (a phrase cannot
	// help). Only a missing key goes on; any other failure (a locked
	// Keychain) is returned, so an unlock never replaces a key that is only
	// unavailable for now.
	key, err := s.Existing(dir)
	if err == nil {
		verr := verify(key)
		clear(key)
		switch {
		case verr == nil:
			return unlockPlan{}, true, nil
		case errors.Is(verr, ErrRecoveryOtherKey):
			return unlockPlan{}, false, fmt.Errorf("%w (%v)", ErrLoadedKeyWrong, verr)
		}
		return unlockPlan{}, false, fmt.Errorf("dbkey: checking this Mac's key on %s: %w", mainDatabaseFile, verr)
	}
	if !errors.Is(err, ErrKeyMissing) {
		return unlockPlan{}, false, err
	}
	// 4. The recovery file.
	h, ct, err := readRecovery(dir)
	if err != nil {
		return unlockPlan{}, false, err
	}
	// 5. Its key id against the sidecar's.
	if hasSidecar && subtle.ConstantTimeCompare([]byte(h.KeyID), []byte(sc.KeyID)) != 1 {
		return unlockPlan{}, false, fmt.Errorf("%w: it names another key than %s", ErrRecoveryOtherKey, SidecarFile)
	}
	return unlockPlan{group: group, sc: sc, hasSidecar: hasSidecar, header: h, ct: ct}, false, nil
}

// accessGroup is the Keychain access group, or ErrNoEntitlement (as load
// reports it).
func (s *Store) accessGroup() (string, error) {
	if s.kc == nil {
		return "", ErrNoEntitlement
	}
	group, err := s.kc.AccessGroup()
	if err != nil {
		if errors.Is(err, ErrNoEntitlement) {
			return "", err
		}
		return "", fmt.Errorf("%w (%w)", ErrNoEntitlement, err)
	}
	return group, nil
}

// Unlock installs the key dir/dbkey.recovery holds under phrase on this Mac
// (spec §5.8). Under dbkey.lock it runs steps 1–5 again, opens the file,
// has verify prove the key opens watchtower.db (verify returns an error
// wrapping ErrRecoveryOtherKey when the key does not open it; any other
// error is returned as is and is never read as another database's key), replaces any half-made
// Keychain items under the key id with a new SE key and wrapped item, and
// rewrites dbkey.json with restored_at. The recovery file stays. phrase is
// zeroed on return, as is every key buffer the unlock made.
func (s *Store) Unlock(dir string, phrase []byte, verify func(key []byte) error) (UnlockResult, error) {
	defer clear(phrase)
	unlock, err := s.lock(dir)
	if err != nil {
		return UnlockResult{}, err
	}
	defer unlock()
	plan, already, err := s.unlockCheck(dir, verify)
	if err != nil {
		return UnlockResult{}, err
	}
	if already {
		return UnlockResult{AlreadyUnlocked: true}, nil
	}
	// 6–7. Normalize, derive, open.
	key, err := openRecovery(plan.header, plan.ct, phrase)
	if err != nil {
		return UnlockResult{}, err
	}
	defer clear(key)
	// 8. The key must open the database before anything is written.
	if err := verify(key); err != nil {
		if errors.Is(err, ErrRecoveryOtherKey) {
			return UnlockResult{}, err
		}
		// I/O, a busy file, no watchtower.db: not another database's key.
		return UnlockResult{}, fmt.Errorf("dbkey: checking the recovered key on %s: %w", mainDatabaseFile, err)
	}
	keyID := plan.header.KeyID
	// 9. This Mac's SE key and wrapped item for the same DB key.
	if err := s.installKey(plan.group, keyID, key); err != nil {
		return UnlockResult{}, err
	}
	// 10. The sidecar, then a read back through Existing.
	now := s.now().UTC().Format(time.RFC3339)
	sc := Sidecar{Format: SidecarFormat, KeyID: keyID, Kind: KindMac, CreatedAt: now, RestoredAt: now}
	if plan.hasSidecar {
		sc.CreatedAt = plan.sc.CreatedAt
	}
	data, err := json.Marshal(sc)
	if err != nil {
		return UnlockResult{}, fmt.Errorf("dbkey: encode sidecar: %w", err)
	}
	if err := replaceFile(dir, SidecarFile, sidecarTmpFile, data); err != nil {
		return UnlockResult{}, err
	}
	s.forget(dir)
	got, err := s.Existing(dir)
	if err != nil {
		return UnlockResult{}, err
	}
	defer clear(got)
	if subtle.ConstantTimeCompare(got, key) != 1 {
		return UnlockResult{}, fmt.Errorf("%w: the installed key does not read back", ErrKeychain)
	}
	return UnlockResult{SidecarWritten: true}, nil
}

// installKey deletes any SE key and wrapped item left under keyID by a
// crashed attempt, then creates this Mac's SE key and wraps key under it. A
// failure deletes what this attempt made and returns the error.
func (s *Store) installKey(group, keyID string, key []byte) error {
	tag := SETagPrefix + keyID
	if err := s.kc.DeleteSEKey(group, tag); err != nil && !errors.Is(err, ErrKeyMissing) {
		return err
	}
	if err := s.kc.DeleteWrapped(group, keyID); err != nil && !errors.Is(err, ErrKeyMissing) {
		return err
	}
	if err := s.kc.CreateSEKey(group, tag); err != nil {
		return err
	}
	if err := s.wrapAndStore(group, tag, keyID, key); err != nil {
		if derr := s.kc.DeleteSEKey(group, tag); derr != nil && !errors.Is(derr, ErrKeyMissing) {
			return errors.Join(err, derr)
		}
		return err
	}
	return nil
}

// forget drops (and zeroes) dir's cached key.
func (s *Store) forget(dir string) {
	dir = cacheKey(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.cache[dir]; ok {
		clear(c.key)
		delete(s.cache, dir)
	}
}

// recoveryState is Status.Recovery for dir, the recovery file's created_at
// when its header parses. A file that exists but cannot be read
// (permissions, an I/O error) is "unreadable", not "corrupt" (spec §8.1
// Stage 3 additions, O16 m10).
func recoveryState(dir, ownID string) (state, createdAt string) {
	h, err := ReadRecovery(dir)
	switch {
	case errors.Is(err, ErrRecoveryMissing):
		return "absent", ""
	case errors.Is(err, ErrRecoveryCorrupt):
		return "corrupt", ""
	case err != nil:
		return "unreadable", ""
	case ownID != "" && h.KeyID != ownID:
		return "other_key", h.CreatedAt
	}
	return "ready", h.CreatedAt
}
