package dbencrypt

import (
	"errors"
	"os"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/secretstore"
)

// The sealed sign-ins in account_secrets through an encryption, a restore of
// the unencrypted copy and a lost key.

const (
	secretValue  = `{"access_token":"acme-sample"}`
	secretValue2 = `{"access_token":"acme-second"}`
)

// saveSecret saves a sign-in with the installed key source.
func (w *ws) saveSecret(id int64, value string) error {
	stored, err := db.NewSecretBackend(nil).Put(w.dir, secretstore.SlackToken, id, []byte(value), time.Time{})
	if err == nil && !stored {
		err = errors.New("not stored")
	}
	return err
}

func (w *ws) mustSaveSecret(id int64, value string) {
	w.t.Helper()
	if err := w.saveSecret(id, value); err != nil {
		w.t.Fatalf("saving sign-in %d: %v", id, err)
	}
}

func (w *ws) assertSecret(id int64, want string) {
	w.t.Helper()
	got, _, err := db.NewSecretBackend(nil).Get(w.dir, secretstore.SlackToken, id)
	if err != nil || string(got) != want {
		w.t.Errorf("sign-in %d = %d bytes, %v; want the saved one", id, len(got), err)
	}
}

func (w *ws) assertSignInAgain(id int64) {
	w.t.Helper()
	_, _, err := db.NewSecretBackend(nil).Get(w.dir, secretstore.SlackToken, id)
	if !errors.Is(err, secretstore.ErrSignInAgain) || errors.Is(err, secretstore.ErrUnavailable) {
		w.t.Errorf("sign-in %d: %v; want ErrSignInAgain", id, err)
	}
}

func (w *ws) assertAllEncrypted() {
	w.t.Helper()
	for _, name := range Files {
		w.assertState(name, dbfile.Encrypted)
	}
	w.assertNoLeftovers()
}

// F13: a sign-in saved on a plaintext database opens after the encryption,
// whether the run went through or stopped anywhere and was finished later.
func TestSecretsSurviveEncryption(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		w := plainWorkspace(t)
		w.mustSaveSecret(1, secretValue)
		w.restart()
		w.mustRun()
		w.assertAllEncrypted()
		w.assertSecret(1, secretValue)
		w.restart()
		w.assertSecret(1, secretValue)
	})
	// Not stageCommit: the save committed the key already.
	for _, at := range []stage{stageDeleteMode, stageExported, stageVerified, stageSwapped, stageRetire, stageZeroed, stageUnlinked} {
		t.Run("stopped at "+string(at), func(t *testing.T) {
			w := plainWorkspace(t)
			w.mustSaveSecret(1, secretValue)
			w.crashAt(at, Files[0])
			w.restart()
			w.assertSecret(1, secretValue)
			w.mustRun()
			w.assertAllEncrypted()
			w.assertSecret(1, secretValue)
		})
	}
}

// blockingKeys is a key source whose ForNew waits for release: a sign-in
// save that has the database open and has not written yet.
type blockingKeys struct {
	db.KeySource
	asked, release chan struct{}
}

func (k blockingKeys) ForNew(dir string) ([]byte, error) {
	close(k.asked)
	<-k.release
	return k.KeySource.ForNew(dir)
}

