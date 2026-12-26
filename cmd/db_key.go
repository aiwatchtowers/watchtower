package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
)

var dbKeyStatusFlagJSON bool

var dbKeyCmd = &cobra.Command{
	Use:   "key",
	Short: "The database key: status (and recovery)",
	// Not the root's ensureSchemaFormat: its schema upgrade opens the
	// database, and a key command must work when the database does not open.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
}

var dbKeyStatusCmd = &cobra.Command{
	Use:   "status [--json]",
	Short: "Show how the workspace database is encrypted and whether its key is available",
	Long: `Shows whether the workspace's databases are encrypted, the key's kind, its
id (the first four characters) and creation date, and whether this Mac's
Keychain gives the key now. It only reads, works under an agent, and never
shows key bytes.

--json prints one object: kind (mac|dev|none), key_id (in full: a name, not a
secret), created_at, files (watchtower.db and agentlog.db: encrypted,
plaintext or absent), keychain (ok|locked|missing|no_entitlement|unsupported|
corrupt|error) and other_keys (the Watchtower keys in this Mac's Keychain
this workspace does not use; set_aside when a set-aside key file here names
one). Watchtower never deletes those keys. recovery is the recovery file's
state (ready|absent|corrupt|other_key), recovery_created_at its creation
time, and restored_at when a recovery phrase unlocked the database on this
Mac (empty when not).`,
	Args: cobra.NoArgs,
	RunE: runDBKeyStatus,
}

func init() {
	dbKeyStatusCmd.Flags().BoolVar(&dbKeyStatusFlagJSON, "json", false, "print the status as one JSON object")
	dbKeyCmd.AddCommand(dbKeyStatusCmd)
	dbCmd.AddCommand(dbKeyCmd)
}

// workspaceDBFiles are the databases a workspace's key opens, in the order
// the status lists them.
var workspaceDBFiles = []string{"watchtower.db", "agentlog.db"}

// dbKeyStatusJSON is `db key status --json`.
type dbKeyStatusJSON struct {
	Kind              string            `json:"kind"`
	KeyID             string            `json:"key_id"`
	CreatedAt         string            `json:"created_at"`
	Files             map[string]string `json:"files"`
	Keychain          string            `json:"keychain"`
	OtherKeys         []otherKeyJSON    `json:"other_keys"`
	Recovery          string            `json:"recovery"`
	RecoveryCreatedAt string            `json:"recovery_created_at"`
	RestoredAt        string            `json:"restored_at"`
}

type otherKeyJSON struct {
	KeyID    string `json:"key_id"`
	SetAside bool   `json:"set_aside"`
}

// dbKeyReport is what the status shows: dbkey's Status with the files'
// states and the Keychain state made precise.
type dbKeyReport struct {
	status dbkey.Status
	// files maps each of workspaceDBFiles to its dbfile state name.
	files map[string]string
	// osStatus is the Keychain's status when status.Keychain is "error"
	// and one is known.
	osStatus *int32
	// keyFileExposed: status.Keychain is "error" because others can read
	// dbkey.dev. The text says so; the JSON keeps "error".
	keyFileExposed bool
	// encrypted: watchtower.db or agentlog.db is encrypted.
	encrypted bool
	// noSidecar: an encrypted file with no dbkey.json beside it.
	noSidecar bool
}

func runDBKeyStatus(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	r, err := readDBKeyReport(keyStore(), filepath.Dir(cfg.DBPath()))
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if dbKeyStatusFlagJSON {
		return json.NewEncoder(out).Encode(r.json())
	}
	_, err = io.WriteString(out, r.text())
	return err
}

// readDBKeyReport reads dir's key status through store (nil: no store, as
// on a build with no key source). It never returns key bytes.
func readDBKeyReport(store *dbkey.Store, dir string) (dbKeyReport, error) {
	if store == nil {
		store = dbkey.NewStore(nil)
	}
	r := dbKeyReport{status: store.Status(dir), files: map[string]string{}}
	for _, name := range workspaceDBFiles {
		state, err := dbfile.Classify(filepath.Join(dir, name))
		if err != nil {
			return dbKeyReport{}, err
		}
		r.files[name] = state.String()
		r.encrypted = r.encrypted || state == dbfile.Encrypted
	}
	if r.status.Kind == "none" && r.encrypted {
		if _, err := dbkey.ReadSidecar(dir); errors.Is(err, fs.ErrNotExist) {
			// The opener fails ErrKeyMissing here, whatever the Keychain says.
			r.noSidecar = true
			r.status.Keychain = "missing"
		}
	}
	if r.status.Keychain == "error" {
		r.refineError(store, dir)
	}
	return r, nil
}

// refineError reads the failure behind a Keychain state of "error" again: a
// key file that exists but cannot be read is a damaged one (corrupt); an
// exposed key file and an OSStatus are kept for the text.
func (r *dbKeyReport) refineError(store *dbkey.Store, dir string) {
	var err error
	switch _, serr := dbkey.ReadSidecar(dir); {
	case serr != nil && !errors.Is(serr, fs.ErrNotExist):
		err = serr
	case serr == nil:
		var key []byte
		key, err = store.Existing(dir)
		clear(key)
	default:
		_, err = store.Capability()
	}
	if isKeyFileReadError(err) {
		r.status.Keychain = "corrupt"
		return
	}
	r.keyFileExposed = errors.Is(err, dbkey.ErrKeyFileExposed)
	var ose *dbkey.OSStatusError
	if errors.As(err, &ose) {
		st := ose.Status
		r.osStatus = &st
	}
}

