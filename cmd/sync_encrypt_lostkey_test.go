package cmd

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/dbencrypt"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
)

// The log line of a start on Linux whose key is lost (F26). The ways out it
// names are followed in sync_encrypt_test.go.

// Parts of the lost-key lines.
const (
	stillBothPlain = " The database is still unencrypted (watchtower.db and agentlog.db). "
	stillMainPlain = " The database is still unencrypted (watchtower.db). "
	mayNeedOldKey  = ", and sign-ins may need the old key."
	orNewKey       = ", or sign in to an account again, or run `watchtower db encrypt`"
	leaveOthers    = " Leave any other dbkey file as it is."
	// checkFirst begins every way with the old key files: they must not go over
	// a key made since.
	checkFirst = "Stop the background sync first. " +
		"If dbkey.json or dbkey.dev was made after this line was logged, or a dbkey file with .stale- in its name has appeared since, a new key is in use: change no dbkey file. " +
		"Otherwise, "
	pendingAlone = "dbkey.json.pending is there without a usable dbkey.dev: a key was not finished, or its file is lost"

	// An agentlog.db that the workspace's key does not open.
	agentLogOtherKey = "agentlog.db is encrypted with another key, or is damaged. "
	agentLogWayOut   = "Keep every file whose name starts with dbkey as it is. " +
		"To go on, stop the background sync, move agentlog.db, agentlog.db-wal, agentlog.db-shm and agentlog.db.encrypting (those that are there) out of the folder, and start it again. " +
		"agentlog.db holds only agent analytics, and a new one is made."
)

