package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/dbencrypt"
)

var (
	dbPlaintextCopiesFlagDelete bool
	dbPlaintextCopiesFlagJSON   bool
)

var dbPlaintextCopiesCmd = &cobra.Command{
	Use:   "plaintext-copies [--delete NAME…] [--json]",
	Short: "List, or delete, older unencrypted copies of the database in its folder",
	Long: `Lists the plaintext copies of the database in the workspace folder: files
that start with SQLite's header, other than watchtower.db, agentlog.db, their
-wal/-shm/-journal files and the encryption step's own .encrypting files.

--delete NAME… deletes the named copies with their -wal/-shm/-journal files,
after checking each again; if any named file is not a plaintext copy, nothing
is deleted. Refused under an AI agent.

Exit 1 on a refusal or failure. With --json the last stdout line is
{"copies":[{"name":…,"bytes":…}]}, {"ok":true,"deleted":[…]} or
{"ok":false,"error":"<code>","message":"…"}.`,
	Args: cobra.ArbitraryArgs,
	// Not the root's ensureSchemaFormat: listing reads file headers only and
	// never opens the database.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE:              runDBPlaintextCopies,
}

func init() {
	dbPlaintextCopiesCmd.Flags().BoolVar(&dbPlaintextCopiesFlagDelete, "delete", false, "delete the copies named as arguments")
	dbPlaintextCopiesCmd.Flags().BoolVar(&dbPlaintextCopiesFlagJSON, "json", false, "print the result as one JSON line")
	dbCmd.AddCommand(dbPlaintextCopiesCmd)
}

// Seams for tests.
var (
	plaintextCopiesFind   = dbencrypt.FindCopies
	plaintextCopiesDelete = dbencrypt.DeleteCopies
)

// plaintextCopiesList is the list's --json line.
type plaintextCopiesList struct {
	Copies []dbencrypt.Copy `json:"copies"`
}

// plaintextCopiesLine is the delete's --json line, and any failure's.
type plaintextCopiesLine struct {
	OK      bool     `json:"ok"`
	Deleted []string `json:"deleted,omitempty"`
	Error   string   `json:"error,omitempty"`
	Message string   `json:"message,omitempty"`
}

func runDBPlaintextCopies(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	switch {
	case dbPlaintextCopiesFlagDelete && len(args) == 0:
		return plaintextCopiesFailed(out, "failed", "--delete needs the names of the copies to delete")
	case !dbPlaintextCopiesFlagDelete && len(args) > 0:
		return plaintextCopiesFailed(out, "failed", "names are taken only with --delete")
	}
	if dbPlaintextCopiesFlagDelete {
		if err := refuseUnderAgent("delete plaintext copies of the database"); err != nil {
			return plaintextCopiesFailed(out, "refused_under_agent", err.Error())
		}
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return plaintextCopiesFailed(out, "failed", err.Error())
	}
	dir := filepath.Dir(cfg.DBPath())
	if dbPlaintextCopiesFlagDelete {
		return deletePlaintextCopies(out, dir, args)
	}
	copies, err := plaintextCopiesFind(dir)
	if err != nil {
		return plaintextCopiesFailed(out, "failed", err.Error())
	}
	if dbPlaintextCopiesFlagJSON {
		return json.NewEncoder(out).Encode(plaintextCopiesList{Copies: copies})
	}
	if len(copies) == 0 {
		_, err := fmt.Fprintln(out, "No plaintext copies of the database.")
		return err
	}
	for _, c := range copies {
		if _, err := fmt.Fprintf(out, "%s\t%s\n", c.Name, humanBytes(c.Bytes)); err != nil {
			return err
		}
	}
	return nil
}

// deletePlaintextCopies deletes names (all or none, DeleteCopies' rule).
// A name that is not a copy gets spec §9's sentence.
func deletePlaintextCopies(out io.Writer, dir string, names []string) error {
	err := plaintextCopiesDelete(dir, names)
	var nac *dbencrypt.NotACopyError
	switch {
	case errors.As(err, &nac):
		return plaintextCopiesFailed(out, "not_a_copy", nac.Name+" is not a plaintext copy of the database any more; nothing was deleted.")
	case err != nil:
		return plaintextCopiesFailed(out, "failed", err.Error())
	}
	if dbPlaintextCopiesFlagJSON {
		return json.NewEncoder(out).Encode(plaintextCopiesLine{OK: true, Deleted: names})
	}
	_, err = fmt.Fprintf(out, "Deleted %s.\n", strings.Join(names, ", "))
	return err
}

// plaintextCopiesFailed prints a refusal or failure (the JSON line with
// --json) and returns it as exit 1; Execute prints the sentence to stderr.
func plaintextCopiesFailed(out io.Writer, code, msg string) error {
	err := &exitCodeError{code: 1, err: errors.New(msg)}
	if dbPlaintextCopiesFlagJSON {
		if encErr := json.NewEncoder(out).Encode(plaintextCopiesLine{Error: code, Message: msg}); encErr != nil {
			return errors.Join(err, fmt.Errorf("printing the result: %w", encErr))
		}
	}
	return err
}
