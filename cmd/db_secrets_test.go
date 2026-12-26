package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

// The sealed sign-ins through the key commands: a new Mac with its recovery
// phrase, Start Fresh, and what `db key status` says about them.

const (
	keySecretValue  = `{"access_token":"acme-sample"}`
	keySecretValue2 = `{"access_token":"acme-second"}`
)

// saveSecret saves sign-in 1 through the installed key store.
func (w keyWorkspace) saveSecret(t *testing.T, value string) {
	t.Helper()
	stored, err := secretBackend().Put(w.dir, secretstore.GoogleToken, 1, []byte(value), time.Time{})
	require.NoError(t, err)
	require.True(t, stored)
}

func (w keyWorkspace) secret() (string, error) {
	value, _, err := secretBackend().Get(w.dir, secretstore.GoogleToken, 1)
	return string(value), err
}

// TestSecretsOpenAfterUnlockOnANewMac (F14): the phrase gives the database
// its key back, and the sign-ins with it.
func TestSecretsOpenAfterUnlockOnANewMac(t *testing.T) {
	r := newRecoveryWS(t)
	r.saveSecret(t, keySecretValue)
	phrase := r.create(t)
	r.moveToNewMac(t)
	_, err := r.secret()
	require.ErrorIs(t, err, secretstore.ErrSignInAgain)

	code, stdout, stderr := r.unlock(t, phrase)
	require.Equal(t, 0, code, "stdout %q, stderr %q", stdout, stderr)
	got, err := r.secret()
	require.NoError(t, err)
	assert.Equal(t, keySecretValue, got)
}

// TestSecretsAfterStartFresh (F11): the new workspace has no old sign-in and
// takes a new one.
func TestSecretsAfterStartFresh(t *testing.T) {
	startFreshSeams(t, false)
	w := newKeyWorkspace(t)
	kc := w.macWorkspace(t)
	withTestKeyStore(t, dbkey.NewStore(kc))
	w.saveSecret(t, keySecretValue)
	kc.Wipe()
	withTestKeyStore(t, dbkey.NewStore(kc))
	_, err := w.secret()
	require.ErrorIs(t, err, secretstore.ErrSignInAgain)

	code, stdout, stderr := runStartFresh(t, true)
	require.Equal(t, 0, code, "stdout %q, stderr %q", stdout, stderr)
	db.LeaveTestFileUnseeded(w.dbPath)
	d, err := db.Open(w.dbPath)
	require.NoError(t, err)
	require.True(t, d.Keyed())
	require.NoError(t, d.Close())
	_, err = w.secret()
	require.ErrorIs(t, err, os.ErrNotExist, "no sign-in came over")
	w.saveSecret(t, keySecretValue2)
	got, err := w.secret()
	require.NoError(t, err)
	assert.Equal(t, keySecretValue2, got)
}

// TestKeyStatusDatabaseLine (F20): the line starts from watchtower.db's own
// state: a key beside a plaintext database seals the sign-ins only.
func TestKeyStatusDatabaseLine(t *testing.T) {
	linux := func() *dbkey.Store { return dbkey.NewStore(nil) }
	plaintext := func(t *testing.T, w keyWorkspace) { withoutKeySourceDo(t, func() { w.writePlaintext(t) }) }
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, w keyWorkspace) *dbkey.Store
		want  string
	}{
		{"plaintext, mac key", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			plaintext(t, w)
			s := dbkey.NewStore(newFakeKeychain())
			withTestKeyStore(t, s)
			w.saveSecret(t, keySecretValue)
			return s
		}, "not encrypted, sign-ins are sealed"},
		{"plaintext, dev key", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			plaintext(t, w)
			withTestKeyStore(t, linux())
			w.saveSecret(t, keySecretValue)
			return linux()
		}, "not encrypted, sign-ins are sealed"},
		{"plaintext, no key", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			plaintext(t, w)
			return dbkey.NewStore(newFakeKeychain())
		}, "not encrypted"},
		{"plaintext, no key, no keychain", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			plaintext(t, w)
			return linux()
		}, "not encrypted"},
		{"encrypted, mac key", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			return dbkey.NewStore(w.macWorkspace(t))
		}, "encrypted, key bound to this Mac"},
		{"encrypted, dev key", func(t *testing.T, w keyWorkspace) *dbkey.Store {
			w.writeEncrypted(t, linux(), "watchtower.db")
			return linux()
		}, "encrypted, development key (not bound to this Mac)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			withTestKeyStore(t, c.setup(t, w))
			first, _, _ := strings.Cut(runDBKeyStatusCLI(t, false), "\n")
			assert.Equal(t, "Database: "+c.want, first)
		})
	}
}

// TestDBKeyRecovery_CreateBesideAPlaintextDatabase: with a key and a
// plaintext database the command says what to do first, and makes no file.
func TestDBKeyRecovery_CreateBesideAPlaintextDatabase(t *testing.T) {
	w := newKeyWorkspace(t)
	withoutKeySourceDo(t, func() { w.writePlaintext(t) })
	withTestKeyStore(t, dbkey.NewStore(newFakeKeychain()))
	w.saveSecret(t, keySecretValue)
	code, stdout, _ := runRecovery(t, nil, "create", "--json")
	require.Equal(t, 1, code)
	line := lastStartFreshLine(t, stdout)
	assert.Equal(t, "not_needed", line["error"])
	assert.Equal(t, recoverySentenceEncryptFirst, line["message"])
	assert.Contains(t, recoverySentenceEncryptFirst, "ncrypt the database first")
	assert.NoFileExists(t, filepath.Join(w.dir, dbkey.RecoveryFile))
}