// Every combination of the two databases and the key files that a start can
// meet without a key, each with its exact line. watchtower.db holds a sign-in.
func TestDaemonLineForEveryLostKeyState(t *testing.T) {
	w := oldLinuxWorkspace(t)
	w.saveSecret(t, keySecretValue)
	read := func(name string) []byte {
		data, err := os.ReadFile(w.path(name))
		require.NoError(t, err)
		return data
	}
	plain := map[string][]byte{"watchtower.db": read("watchtower.db"), "agentlog.db": read("agentlog.db")}
	require.NoFileExists(t, w.dbPath+"-wal", "the file alone holds every row")
	w.openDaemon(t, 1, true)
	sealed := map[string][]byte{"watchtower.db": read("watchtower.db"), "agentlog.db": read("agentlog.db")}
	sidecar, dev, torn := read(dbkey.SidecarFile), read(dbkey.DevKeyFile), []byte(`{"format":`)

	const (
		beside        = "encrypted beside its original"
		agentLogPlain = " Still unencrypted: agentlog.db."
		encrypts      = "encrypts"
	)
	keys := []struct {
		name  string
		files map[string][]byte
		fact  string
		// put is the way with the old files after checkFirst; %s takes the two
		// others.
		put string
	}{
		{"none", nil, "dbkey.json and dbkey.dev are missing",
			"move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then put the old key files back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"dev only", map[string][]byte{dbkey.DevKeyFile: dev}, "dbkey.json is missing",
			"move any dbkey.json that is there out of the folder and keep it, then put the old dbkey.json back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"json only", map[string][]byte{dbkey.SidecarFile: sidecar}, "dbkey.dev is missing",
			"move any dbkey.dev that is there out of the folder and keep it, then put the old dbkey.dev back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"damaged json", map[string][]byte{dbkey.SidecarFile: torn, dbkey.DevKeyFile: dev}, "dbkey.json is damaged",
			"move any dbkey.json that is there out of the folder and keep it, then put the old dbkey.json back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"damaged dev", map[string][]byte{dbkey.SidecarFile: sidecar, dbkey.DevKeyFile: []byte("short")}, "dbkey.dev is damaged",
			"move any dbkey.dev that is there out of the folder and keep it, then put the old dbkey.dev back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"pending without dev", map[string][]byte{dbkey.PendingFile: sidecar}, pendingAlone,
			"move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then put the old key files back in the workspace folder%s. Leave any other dbkey file as it is."},
		{"torn pending", map[string][]byte{dbkey.PendingFile: torn}, pendingAlone,
			"move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then put the old key files back in the workspace folder%s. Leave any other dbkey file as it is."},
	}
	for _, main := range []string{"plaintext", "encrypted", "missing"} {
		for _, agent := range []string{"plaintext", "encrypted", beside, "missing"} {
			for _, key := range keys {
				threeWays, oldFiles := checkFirst+fmt.Sprintf(key.put, orNewKey), checkFirst+fmt.Sprintf(key.put, "")
				want := "" // nothing to do, nothing logged
				switch main + ", " + agent {
				case "plaintext, plaintext":
					want = key.fact + mayNeedOldKey + stillBothPlain + threeWays
				case "plaintext, missing":
					want = key.fact + mayNeedOldKey + stillMainPlain + threeWays
				case "plaintext, encrypted", "plaintext, " + beside:
					want = key.fact + mayNeedOldKey + stillMainPlain + oldFiles
				case "encrypted, plaintext":
					want = key.fact + "." + agentLogPlain
				case "encrypted, " + beside:
					want = key.fact + "."
				case "encrypted, encrypted", "encrypted, missing":
					if key.files[dbkey.PendingFile] != nil {
						want = key.fact + "."
					}
				case "missing, plaintext":
					want = key.fact + "." + agentLogPlain + " The next start of the background sync tries again."
					if key.name == "none" {
						want = encrypts // no key existed here: a first one is made
					}
				case "missing, " + beside:
					want = key.fact + ". " + oldFiles
				}
				t.Run(main+", "+agent+", "+key.name, func(t *testing.T) {
					restartKeys(t)
					dir := t.TempDir()
					put := func(name string, data []byte) {
						require.NoError(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
					}
					for name, state := range map[string]string{"watchtower.db": main, "agentlog.db": agent} {
						switch state {
						case "plaintext":
							put(name, plain[name])
						case "encrypted":
							put(name, sealed[name])
						case beside:
							put(name, sealed[name])
							put(name+".encrypting", plain[name])
						}
					}
					for name, data := range key.files {
						put(name, data)
					}
					var buf bytes.Buffer

					require.NoError(t, encryptAtDaemonStart(context.Background(), "linux", dir, keyStore(), log.New(&buf, "", 0)))

					got := strings.TrimPrefix(buf.String(), daemonEncryptStart+"\n")
					switch want {
					case "":
						assert.Empty(t, buf.String())
						return
					case encrypts:
						assert.Equal(t, "Encrypted agentlog.db.\n", got)
						return
					}
					assert.Equal(t, daemonEncryptFailed+want+"\n", got)
					if strings.Contains(got, "back in the workspace folder") {
						assertChecksFirst(t, got)
					}
					for name, data := range key.files {
						now, err := os.ReadFile(filepath.Join(dir, name))
						require.NoError(t, err)
						assert.True(t, bytes.Equal(data, now), name)
					}
				})
			}
		}
	}
}

// assertChecksFirst: before line moves or puts any dbkey file, it stops the
// sync and says how to see that a new key is in use. Then the files that are
// there move out before the old ones come back: a key made in the same second
// as the line looks older than it.
func assertChecksFirst(t *testing.T, line string) {
	t.Helper()
	before, after, ok := strings.Cut(line, "Otherwise, ")
	require.True(t, ok, "%q", line)
	_, rule, ok := strings.Cut(before, "Stop the background sync first. ")
	require.True(t, ok, "%q", line)
	for _, part := range []string{"made after this line was logged", ".stale-", "a new key is in use: change no dbkey file."} {
		assert.Contains(t, rule, part)
	}
	for _, act := range []string{"move the dbkey", "move any dbkey", "put the old "} {
		assert.NotContains(t, before, act)
	}
	assert.Regexp(t, `^move (any|the) dbkey.* out of the folder and keep (it|them), then put the old `, after)
	assert.Equal(t, 1, strings.Count(strings.ToLower(line), "stop the background sync"))
}

// With the bad files moved out and no sign-in, nothing of the old key is left:
// the next start makes a new key. The line of before must keep the old files
// from going over it.
func TestLostKeyLineOutlivedByAFirstKey(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"both damaged":                     {dbkey.SidecarFile: "{", dbkey.DevKeyFile: "short"},
		"dbkey.json damaged, no dbkey.dev": {dbkey.SidecarFile: "{"},
		"dbkey.dev damaged, no dbkey.json": {dbkey.DevKeyFile: "short"},
	} {
		t.Run(name, func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			for file, data := range files {
				require.NoError(t, os.WriteFile(w.path(file), []byte(data), 0o600))
			}
			_, line, ok := strings.Cut(w.openDaemon(t, 1, false), daemonEncryptFailed)
			require.True(t, ok)
			for file := range files {
				w.moveAway(t, file)
			}

			w.openDaemon(t, 1, true)

			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			assert.Len(t, keyFilesIn(t, w), 2, "a new key")
			assertChecksFirst(t, line)
		})
	}
}