func (r dbKeyReport) json() dbKeyStatusJSON {
	others := make([]otherKeyJSON, 0, len(r.status.OtherKeys))
	for _, k := range r.status.OtherKeys {
		others = append(others, otherKeyJSON{KeyID: k.KeyID, SetAside: k.SetAside})
	}
	return dbKeyStatusJSON{
		Kind: r.status.Kind, KeyID: r.status.KeyID, CreatedAt: r.status.CreatedAt,
		Files: r.files, Keychain: r.status.Keychain, OtherKeys: others,
		Recovery: r.status.Recovery, RecoveryCreatedAt: r.status.RecoveryCreatedAt,
		RestoredAt: r.status.RestoredAt,
	}
}

func (r dbKeyReport) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Database: %s\n", r.databaseLine(runtime.GOOS))
	if r.status.KeyID != "" {
		line := keyLine(r.status.KeyID, r.status.CreatedAt)
		if at, ok := dateOf(r.status.RestoredAt); ok {
			line += ", restored on this Mac " + at + " from a recovery phrase"
		}
		fmt.Fprintf(&b, "Key: %s\n", line)
	}
	files := make([]string, 0, len(workspaceDBFiles))
	for _, name := range workspaceDBFiles {
		files = append(files, name+" "+r.files[name])
	}
	fmt.Fprintf(&b, "Files: %s\n", strings.Join(files, " · "))
	fmt.Fprintf(&b, "Keychain: %s\n", r.keychainLine())
	if line, ok := r.recoveryLine(); ok {
		fmt.Fprintf(&b, "Recovery phrase: %s\n", line)
	}
	if n := len(r.status.OtherKeys); n > 0 {
		setAside := 0
		for _, k := range r.status.OtherKeys {
			if k.SetAside {
				setAside++
			}
		}
		fmt.Fprintf(&b, "Other Watchtower keys in this Mac's Keychain: %d", n)
		if setAside > 0 {
			fmt.Fprintf(&b, " (%d from a database set aside here)", setAside)
		}
		b.WriteString(". Watchtower doesn't delete them.\n")
	}
	return b.String()
}

// databaseLine starts from watchtower.db's own state: a key beside a
// plaintext database seals the sign-ins only. A key in dbkey.dev is a
// development build's on a Mac, and the only kind there is elsewhere.
func (r dbKeyReport) databaseLine(goos string) string {
	switch {
	case r.files["watchtower.db"] == dbfile.Plaintext.String() && r.status.Kind != "none":
		return "not encrypted, sign-ins are sealed"
	case r.files["watchtower.db"] == dbfile.Plaintext.String():
		return "not encrypted"
	case r.status.Kind == string(dbkey.KindMac):
		return "encrypted, key bound to this Mac"
	case r.status.Kind == string(dbkey.KindDev) && goos != "darwin":
		return "encrypted, key in the file dbkey.dev (keep it and dbkey.json with every backup of the database)"
	case r.status.Kind == string(dbkey.KindDev):
		return "encrypted, development key (not bound to this Mac)"
	case r.noSidecar:
		return "encrypted, its key file (dbkey.json) is missing"
	case r.encrypted:
		// A sidecar that cannot be read: Status knows no kind.
		return "encrypted, its key file (dbkey.json) can't be read"
	}
	return "not encrypted"
}

// keyLine is the key id's first four characters (it is a name, but the text
// keeps it short) and the creation date.
func keyLine(keyID, createdAt string) string {
	short := keyID
	if len(short) > 4 {
		short = short[:4]
	}
	line := short + "…"
	if at, ok := dateOf(createdAt); ok {
		line += " created " + at
	}
	return line
}

// dateOf is an RFC 3339 time's UTC date.
func dateOf(rfc3339 string) (string, bool) {
	at, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return "", false
	}
	return at.UTC().Format(time.DateOnly), true
}

// recoveryLine is the recovery file's state, shown for a key bound to this
// Mac (the only kind a phrase is for) and for any recovery file present.
func (r dbKeyReport) recoveryLine() (string, bool) {
	switch r.status.Recovery {
	case "ready":
		if at, ok := dateOf(r.status.RecoveryCreatedAt); ok {
			return "set up " + at, true
		}
		return "set up", true
	case "corrupt":
		return "damaged", true
	case "unreadable":
		return "couldn't read the recovery file", true
	case "other_key":
		return "belongs to another database", true
	}
	if r.status.Kind == string(dbkey.KindMac) {
		return "not set up", true
	}
	return "", false
}

func (r dbKeyReport) keychainLine() string {
	switch r.status.Keychain {
	case "ok":
		return "available"
	case "locked":
		return "locked until you log in after a restart"
	case "missing":
		return "key missing — this Mac cannot unlock the database"
	case "no_entitlement":
		return "not available in this build"
	case "unsupported":
		return "not available on this platform"
	case "corrupt":
		return "damaged key file (dbkey.json)"
	}
	if r.keyFileExposed {
		return keySentenceKeyFileExposed
	}
	if r.osStatus != nil {
		return fmt.Sprintf("error (OSStatus %d)", *r.osStatus)
	}
	return "error"
}
