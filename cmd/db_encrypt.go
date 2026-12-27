package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/dbencrypt"
)

var (
	dbEncryptFlagCheck   bool
	dbEncryptFlagIfDue   bool
	dbEncryptFlagForce   bool
	dbEncryptFlagJSON    bool
	dbEncryptFlagRestore bool
)

var dbEncryptCmd = &cobra.Command{
	Use:   "encrypt [--check | --if-due] [--force] [--json] | --restore-plaintext [--json]",
	Short: "Encrypt the workspace's databases in place, once, after the update that brings encryption",
	Long: `Encrypts watchtower.db and agentlog.db in place: each plaintext file is
exported to an encrypted copy, verified, swapped in, and the plaintext is
retired. A run that stopped part-way is finished first.

--check reports whether a run has work and writes nothing; it takes neither
--if-due nor --force. --if-due runs only when it has. Without --force it refuses while the daemon runs, and after three
failed runs under one version.

--restore-plaintext goes back to the unencrypted copy when a run swapped a
file in and its key no longer opens it (missing or wrong for good). The
encrypted file is kept as <name>.unreadable-<UTC time>. Refused under an AI
agent and while the daemon runs. It takes none of --check, --if-due or --force.

Exit codes: 0 encrypted or not due, 1 error, 2 not enough disk space, 3 the
daemon is running, 4 interrupted, 5 another process has the database open,
6 another encryption is running, 7 the disk can't swap files safely. With
--json a {"phase":"encrypt"} line comes before the first export, and the
result is the last stdout line.`,
	Args: cobra.NoArgs,
	// Not the root's ensureSchemaFormat: the step never migrates and --check
	// writes nothing, the config included. Nothing in this process may hold
	// a SQLite handle on the database while the step runs: closing any
	// descriptor on a file drops this process's POSIX locks on it, the -shm
	// lock the step relies on included.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE:              runDBEncrypt,
}

func init() {
	dbEncryptCmd.Flags().BoolVar(&dbEncryptFlagCheck, "check", false, "report whether the databases need encrypting; writes nothing")
	dbEncryptCmd.Flags().BoolVar(&dbEncryptFlagIfDue, "if-due", false, "encrypt only when a run has work")
	dbEncryptCmd.Flags().BoolVar(&dbEncryptFlagForce, "force", false, "run while the daemon runs, and after three failed runs")
	dbEncryptCmd.Flags().BoolVar(&dbEncryptFlagJSON, "json", false, "print the result as one JSON line")
	dbEncryptCmd.Flags().BoolVar(&dbEncryptFlagRestore, "restore-plaintext", false, "go back to the unencrypted copy when the key no longer opens the encrypted one")
	dbCmd.AddCommand(dbEncryptCmd)
}

// Seams for tests: the step's entry points.
var (
	encryptCheckDir = dbencrypt.CheckDir
	encryptRun      = dbencrypt.Run
	encryptRestore  = dbencrypt.RestorePlaintext
)

// encryptFailedPrefix starts the sentences whose reason the daemon's log line
// reuses (daemonEncryption.explain).
const encryptFailedPrefix = "Watchtower could not encrypt its database: "

