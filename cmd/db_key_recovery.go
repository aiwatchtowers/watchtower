package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"watchtower/internal/db"
	"watchtower/internal/dbkey"
)

var (
	dbKeyRecoveryFlagJSON        bool
	dbKeyRecoveryFlagPhraseStdin bool
)

var dbKeyRecoveryCmd = &cobra.Command{
	Use:   "recovery",
	Short: "Carry the database key to a new Mac with a recovery phrase",
	Long: `The database key is bound to this Mac and does not travel. A recovery
phrase carries it: "create" seals the key in dbkey.recovery under a new
phrase (shown once), Migration Assistant moves the folder, and "unlock" on the
new Mac installs the key again from the phrase. "forget" removes the file.

All three are refused under an AI agent. Exit 1 on a refusal or a failure;
with --json the last stdout line is {"ok":true,…} or
{"ok":false,"error":"<code>","message":"…"}.`,
}

var dbKeyRecoveryCreateCmd = &cobra.Command{
	Use:   "create [--json]",
	Short: "Make a recovery phrase for moving to a new Mac (replaces any earlier one)",
	Long: `Seals this Mac's database key in dbkey.recovery under a new recovery phrase
and prints the phrase once. Creating again replaces the file: the old phrase
stops working with it. Only for a key bound to this Mac: a development key or
an unencrypted database moves with the folder as it is.

--json: {"ok":true,"phrase":"ABCD-…","created_at":"<RFC 3339>","replaced":false}.`,
	Args: cobra.NoArgs,
	RunE: runDBKeyRecoveryCreate,
}

var dbKeyRecoveryUnlockCmd = &cobra.Command{
	Use:   "unlock [--phrase-stdin] [--json]",
	Short: "Unlock the database on this Mac with its recovery phrase",
	Long: `Installs the database key on this Mac from dbkey.recovery and its phrase.
The recovery file is checked first; then the phrase is read from one stdin
line (--phrase-stdin) or typed on the terminal without echo. It is never
taken from the command line. The key must open watchtower.db before anything
is written. dbkey.recovery stays: once you've moved, make a new phrase or
forget it.

--json: {"ok":true,"already_unlocked":false}.`,
	Args: cobra.NoArgs,
	RunE: runDBKeyRecoveryUnlock,
}

var dbKeyRecoveryForgetCmd = &cobra.Command{
	Use:   "forget [--json]",
	Short: "Remove the recovery file (copies of the folder made earlier keep theirs)",
	Long: `Deletes dbkey.recovery. Copies of the folder made earlier still hold the old
file and still open with the old phrase.

--json: {"ok":true,"removed":true}.`,
	Args: cobra.NoArgs,
	RunE: runDBKeyRecoveryForget,
}

func init() {
	for _, c := range []*cobra.Command{dbKeyRecoveryCreateCmd, dbKeyRecoveryUnlockCmd, dbKeyRecoveryForgetCmd} {
		c.Flags().BoolVar(&dbKeyRecoveryFlagJSON, "json", false, "print the result as one JSON line")
		dbKeyRecoveryCmd.AddCommand(c)
	}
	dbKeyRecoveryUnlockCmd.Flags().BoolVar(&dbKeyRecoveryFlagPhraseStdin, "phrase-stdin", false,
		"read the phrase from one line of stdin")
	dbKeyCmd.AddCommand(dbKeyRecoveryCmd)
}

// The texts (spec §5.8, §8.1).
const (
	recoveryCreatedText = "Anyone with this phrase and a copy of your Watchtower folder can read your data. " +
		"On the new Mac, after Migration Assistant, open Watchtower and enter this phrase."
	recoveryReplacedText = "Your previous recovery phrase no longer works with this file."
	recoveryUnlockedText = "Unlocked. Your accounts keep working; pair your iPhone again. " +
		"Your recovery phrase still works with copies of this folder: once you've moved, make a new one or forget it."
	recoveryAlreadyText   = "Already unlocked: this Mac opens the database."
	recoveryForgottenText = "Recovery file removed. Copies of this folder made earlier still open with the old phrase."
	recoveryNoFileText    = "There was no recovery file to remove."

	recoverySentenceNotAPhrase  = "A recovery phrase is 24 letters and digits 2–7, in six groups of four."
	recoverySentenceWrongPhrase = "That phrase doesn't open this recovery file. Check it and try again."
	recoverySentenceMissing     = "This folder has no recovery file. Make one on your old Mac " +
		"(Settings → System → Database → Prepare to move to a new Mac…) and move again, or start fresh."
	recoverySentenceCorrupt      = "The recovery file is damaged and can't be used."
	recoverySentenceOtherKey     = "The recovery file belongs to a different Watchtower database."
	recoverySentenceNotNeededDev = "This database doesn't need a recovery phrase: " +
		"it uses a development key that moves with the folder."
	recoverySentenceNotNeededPlain = "This database doesn't need a recovery phrase: " +
		"it isn't encrypted, so Migration Assistant carries it as it is."
	recoverySentenceEncryptFirst = "Encrypt the database first: run `watchtower db encrypt`, then make a recovery phrase."
	recoverySentenceNoTerminal   = "Enter the phrase on a terminal, or pass --phrase-stdin."
)