// A save never reports success for a row that only the old file holds.
func TestSecretSaveDuringEncryptSwap(t *testing.T) {
	t.Run("the save has the database open", func(t *testing.T) {
		w := plainWorkspace(t)
		keys := blockingKeys{KeySource: w.store, asked: make(chan struct{}), release: make(chan struct{})}
		saved := make(chan error, 1)
		go func() {
			_, err := db.NewSecretBackend(keys).Put(w.dir, secretstore.SlackToken, 1, []byte(secretValue), time.Time{})
			saved <- err
		}()
		<-keys.asked
		_, runErr := w.run()
		close(keys.release)
		if err := <-saved; err != nil {
			t.Errorf("the save: %v", err)
		}
		if !errors.Is(runErr, ErrInUse) {
			t.Fatalf("Run = %v; want ErrInUse while the save has the file open", runErr)
		}
		w.restart()
		w.mustRun()
		w.assertAllEncrypted()
		w.assertSecret(1, secretValue)
	})
	// The save starts while the run holds the old file and ends after the swap.
	for _, at := range []stage{stageExported, stageVerified} {
		t.Run("the save starts at "+string(at), func(t *testing.T) {
			w := plainWorkspace(t)
			w.mustSaveSecret(1, secretValue)
			saved := make(chan error, 1)
			setHook(t, func(s stage, name string) error {
				if s == at && name == Files[0] {
					started := make(chan struct{})
					go func() {
						close(started)
						saved <- w.saveSecret(2, secretValue2)
					}()
					<-started
				}
				return nil
			})
			_, runErr := w.run()
			saveErr := <-saved
			hook = nil
			if runErr != nil {
				w.restart()
				w.mustRun()
			}
			w.assertAllEncrypted()
			w.assertSecret(1, secretValue)
			if saveErr == nil {
				w.assertSecret(2, secretValue2)
			}
			w.mustSaveSecret(2, secretValue2)
			w.assertSecret(2, secretValue2)
		})
	}
}