// The sentences of db encrypt's outcomes (spec §6.5, §6.6). The disk,
// unsupported and gave-up ones are the Desktop notices': the disk one with
// its sizes is encryptDiskSentence; encryptSentenceDisk is the fallback
// when the run gave no sizes (the volume filled during the export).
const (
	encryptSentenceNotDue      = "Nothing to encrypt."
	encryptSentenceRepaired    = "Nothing to encrypt; an earlier run's leftovers are cleaned up."
	encryptSentenceNoKeychain  = "Nothing to encrypt: this Watchtower build has no Keychain to keep a database key in, so the database stays unencrypted."
	encryptSentenceRestored    = "Nothing to encrypt: the unencrypted copy was restored under this version. Encryption is tried again after the next update."
	encryptSentenceGaveUp      = "Watchtower could not encrypt its database after 3 attempts. It will try again after the next update."
	encryptSentenceDisk        = encryptFailedPrefix + "there is not enough free disk space."
	encryptSentenceDaemon      = "Watchtower's background sync is running. Stop it (watchtower sync stop) and try again, or pass --force."
	encryptSentenceInterrupted = "The database encryption was interrupted. It continues at the next launch."
	encryptSentenceInUse       = "Some Claude Code sessions started before this update keep the database open; restart them to finish encryption."
	encryptSentenceBusy        = "Another database encryption is running. Try again when it finishes."
	encryptSentenceUnsupported = encryptFailedPrefix + "the disk it is on can't swap files safely."
	// ErrOrphanTemp: a plaintext .encrypting file beside a missing or empty
	// database is the only copy of the data; nothing touches it.
	// orphanTempSentence names the files when the error does.
	encryptSentenceOrphanTemp = "Watchtower found an unencrypted copy of its database (a .encrypting file), but the database itself is missing or empty, so it changed nothing. " +
		"If you moved the database file (watchtower.db or agentlog.db), stop Watchtower, then put that same file back, with its -wal and -shm if you moved them, not an older copy: Watchtower could then delete the .encrypting file. " +
		"If you do not have it, stop Watchtower, move the database's -wal and -shm files out of the folder if they are there, then rename the .encrypting file to the database's name."
	// ErrRestoreUnfinished: a restore of the unencrypted copy is under way.
	encryptSentenceRestoreUnfinished = "A restore of the unencrypted copy did not finish. Run `watchtower db encrypt --restore-plaintext` to finish it, or open the Watchtower app."
)

func runDBEncrypt(cmd *cobra.Command, _ []string) error {
	if dbEncryptFlagRestore {
		return runDBEncryptRestore(cmd)
	}
	out := cmd.OutOrStdout()
	if dbEncryptFlagCheck && (dbEncryptFlagIfDue || dbEncryptFlagForce) {
		return encryptSetupFailed(out, errors.New("--check takes neither --if-due nor --force"))
	}
	// Before the check, so SIGTERM anywhere in it ends as interrupted.
	ctx, cancel := notifyShutdownContext(cmd.Context(), stderrLogf)
	defer cancel()
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return encryptSetupFailed(out, err)
	}
	dir := filepath.Dir(cfg.DBPath())
	opts := dbencrypt.Options{Store: keyStore(), Version: Version, Force: dbEncryptFlagForce}
	if dbEncryptFlagCheck {
		c, err := encryptCheckDir(dir, opts)
		if err != nil {
			return encryptSetupFailed(out, err)
		}
		return printEncryptCheck(out, c)
	}
	res, err := encryptDatabase(ctx, out, cfg, dir, opts)
	return reportEncrypt(out, res, err)
}

// encryptSetupFailed reports an error that comes before any run (flag
// misuse, config, workspace, the --check read): with --json one result line
// with error filled, so a caller decoding stdout always gets one. Exit 1.
func encryptSetupFailed(out io.Writer, err error) error {
	msg := encryptErrorSentence(err)
	if dbEncryptFlagJSON {
		if encErr := json.NewEncoder(out).Encode(dbencrypt.Result{Error: msg}); encErr != nil {
			return errors.Join(err, fmt.Errorf("printing the result: %w", encErr))
		}
	}
	return &exitCodeError{code: 1, err: errors.New(msg)}
}

// encryptDatabase runs the step: with --if-due the check first (not due ends
// it with the check's skip, or not_due), then the daemon rule, then the run.
// A shutdown before the run starts is interrupted.
func encryptDatabase(ctx context.Context, out io.Writer, cfg *config.Config, dir string, opts dbencrypt.Options) (dbencrypt.Result, error) {
	if dbEncryptFlagIfDue {
		c, err := encryptCheckDir(dir, opts)
		if ctx.Err() != nil {
			return dbencrypt.Result{Skipped: "interrupted"}, nil //nolint:nilerr // a shutdown is a skip (exit 4), not an error
		}
		if err != nil {
			return dbencrypt.Result{}, err
		}
		if !c.Due && !(opts.Force && c.Skipped == "gave_up") {
			skipped := c.Skipped
			if skipped == "" {
				skipped = "not_due"
			}
			return dbencrypt.Result{Skipped: skipped, Failures: c.Failures}, nil
		}
	}
	if ctx.Err() != nil {
		return dbencrypt.Result{Skipped: "interrupted"}, nil //nolint:nilerr // a shutdown is a skip (exit 4), not an error
	}
	if !opts.Force && daemonRunningForCompact(cfg) {
		return dbencrypt.Result{Skipped: "daemon_running"}, nil
	}
	if dbEncryptFlagJSON {
		opts.Phase = func(phase string) {
			if err := json.NewEncoder(out).Encode(compactPhaseLine{Phase: phase}); err != nil {
				stderrLogf("db encrypt: printing the phase: %v", err)
			}
		}
	}
	return encryptRun(ctx, dir, opts)
}