// The move of an old sign-in file makes a new key with nobody signing in, and
// the next start encrypts with it. The old key file is kept.
func TestMovedSignInReplacesALostKey(t *testing.T) {
	for name, lost := range map[string][]string{
		"dbkey.json":               {dbkey.SidecarFile},
		"dbkey.dev":                {dbkey.DevKeyFile},
		"dbkey.json and dbkey.dev": {dbkey.SidecarFile, dbkey.DevKeyFile},
	} {
		t.Run(name+" lost", func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.saveSecret(t, keySecretValue)
			old, err := os.ReadFile(w.path(dbkey.DevKeyFile))
			require.NoError(t, err)
			for _, file := range lost {
				w.moveAway(t, file)
			}
			left := keyFilesIn(t, w)
			item := secretstore.Item{Dir: w.dir, Kind: secretstore.GoogleToken, AccountID: 2}
			signIn := w.path(item.Kind.FileName(item.AccountID))
			require.NoError(t, os.WriteFile(signIn, []byte(keySecretValue2), 0o600))
			assert.Contains(t, w.openDaemon(t, 1, false), daemonEncryptFailed+strings.Join(lost, " and ")+map[int]string{1: " is", 2: " are"}[len(lost)]+" missing")
			w.assertStates(t, dbfile.Plaintext, dbfile.Plaintext)
			assert.Equal(t, left, keyFilesIn(t, w), "the start changes no key file")
			restartKeys(t)

			assert.Equal(t, 1, secretstore.MoveAll(w.dir, t.Logf))

			made := keyFilesIn(t, w)
			for _, file := range []string{dbkey.SidecarFile, dbkey.DevKeyFile} {
				require.Contains(t, made, file)
				assert.NotEqual(t, left[file], made[file], "a new %s", file)
			}
			assert.NoFileExists(t, signIn)
			stale, err := filepath.Glob(w.path(dbkey.DevKeyFile + ".stale-*"))
			require.NoError(t, err)
			if slices.Contains(lost, dbkey.DevKeyFile) {
				assert.Empty(t, stale)
			} else {
				require.Len(t, stale, 1)
				kept, err := os.ReadFile(stale[0])
				require.NoError(t, err)
				assert.True(t, bytes.Equal(old, kept), "the old key is kept")
			}
			w.openDaemon(t, 1, true)
			assert.Equal(t, made, keyFilesIn(t, w), "the next start uses the new key")
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
			got, err := item.Load()
			require.NoError(t, err)
			assert.Equal(t, keySecretValue2, string(got))
		})
	}
}

// With no watchtower.db the open after the step makes a new one and its key,
// so the next start does encrypt agentlog.db, as the line says.
func TestDaemonNextStartWithoutAMainDatabase(t *testing.T) {
	for _, file := range []string{dbkey.SidecarFile, dbkey.DevKeyFile} {
		t.Run(file+" missing", func(t *testing.T) {
			w := oldLinuxWorkspace(t)
			w.saveSecret(t, keySecretValue)
			w.moveAway(t, file)
			w.moveAway(t, "watchtower.db")
			db.LeaveTestFileUnseeded(w.dbPath)

			assert.Contains(t, w.openDaemon(t, 0, true), "The next start of the background sync tries again.")
			w.assertStates(t, dbfile.Encrypted, dbfile.Plaintext)
			w.openDaemon(t, 0, true)
			w.assertStates(t, dbfile.Encrypted, dbfile.Encrypted)
		})
	}
}