// maxPhraseInput bounds the stdin line: a phrase with every separator is
// far shorter, and a longer line is not a phrase.
const maxPhraseInput = 256

// errNoPhraseInput: no --phrase-stdin and stdin is not a terminal.
var errNoPhraseInput = errors.New("no terminal to read the phrase from")

// recoveryError is a recovery verb's failure: its JSON code and sentence.
// It never carries the phrase.
type recoveryError struct {
	code, msg string
	err       error
}

func (e *recoveryError) Error() string { return e.msg }
func (e *recoveryError) Unwrap() error { return e.err }

// recoveryFailLine is the --json failure line.
type recoveryFailLine struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

type recoveryCreateLine struct {
	OK        bool   `json:"ok"`
	Phrase    string `json:"phrase"`
	CreatedAt string `json:"created_at"`
	Replaced  bool   `json:"replaced"`
}

type recoveryUnlockLine struct {
	OK              bool `json:"ok"`
	AlreadyUnlocked bool `json:"already_unlocked"`
}

type recoveryForgetLine struct {
	OK      bool `json:"ok"`
	Removed bool `json:"removed"`
}

// classifyRecoveryError names err for the recovery verbs: the recovery
// failures first (ErrRecoveryOtherKey may wrap db.ErrWrongKey), then the key
// failures with Task 5's codes (busy for a held dbkey.lock), else failed.
func classifyRecoveryError(err error, dir string) *recoveryError {
	var re *recoveryError
	if errors.As(err, &re) {
		return re
	}
	e := func(code, msg string) *recoveryError { return &recoveryError{code: code, msg: msg, err: err} }
	switch {
	case errors.Is(err, dbkey.ErrNotAPhrase):
		return e("not_a_phrase", recoverySentenceNotAPhrase)
	case errors.Is(err, dbkey.ErrRecoveryPhrase):
		return e("wrong_phrase", recoverySentenceWrongPhrase)
	case errors.Is(err, dbkey.ErrRecoveryMissing):
		return e("recovery_missing", recoverySentenceMissing)
	case errors.Is(err, dbkey.ErrRecoveryCorrupt):
		return e("recovery_corrupt", recoverySentenceCorrupt)
	case errors.Is(err, dbkey.ErrLoadedKeyWrong):
		return e("wrong_key", keySentenceWrongKey)
	case errors.Is(err, dbkey.ErrRecoveryOtherKey):
		return e("other_key", recoverySentenceOtherKey)
	case errors.Is(err, dbkey.ErrRecoveryPlaintext):
		return e("not_needed", recoverySentenceEncryptFirst)
	case errors.Is(err, dbkey.ErrRecoveryNotNeeded):
		if sc, serr := dbkey.ReadSidecar(dir); serr == nil && sc.Kind == dbkey.KindDev {
			return e("not_needed", recoverySentenceNotNeededDev)
		}
		return e("not_needed", recoverySentenceNotNeededPlain)
	case errors.Is(err, dbkey.ErrCreateBusy):
		return e("busy", keySentenceCreateBusy)
	case errors.Is(err, errNoPhraseInput):
		return e("no_terminal", recoverySentenceNoTerminal)
	}
	if ke, ok := classifyKeyError(err); ok {
		return e(ke.code, ke.msg)
	}
	return e("failed", "Watchtower couldn't finish: "+err.Error())
}

// recoveryFail prints the --json failure line (when asked) and returns the
// error Execute prints and exits 1 on.
func recoveryFail(out io.Writer, err error, dir string) error {
	re := classifyRecoveryError(err, dir)
	if dbKeyRecoveryFlagJSON {
		if encErr := json.NewEncoder(out).Encode(recoveryFailLine{Error: re.code, Message: re.msg}); encErr != nil {
			return errors.Join(re, fmt.Errorf("printing the result: %w", encErr))
		}
	}
	return re
}

// recoveryWorkspace refuses under an agent (O4) and returns the workspace
// folder and the key store (a store with no Keychain when none is wired).
func recoveryWorkspace(verb string) (dir string, store *dbkey.Store, err error) {
	if err := refuseUnderAgent(verb); err != nil {
		return "", nil, &recoveryError{code: "refused_under_agent", msg: err.Error()}
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return "", nil, err
	}
	store = keyStore()
	if store == nil {
		store = dbkey.NewStore(nil)
	}
	return filepath.Dir(cfg.DBPath()), store, nil
}