// encryptExitCodes maps a skip to its exit (Decision 10, spec §6.6).
var encryptExitCodes = map[string]int{
	"not_due": 0, "no_keychain": 0, "restored": 0,
	"gave_up": 1, "disk": 2, "daemon_running": 3, "interrupted": 4,
	"in_use": 5, "busy": 6, "unsupported_fs": 7,
}

// encryptExitCode is res's exit: 1 for an error, the skip's otherwise (an
// unknown skip is 1: a caller never reads it as done).
func encryptExitCode(res dbencrypt.Result) int {
	if res.Error != "" {
		return 1
	}
	if res.Skipped == "" {
		return 0
	}
	if code, ok := encryptExitCodes[res.Skipped]; ok {
		return code
	}
	return 1
}

// encryptErrorSentence is a failure's sentence: a key failure's (spec §5.4),
// the orphan temp's and the unfinished restore's own, else err's text.
func encryptErrorSentence(err error) string {
	if msg, ok := explainKeyError(err); ok {
		return msg
	}
	if errors.Is(err, dbencrypt.ErrRestoreUnfinished) {
		return encryptSentenceRestoreUnfinished
	}
	return err.Error()
}

// reportEncrypt prints the result (the JSON line on every outcome with
// --json, errors included) and turns a non-zero exit into an error Execute
// prints to stderr. A failure that is not a skip gets its sentence in error.
func reportEncrypt(out io.Writer, res dbencrypt.Result, err error) error {
	if err != nil && res.Skipped == "" {
		res.Error = encryptErrorSentence(err)
	}
	code := encryptExitCode(res)
	msg := encryptResultSentence(res, err)
	if dbEncryptFlagJSON {
		if encErr := json.NewEncoder(out).Encode(res); encErr != nil {
			return errors.Join(err, fmt.Errorf("printing the result: %w", encErr))
		}
	}
	switch {
	case code != 0:
		return &exitCodeError{code: code, err: errors.New(msg)}
	case dbEncryptFlagJSON:
		return nil
	}
	_, werr := fmt.Fprintln(out, msg)
	return werr
}

// plaintextCopiesSentence names the older unencrypted copies a run found.
func plaintextCopiesSentence(copies []dbencrypt.Copy) string {
	names := make([]string, len(copies))
	for i, c := range copies {
		names[i] = c.Name
	}
	return "Older unencrypted copies of your database are still in its folder: " + strings.Join(names, ", ") +
		". Delete them with watchtower db plaintext-copies --delete <name>…"
}

// encryptResultSentence is the human line of a result.
func encryptResultSentence(res dbencrypt.Result, err error) string {
	if res.Error != "" {
		return res.Error
	}
	switch res.Skipped {
	case "":
		if len(res.Files) == 0 {
			return encryptSentenceRepaired
		}
		msg := "Encrypted " + joinNames(res.Files) + "."
		if len(res.PlaintextCopies) > 0 {
			msg += "\n" + plaintextCopiesSentence(res.PlaintextCopies)
		}
		return msg
	case "not_due":
		return encryptSentenceNotDue
	case "no_keychain":
		return encryptSentenceNoKeychain
	case "restored":
		return encryptSentenceRestored
	case "gave_up":
		return encryptSentenceGaveUp + " To try now, run watchtower db encrypt --force."
	case "disk":
		return encryptDiskSentence(err)
	case "daemon_running":
		return encryptSentenceDaemon
	case "interrupted":
		if len(res.Files) > 0 {
			return "Encrypted " + joinNames(res.Files) + " before the encryption was interrupted. The rest continues at the next launch."
		}
		return encryptSentenceInterrupted
	case "in_use":
		return encryptSentenceInUse
	case "busy":
		return encryptSentenceBusy
	case "unsupported_fs":
		return encryptSentenceUnsupported
	}
	return "The database encryption stopped: " + res.Skipped + "."
}