// F18: the restore sets the lost key aside, so its sign-ins are gone and new
// ones work.
func TestSecretsAfterRestorePlaintext(t *testing.T) {
	setRestoreNow(t, restoreTime)
	w := plainWorkspace(t)
	w.mustSaveSecret(1, secretValue)
	w.mustSaveSecret(2, secretValue)
	w.crashAt(stageSwapped, Files[0])
	w.kc.Wipe()
	w.restart()
	if res, err := w.restore(); err != nil || !res.Restored {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	w.assertState(Files[0], dbfile.Plaintext)
	w.assertSignInAgain(1)
	w.assertSignInAgain(2)
	w.mustSaveSecret(1, secretValue2)
	w.restart()
	w.assertSecret(1, secretValue2)
	w.assertSignInAgain(2)
}

// F15: a plaintext folder that arrived on another Mac without its key.
func TestPlaintextFolderOnANewMac(t *testing.T) {
	newMac := func(t *testing.T) *ws {
		w := plainWorkspace(t)
		w.mustSaveSecret(1, secretValue)
		w.kc = dbkeytest.NewFakeKeychain(testGroup)
		w.restart()
		w.assertSignInAgain(1)
		// Its key is not here, and a phrase is refused beside a plaintext
		// database anyway.
		if _, err := w.store.CreateRecovery(w.dir); !errors.Is(err, dbkey.ErrRecoveryNotNeeded) {
			t.Errorf("CreateRecovery = %v; want ErrRecoveryNotNeeded", err)
		}
		return w
	}
	t.Run("sign in, then encrypt", func(t *testing.T) {
		w := newMac(t)
		w.mustSaveSecret(1, secretValue2)
		w.assertSecret(1, secretValue2)
		w.mustRun()
		w.assertAllEncrypted()
		w.assertSecret(1, secretValue2)
	})
	t.Run("encrypt, then sign in", func(t *testing.T) {
		w := newMac(t)
		w.mustRun()
		w.assertAllEncrypted()
		w.assertSignInAgain(1)
		w.mustSaveSecret(1, secretValue2)
		w.assertSecret(1, secretValue2)
	})
}

// An old plaintext database on a platform with no Keychain (or an unentitled
// build) is encrypted with a key file.
func TestEncryptWithADevKey(t *testing.T) {
	for name, kc := range map[string]dbkey.Keychain{"no keychain": nil, "no entitlement": dbkeytest.NoEntitlement()} {
		t.Run(name, func(t *testing.T) {
			w := plainWorkspace(t)
			w.install(dbkey.NewStore(kc))
			if c := checkReadsOnly(t, w, w.opts()); !c.Due || c.Skipped != "" || c.Reason != "plaintext" {
				t.Fatalf("CheckDir before = %+v; want due", c)
			}
			res := w.mustRun()
			if !res.Encrypted || w.sidecar().Kind != dbkey.KindDev {
				t.Errorf("Run = %+v, sidecar %+v; want a dev key", res, w.sidecar())
			}
			w.assertAllEncrypted()
			w.install(dbkey.NewStore(kc))
			w.assertRowsIntact()
			if c := checkReadsOnly(t, w, w.opts()); c.Due || c.Skipped != "" {
				t.Errorf("CheckDir after = %+v; want not due", c)
			}
		})
	}
}

const lostKeyID = "00112233445566778899aabbccddeeff"

// A key that can never load beside a plaintext database is replaced by the
// run itself; beside an encrypted one, or while it may still load, nothing
// changes.
func TestEncryptReplacesALostKey(t *testing.T) {
	replaced := func(t *testing.T, w *ws, kind dbkey.Kind) {
		t.Helper()
		if c := checkReadsOnly(t, w, w.opts()); !c.Due {
			t.Errorf("CheckDir = %+v; want due", c)
		}
		w.mustRun()
		w.assertAllEncrypted()
		if sc := w.sidecar(); sc.Kind != kind || sc.KeyID == lostKeyID {
			t.Errorf("sidecar %+v; want a new %s key", sc, kind)
		}
		w.assertRowsIntact()
	}
	for _, file := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
		t.Run("on a Mac, "+file, func(t *testing.T) {
			w := plainWorkspace(t)
			writeSidecar(t, w.dir, file, lostKeyID, dbkey.KindMac)
			replaced(t, w, dbkey.KindMac)
		})
		t.Run("a Mac's folder without a keychain, "+file, func(t *testing.T) {
			w := plainWorkspace(t)
			writeSidecar(t, w.dir, file, lostKeyID, dbkey.KindMac)
			w.install(dbkey.NewStore(nil))
			replaced(t, w, dbkey.KindDev)
		})
		t.Run("a Mac's encrypted folder without a keychain, "+file, func(t *testing.T) {
			w := encryptedWatchtower(t, dbkeytest.NewFakeKeychain(testGroup))
			if file == dbkey.PendingFile {
				id := w.sidecar().KeyID
				if err := os.Remove(w.path(dbkey.SidecarFile)); err != nil {
					t.Fatal(err)
				}
				writeSidecar(t, w.dir, file, id, dbkey.KindMac)
			}
			w.install(dbkey.NewStore(nil))
			before := snapshot(t, w.dir)
			if _, err := w.run(); !errors.Is(err, dbkey.ErrNoEntitlement) || errors.Is(err, dbkey.ErrKeyMissing) {
				t.Errorf("Run = %v; want ErrNoEntitlement and no ErrKeyMissing", err)
			}
			assertSnapshot(t, w.dir, before)
		})
	}
	// ForNew drops such a key; the run must follow the same rule.
	t.Run("a damaged dev pending key", func(t *testing.T) {
		w := plainWorkspace(t)
		writeSidecar(t, w.dir, dbkey.PendingFile, lostKeyID, dbkey.KindDev)
		writeFile(t, w.path(dbkey.DevKeyFile), "short")
		w.install(dbkey.NewStore(nil))
		replaced(t, w, dbkey.KindDev)
	})
	for _, file := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
		t.Run("a locked keychain, "+file, func(t *testing.T) {
			w := plainWorkspace(t)
			writeSidecar(t, w.dir, file, lostKeyID, dbkey.KindMac)
			w.kc.Fail("GetWrapped", dbkey.ErrLocked)
			before := snapshot(t, w.dir)
			if _, err := w.run(); !errors.Is(err, dbkey.ErrLocked) {
				t.Errorf("Run = %v; want ErrLocked", err)
			}
			assertSnapshot(t, w.dir, before)
		})
	}
	// The set-aside files stay when the run stops, and the next one ends it.
	t.Run("stopped after the lost key was set aside", func(t *testing.T) {
		w := plainWorkspace(t)
		writeSidecar(t, w.dir, dbkey.SidecarFile, lostKeyID, dbkey.KindMac)
		w.crashAt(stageExported, Files[0])
		first := w.pendingSidecar().KeyID
		w.restart()
		w.mustRun()
		w.assertAllEncrypted()
		if got := w.sidecar().KeyID; got != first {
			t.Errorf("key %s, want the first run's %s", got, first)
		}
	})
}