func runDBKeyRecoveryCreate(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()
	dir, store, err := recoveryWorkspace("create a recovery phrase")
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	created, err := store.CreateRecovery(dir)
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	defer clear(created.Phrase)
	if dbKeyRecoveryFlagJSON {
		return json.NewEncoder(out).Encode(recoveryCreateLine{OK: true, Phrase: string(created.Phrase),
			CreatedAt: created.CreatedAt, Replaced: created.Replaced})
	}
	if _, err := fmt.Fprintf(out, "%s\n\n%s\n", created.Phrase, recoveryCreatedText); err != nil {
		return err
	}
	if created.Replaced {
		_, err = fmt.Fprintln(out, recoveryReplacedText)
	}
	return err
}

func runDBKeyRecoveryForget(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()
	dir, store, err := recoveryWorkspace("forget the recovery phrase")
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	removed, err := store.ForgetRecovery(dir)
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	if dbKeyRecoveryFlagJSON {
		return json.NewEncoder(out).Encode(recoveryForgetLine{OK: true, Removed: removed})
	}
	text := recoveryForgottenText
	if !removed {
		text = recoveryNoFileText
	}
	_, err = fmt.Fprintln(out, text)
	return err
}

func runDBKeyRecoveryUnlock(cmd *cobra.Command, _ []string) error {
	out := cmd.OutOrStdout()
	dir, store, err := recoveryWorkspace("unlock the database with a recovery phrase")
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	res, err := recoveryUnlock(cmd, dir, store)
	if err != nil {
		return recoveryFail(out, err, dir)
	}
	if dbKeyRecoveryFlagJSON {
		return json.NewEncoder(out).Encode(recoveryUnlockLine{OK: true, AlreadyUnlocked: res.AlreadyUnlocked})
	}
	text := recoveryUnlockedText
	if res.AlreadyUnlocked {
		text = recoveryAlreadyText
	}
	_, err = fmt.Fprintln(out, text)
	return err
}

// recoveryUnlock checks the recovery file before it reads the phrase (a
// missing, damaged or foreign file, "not needed", "already unlocked" and a
// loaded key that does not open watchtower.db are answered with nothing
// read), then unlocks. Both steps check a key on watchtower.db.
func recoveryUnlock(cmd *cobra.Command, dir string, store *dbkey.Store) (dbkey.UnlockResult, error) {
	dbPath := filepath.Join(dir, "watchtower.db")
	verify := func(key []byte) error { return verifyRecoveredKey(dbPath, key) }
	res, err := store.UnlockPrecheck(dir, verify)
	if err != nil || res.AlreadyUnlocked {
		return res, err
	}
	phrase, err := readRecoveryPhrase(cmd)
	if err != nil {
		return dbkey.UnlockResult{}, err
	}
	return store.Unlock(dir, phrase, verify)
}

// verifyRecoveredKey is db.VerifyKey for an unlock: only a key that does not
// open the file (db.ErrWrongKey) is another database's recovery file; any
// other failure (I/O, busy, no watchtower.db) stays itself and answers
// failed, never a sentence that leads to Start fresh. A seam for tests.
var verifyRecoveredKey = func(dbPath string, key []byte) error {
	err := db.VerifyKey(dbPath, key)
	if errors.Is(err, db.ErrWrongKey) {
		return fmt.Errorf("%w: %w", dbkey.ErrRecoveryOtherKey, err)
	}
	return err
}

// readRecoveryPhrase reads the phrase from one stdin line (--phrase-stdin)
// or from the terminal with no echo; with neither it refuses. The caller
// hands the slice to Unlock, which zeroes it.
func readRecoveryPhrase(cmd *cobra.Command) ([]byte, error) {
	in := cmd.InOrStdin()
	if dbKeyRecoveryFlagPhraseStdin {
		return readPhraseLine(in)
	}
	f, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return nil, errNoPhraseInput
	}
	if _, err := fmt.Fprint(cmd.ErrOrStderr(), "Recovery phrase: "); err != nil {
		return nil, err
	}
	phrase, err := term.ReadPassword(int(f.Fd()))
	_, _ = fmt.Fprintln(cmd.ErrOrStderr())
	if err != nil {
		clear(phrase)
		return nil, fmt.Errorf("reading the phrase: %w", err)
	}
	return phrase, nil
}

// readPhraseLine reads one line from r a byte at a time, so no buffer but
// the returned one ever holds the phrase. A line over maxPhraseInput bytes is
// not a phrase.
func readPhraseLine(r io.Reader) ([]byte, error) {
	buf := make([]byte, 0, maxPhraseInput)
	var b [1]byte
	defer clear(b[:])
	for {
		n, err := r.Read(b[:])
		if n == 1 {
			if b[0] == '\n' {
				break
			}
			if len(buf) == maxPhraseInput {
				clear(buf)
				return nil, dbkey.ErrNotAPhrase
			}
			buf = append(buf, b[0])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			clear(buf)
			return nil, fmt.Errorf("reading the phrase: %w", err)
		}
	}
	if n := len(buf); n > 0 && buf[n-1] == '\r' {
		buf[n-1] = 0
		buf = buf[:n-1]
	}
	return buf, nil
}