// lostKeyLine is the line of a run in dir that ended with err.
func lostKeyLine(dir string, err error) string {
	var buf bytes.Buffer
	s := daemonEncryption{dir: dir, store: dbkey.NewStore(nil), logger: log.New(&buf, "", 0)}
	s.logFailure(dbencrypt.Result{}, err)
	return buf.String()
}

// The states a start seldom meets: more than one bad file, a Mac's files, and
// a pending file beside others.
func TestLostKeyLineForRareKeyFiles(t *testing.T) {
	const (
		id      = "0123456789abcdef0123456789abcdef"
		devJSON = `{"format":1,"key_id":"` + id + `","kind":"dev","created_at":"2026-01-01T00:00:00Z"}`
		macJSON = `{"format":1,"key_id":"` + id + `","kind":"mac","created_at":"2026-01-01T00:00:00Z"}`
		broken  = "{"
		goodKey = "0123456789abcdef0123456789abcdef"

		still    = mayNeedOldKey + stillBothPlain
		back     = " back in the workspace folder" + orNewKey + "."
		moveJSON = "move any dbkey.json that is there out of the folder and keep it, then "
		moveDev  = "move any dbkey.dev that is there out of the folder and keep it, then "
		moveBoth = "move any dbkey.json and dbkey.dev that are there out of the folder and keep them, then "
		moveAll  = "move the dbkey files that are there out of the folder and keep them, then "
	)
	for _, tc := range []struct {
		name  string
		files map[string]string
		// exposed: others can read dbkey.dev.
		exposed bool
		want    string
	}{
		{name: "damaged dbkey.json, no dbkey.dev", files: map[string]string{dbkey.SidecarFile: broken},
			want: "dbkey.json is damaged and dbkey.dev is missing" + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "both damaged", files: map[string]string{dbkey.SidecarFile: broken, dbkey.DevKeyFile: "short"},
			want: "dbkey.json and dbkey.dev are damaged" + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "damaged dbkey.dev alone", files: map[string]string{dbkey.DevKeyFile: "short"},
			want: "dbkey.json is missing and dbkey.dev is damaged" + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "a Mac's dbkey.json", files: map[string]string{dbkey.SidecarFile: macJSON},
			want: "dbkey.json is from a Mac and dbkey.dev is missing" + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "a Mac's dbkey.json beside a dbkey.dev", files: map[string]string{dbkey.SidecarFile: macJSON, dbkey.DevKeyFile: goodKey},
			want: "dbkey.json is from a Mac" + still + checkFirst + moveJSON + "put the old dbkey.json" + back + leaveOthers},
		{name: "a Mac's pending file", files: map[string]string{dbkey.PendingFile: macJSON},
			want: pendingAlone + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "a Mac's pending file beside a dbkey.dev", files: map[string]string{dbkey.PendingFile: macJSON, dbkey.DevKeyFile: goodKey},
			want: "dbkey.json is missing" + still + checkFirst + moveJSON + "put the old dbkey.json" + back + leaveOthers},
		{name: "a torn pending file with a damaged dbkey.dev", files: map[string]string{dbkey.PendingFile: broken, dbkey.DevKeyFile: "short"},
			want: pendingAlone + still + checkFirst + moveBoth + "put the old key files" + back + leaveOthers},
		{name: "a torn pending file beside a dbkey.dev", files: map[string]string{dbkey.PendingFile: broken, dbkey.DevKeyFile: goodKey},
			want: "dbkey.json is missing" + still + checkFirst + moveJSON + "put the old dbkey.json" + back + leaveOthers},
		{name: "a good pending file beside a damaged dbkey.json", files: map[string]string{dbkey.SidecarFile: broken, dbkey.PendingFile: devJSON, dbkey.DevKeyFile: goodKey},
			want: "dbkey.json is damaged" + still + checkFirst + moveJSON + "put the old dbkey.json" + back + leaveOthers},
		// Only a change during the start gets here: the step is silent about
		// an exposed file.
		{name: "no file looks bad", files: map[string]string{dbkey.SidecarFile: devJSON, dbkey.DevKeyFile: goodKey}, exposed: true,
			want: "the key does not load" + still + checkFirst + moveAll + "put the old key files" + back},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range dbencrypt.Files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("SQLite format 3\x00"), 0o600))
			}
			for name, data := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
			}
			if tc.exposed {
				keyWorkspace{dir: dir}.chmodKeyFile(t, 0o644)
			}
			_, err := dbkey.NewStore(nil).LoadPending(dir)
			require.Error(t, err)
			if tc.exposed {
				// No lost key by itself: the file became exposed after one.
				require.False(t, isLostKey(err))
				err = dbkey.ErrKeyMissing
			}

			assert.Equal(t, daemonEncryptFailed+tc.want+"\n", lostKeyLine(dir, err))
		})
	}
}