// encryptDiskSentence is spec §6.5's disk notice, "Watchtower could not
// encrypt its database: it needs <N> free, <M> available.", with the sizes
// Run's ErrDisk carries ("…: it needs <n> bytes, <m> available"); without
// them, encryptSentenceDisk.
func encryptDiskSentence(err error) string {
	if err == nil {
		return encryptSentenceDisk
	}
	var need, free int64
	detail, ok := strings.CutPrefix(err.Error(), dbencrypt.ErrDisk.Error()+": ")
	if !ok {
		return encryptSentenceDisk
	}
	if _, scanErr := fmt.Sscanf(detail, "it needs %d bytes, %d available", &need, &free); scanErr != nil {
		return encryptSentenceDisk
	}
	return fmt.Sprintf(encryptFailedPrefix+"it needs %s free, %s available.", humanBytes(need), humanBytes(free))
}

// joinNames is "a", "a and b", or "a, b and c".
func joinNames(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// printEncryptCheck prints --check's answer: the Check line with --json,
// else one sentence.
func printEncryptCheck(out io.Writer, c dbencrypt.Check) error {
	if dbEncryptFlagJSON {
		return json.NewEncoder(out).Encode(c)
	}
	_, err := fmt.Fprintln(out, encryptCheckSentence(c))
	return err
}

func encryptCheckSentence(c dbencrypt.Check) string {
	switch c.Skipped {
	case "no_keychain":
		return encryptSentenceNoKeychain
	case "restored":
		return encryptSentenceRestored
	case "gave_up":
		return fmt.Sprintf("Not due: encrypting the database failed %d times under this version. Pass --force to try again.", c.Failures)
	}
	if !c.Due {
		return encryptSentenceNotDue
	}
	verb := "is"
	if len(c.Files) > 1 {
		verb = "are"
	}
	msg := fmt.Sprintf("%s %s due for encryption (%s).", joinNames(c.Files), verb, c.Reason)
	if !c.DiskOK {
		msg += fmt.Sprintf(" It needs %s free, %s available.", humanBytes(c.NeedsDiskBytes), humanBytes(c.FreeDiskBytes))
	}
	if c.RestoreOffered {
		msg += " Its key no longer opens the encrypted file: watchtower db encrypt --restore-plaintext goes back to the unencrypted copy."
	}
	return msg
}

// The restore's sentences (spec §6.3.1, §6.5); busy and daemon_running are
// db encrypt's.
const (
	restoreSentenceNotNeeded      = "Nothing to restore: no encryption is waiting to finish."
	restoreSentenceKeyWorks       = "This database opens with its key, so there is nothing to restore. Watchtower finishes the encryption at its next launch."
	restoreSentenceKeyUnavailable = "Watchtower can't read its database key right now. Unlock this Mac and try again."
	restoreSentenceInUse          = "Another process still has the database open. Quit it and try again."
	restoreSentenceCopyDamaged    = "The unencrypted copy is damaged and can't be restored. Send a report with Report a Problem… so we can look into it."
)

// restoreFailure is a refusal or failure of --restore-plaintext: its code,
// sentence and exit.
type restoreFailure struct {
	code, msg string
	exit      int
}

// restoreFailedLine is --restore-plaintext's --json line on a refusal or
// failure. files and set_aside appear only when the call set something aside
// before it stopped (a resumed restore given up because the key works again).
type restoreFailedLine struct {
	Restored bool     `json:"restored"`
	Files    []string `json:"files,omitempty"`
	SetAside []string `json:"set_aside,omitempty"`
	Error    string   `json:"error"`
	Message  string   `json:"message"`
}

// runDBEncryptRestore is `db encrypt --restore-plaintext` (spec §6.3.1):
// the agent refusal first, then the daemon rule, then the restore.
func runDBEncryptRestore(cmd *cobra.Command) error {
	out := cmd.OutOrStdout()
	if dbEncryptFlagCheck || dbEncryptFlagIfDue || dbEncryptFlagForce {
		return reportRestoreFailure(out, dbencrypt.RestoreResult{},
			restoreFailure{"failed", "--restore-plaintext takes none of --check, --if-due or --force", 1})
	}
	if err := refuseUnderAgent("restore the unencrypted copy of the database"); err != nil {
		return reportRestoreFailure(out, dbencrypt.RestoreResult{}, restoreFailure{"refused_under_agent", err.Error(), 1})
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return reportRestoreFailure(out, dbencrypt.RestoreResult{}, restoreFailure{"failed", err.Error(), 1})
	}
	if daemonRunningForCompact(cfg) {
		return reportRestoreFailure(out, dbencrypt.RestoreResult{}, restoreFailure{"daemon_running", startFreshDaemonRunning, 3})
	}
	ctx, cancel := notifyShutdownContext(cmd.Context(), stderrLogf)
	defer cancel()
	opts := dbencrypt.Options{Store: keyStore(), Version: Version}
	res, err := encryptRestore(ctx, filepath.Dir(cfg.DBPath()), opts)
	if err != nil {
		return reportRestoreFailure(out, res, classifyRestoreError(res, err))
	}
	if dbEncryptFlagJSON {
		return json.NewEncoder(out).Encode(res)
	}
	_, err = fmt.Fprintln(out, restoredSentence(res))
	return err
}

// classifyRestoreError names a restore error (spec §6.3.1's exits). A
// key_works that comes after the call set files aside (a resumed restore)
// says what it did instead of "nothing to restore".
func classifyRestoreError(res dbencrypt.RestoreResult, err error) restoreFailure {
	switch {
	case errors.Is(err, dbencrypt.ErrBusy):
		return restoreFailure{"busy", encryptSentenceBusy, 6}
	case errors.Is(err, dbencrypt.ErrInUse):
		return restoreFailure{"in_use", restoreSentenceInUse, 5}
	case errors.Is(err, dbencrypt.ErrNotNeeded):
		return restoreFailure{"not_needed", restoreSentenceNotNeeded, 1}
	case errors.Is(err, dbencrypt.ErrKeyWorks) && len(res.SetAside) > 0:
		return restoreFailure{"key_works", "Restored the unencrypted copy of " + joinNames(res.Files) +
			". Set aside, never deleted: " + strings.Join(res.SetAside, ", ") +
			". The rest opens with its key, so it was not restored. Watchtower finishes the encryption at its next launch.", 1}
	case errors.Is(err, dbencrypt.ErrKeyWorks):
		return restoreFailure{"key_works", restoreSentenceKeyWorks, 1}
	case errors.Is(err, dbencrypt.ErrKeyUnavailable):
		return restoreFailure{"key_unavailable", restoreSentenceKeyUnavailable, 1}
	case errors.Is(err, dbencrypt.ErrCopyDamaged):
		return restoreFailure{"copy_damaged", restoreSentenceCopyDamaged, 1}
	case errors.Is(err, dbencrypt.ErrOrphanTemp):
		return restoreFailure{"orphan_temp", orphanTempSentence(err), 1}
	case errors.Is(err, dbencrypt.ErrRestoreUnfinished):
		return restoreFailure{"restore_unfinished", encryptSentenceRestoreUnfinished, 1}
	}
	return restoreFailure{"failed", encryptErrorSentence(err), 1}
}

// reportRestoreFailure prints the failure (the JSON line with --json) and
// returns its exit for Execute, which prints the sentence to stderr.
func reportRestoreFailure(out io.Writer, res dbencrypt.RestoreResult, f restoreFailure) error {
	err := &exitCodeError{code: f.exit, err: errors.New(f.msg)}
	if dbEncryptFlagJSON {
		line := restoreFailedLine{Files: res.Files, SetAside: res.SetAside, Error: f.code, Message: f.msg}
		if len(res.SetAside) == 0 {
			line.Files = nil
		}
		if encErr := json.NewEncoder(out).Encode(line); encErr != nil {
			return errors.Join(err, fmt.Errorf("printing the result: %w", encErr))
		}
	}
	return err
}

// restoredSentence is a finished restore's human line.
func restoredSentence(res dbencrypt.RestoreResult) string {
	if len(res.Files) == 0 {
		return "Finished the restore of the unencrypted copy."
	}
	return "Restored the unencrypted copy of " + joinNames(res.Files) + ". Set aside, never deleted: " +
		strings.Join(res.SetAside, ", ") + ". Encryption is not tried again until the next update."
}