// The files changed between the failure and its line, or one of them cannot
// be read: a key that loads is called neither missing nor wrong without proof.
func TestLostKeyLineForAKeyThatLoads(t *testing.T) {
	const tryAgain = " The next start of the background sync tries again.\n"
	encrypted := func(t *testing.T) keyWorkspace {
		w := oldLinuxWorkspace(t)
		w.openDaemon(t, 1, true)
		return w
	}
	t.Run("it opens every file", func(t *testing.T) {
		w := encrypted(t)
		assert.Equal(t, daemonEncryptFailed+"the key failed at first, but it works now."+tryAgain, lostKeyLine(w.dir, dbkey.ErrKeyMissing))
	})
	t.Run("no file is encrypted", func(t *testing.T) {
		w := oldLinuxWorkspace(t)
		w.saveSecret(t, keySecretValue)
		assert.Equal(t, daemonEncryptFailed+"the key failed at first, but it works now."+
			strings.TrimSuffix(stillBothPlain, " ")+tryAgain, lostKeyLine(w.dir, dbkey.ErrKeyMissing))
	})
	for _, name := range dbencrypt.Files {
		t.Run(name+" cannot be read", func(t *testing.T) {
			w := encrypted(t)
			if name == "watchtower.db" {
				w.swapAgentLog(t, false) // alone no proof that the key is watchtower.db's
			}
			w.moveAway(t, name)
			require.NoError(t, os.Mkdir(w.path(name), 0o700))
			assert.Equal(t, daemonEncryptFailed+"Watchtower could not check whether the key opens "+name+"."+tryAgain, lostKeyLine(w.dir, dbkey.ErrKeyMissing))
		})
	}
	for _, name := range dbencrypt.Files {
		// VerifyKey fails as for a busy file, but without that file's wait.
		t.Run(name+" cannot be opened now", func(t *testing.T) {
			w := encrypted(t)
			require.NoError(t, os.RemoveAll(w.path(name+"-wal")))
			require.NoError(t, os.Mkdir(w.path(name+"-wal"), 0o700))
			key, err := dbkey.NewStore(nil).LoadPending(w.dir)
			require.NoError(t, err)
			defer clear(key)
			err = db.VerifyKey(w.path(name), key)
			require.Error(t, err)
			require.NotErrorIs(t, err, db.ErrWrongKey)
			assert.Equal(t, daemonEncryptFailed+"Watchtower could not check whether the key opens "+name+"."+tryAgain, lostKeyLine(w.dir, dbkey.ErrKeyMissing))
		})
	}
	t.Run("watchtower.db is missing and agentlog.db has another key", func(t *testing.T) {
		w := encrypted(t)
		w.swapAgentLog(t, true)
		w.moveAway(t, "watchtower.db")
		assert.Equal(t, daemonEncryptFailed+agentLogOtherKey+agentLogWayOut+"\n", lostKeyLine(w.dir, dbkey.ErrKeyMissing))
	})
}
