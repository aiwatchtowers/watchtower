package cmd

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbshell"
	"watchtower/internal/sqlcipher"
)

var (
	dbShellFlagWrite   bool
	dbShellFlagFile    string
	dbShellFlagCommand string
	dbShellFlagJSON    bool
	dbShellFlagTSV     bool
)

var dbShellCmd = &cobra.Command{
	Use:   "shell [--write] [--file PATH] [-c SQL] [--json|--tsv]",
	Short: "Run SQL against the workspace database (sqlite3 can't open an encrypted one)",
	Long: `Opens the workspace database with its key and runs SQL on it, read-only
unless --write is given. With -c it runs those statements; otherwise it reads
statements from stdin: interactively on a terminal (prompt "wt> "), or as a
script from a pipe or file. Statements end with ";".

Dot-commands: .tables, .schema [table], .mode table|tsv|json,
.timer on|off, .quit (or .exit).

--file PATH opens another Watchtower database instead: a plaintext file as
it is, an encrypted one with the key its dbkey.json names. An encrypted file
with no dbkey.json beside it is refused; a copy from another Mac opens only
after "watchtower db key recovery unlock" in its workspace.

Without --write the file opens read-only (VACUUM is refused too); --write
is refused under an AI agent. In every mode the database key's pragmas
(key, rekey, cipher_…), sqlcipher_export and ATTACH … KEY are refused: no
re-key, no unencrypted copy. An error in -c or script mode exits 1
after printing the SQLite error; the interactive shell keeps going.`,
	Args: cobra.NoArgs,
	// Not the root's ensureSchemaFormat: a read-only look at the database
	// never upgrades its schema.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE:              runDBShell,
}

func init() {
	f := dbShellCmd.Flags()
	f.BoolVar(&dbShellFlagWrite, "write", false, "allow statements that write (refused under an AI agent)")
	f.StringVar(&dbShellFlagFile, "file", "", "open this Watchtower database file instead of the workspace's")
	f.StringVarP(&dbShellFlagCommand, "command", "c", "", "run these statements and exit")
	f.BoolVar(&dbShellFlagJSON, "json", false, "print each statement's rows as one JSON array")
	f.BoolVar(&dbShellFlagTSV, "tsv", false, "print rows tab-separated")
	dbShellCmd.MarkFlagsMutuallyExclusive("json", "tsv")
	dbCmd.AddCommand(dbShellCmd)
}

// dbShellBusy is how long a statement waits for another process's lock.
const dbShellBusy = 5 * time.Second

// errShellNoSidecar is an encrypted --file with no dbkey.json beside it.
var errShellNoSidecar = errors.New("this file is encrypted and has no dbkey.json beside it; " +
	"a copy from another Mac opens only after `watchtower db key recovery unlock` in its workspace")

// dbShellInteractive reports whether in is a terminal; a seam for tests.
var dbShellInteractive = func(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func runDBShell(cmd *cobra.Command, _ []string) error {
	if dbShellFlagWrite {
		if err := refuseUnderAgent("write with db shell"); err != nil {
			return err
		}
	}
	// A query reads any table, so any ticked source closes the shell; --file
	// may name a copy of the workspace's own database.
	hidden, err := loadRawHiddenFromAgent()
	if err != nil {
		return err
	}
	if err := rawRefusal(hidden); err != nil {
		return err
	}
	path, err := dbShellPath()
	if err != nil {
		return err
	}
	// Without --write the file opens read-only at the SQLite level (mode=ro):
	// query_only alone does not stop pager-level pragmas (journal_mode, a
	// re-key) or ATTACH creating a file.
	open := db.OpenReadOnly
	if dbShellFlagWrite {
		open = db.OpenExistingRW
	}
	database, err := open(path, dbShellBusy)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	conn, err := database.Conn(ctx)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer func() { _ = conn.Close() }()

	s := &shellSession{conn: conn, out: cmd.OutOrStdout(), errOut: cmd.ErrOrStderr(), mode: dbshell.ModeTable,
		readOnly: !dbShellFlagWrite}
	switch {
	case dbShellFlagJSON:
		s.mode = dbshell.ModeJSON
	case dbShellFlagTSV:
		s.mode = dbshell.ModeTSV
	}
	if cmd.Flags().Changed("command") {
		return s.run(ctx, strings.NewReader(dbShellFlagCommand), false)
	}
	in := cmd.InOrStdin()
	return s.run(ctx, in, dbShellInteractive(in))
}

// dbShellPath is the database the shell opens: --file, checked to be
// openable here, or the workspace's.
func dbShellPath() (string, error) {
	if dbShellFlagFile == "" {
		cfg, err := workspaceConfigFromFlags()
		if err != nil {
			return "", err
		}
		return cfg.DBPath(), checkShellFile(cfg.DBPath(), false)
	}
	path, err := filepath.Abs(dbShellFlagFile)
	if err != nil {
		return "", fmt.Errorf("--file: %w", err)
	}
	return path, checkShellFile(path, true)
}

// checkShellFile refuses a missing or empty database, and an encrypted
// --file whose key no sidecar names (the key source would read it as the
// workspace's key gone missing, offering Start fresh for a mere copy).
func checkShellFile(path string, other bool) error {
	state, err := dbfile.Classify(path)
	if err != nil {
		return err
	}
	switch {
	case state == dbfile.Absent:
		return fmt.Errorf("no database at %s", path)
	case state == dbfile.Encrypted && other:
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), dbkey.SidecarFile)); errors.Is(err, fs.ErrNotExist) {
			return errShellNoSidecar
		}
	}
	return nil
}

// shellSession runs statements and dot-commands on one connection, so a
// BEGIN … COMMIT typed over several statements stays on it.
type shellSession struct {
	conn        *sql.Conn
	out, errOut io.Writer
	mode        dbshell.Mode
	timer       bool
	// readOnly is a shell without --write: its handle is query_only, and
	// no statement may turn that off.
	readOnly bool
}

const (
	shellPrompt     = "wt> "
	shellContinuing = "...> "
)

// run reads in line by line. A dot-command is taken only at the start of a
// statement. Non-interactive, the first error ends the run (the caller
// prints it and exits 1) and a last statement without ";" runs at the end
// of input; interactive, an error is printed and the shell keeps going.
func (s *shellSession) run(ctx context.Context, in io.Reader, interactive bool) error {
	r := bufio.NewReader(in)
	pending := ""
	for {
		if interactive {
			prompt := shellPrompt
			if pending != "" {
				prompt = shellContinuing
			}
			if _, err := io.WriteString(s.out, prompt); err != nil {
				return err
			}
		}
		line, readErr := r.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return fmt.Errorf("reading input: %w", readErr)
		}
		quit, err := s.line(ctx, &pending, line)
		if err != nil {
			if !interactive {
				return err
			}
			pending = ""
			if _, werr := fmt.Fprintf(s.errOut, "Error: %v\n", err); werr != nil {
				return werr
			}
		}
		if quit {
			return nil
		}
		if readErr != nil {
			break
		}
	}
	if interactive {
		_, err := io.WriteString(s.out, "\n")
		return err
	}
	if strings.TrimSpace(pending) == "" {
		return nil
	}
	return s.exec(ctx, pending)
}

// line handles one input line: a dot-command, or more statement text whose
// complete statements run now and whose rest stays pending.
func (s *shellSession) line(ctx context.Context, pending *string, line string) (quit bool, err error) {
	if *pending == "" && dbshell.IsDot(line) {
		return s.dot(ctx, line)
	}
	stmts, rest := dbshell.Split(*pending + line)
	*pending = rest
	for _, stmt := range stmts {
		if err := s.exec(ctx, stmt); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (s *shellSession) dot(ctx context.Context, line string) (quit bool, err error) {
	d, err := dbshell.ParseDot(line)
	if err != nil {
		return false, err
	}
	switch d.Kind {
	case dbshell.DotQuit:
		return true, nil
	case dbshell.DotMode:
		s.mode = d.Mode
		return false, nil
	case dbshell.DotTimer:
		s.timer = d.Timer
		return false, nil
	case dbshell.DotTables, dbshell.DotSchema:
		// Queried below.
	}
	q, args := d.Query()
	res, err := s.query(ctx, q, args...)
	if err != nil {
		return false, err
	}
	suffix := ""
	if d.Kind == dbshell.DotSchema {
		suffix = ";"
	}
	for _, row := range res.Rows {
		if _, err := fmt.Fprintln(s.out, dbshell.Cell(row[0])+suffix); err != nil {
			return false, err
		}
	}
	return false, nil
}

// exec runs one statement and prints its rows in the current mode; with
// the timer on, its run time goes to stderr (stdout may be JSON).
func (s *shellSession) exec(ctx context.Context, stmt string) error {
	if err := dbshell.Check(stmt, s.readOnly); err != nil {
		return err
	}
	start := time.Now()
	res, err := s.query(ctx, stmt)
	// Checked on a failed statement too: one that turned query_only off
	// and then failed must not leave the interactive handle writable. The
	// statement's own error comes first.
	qerr := s.checkQueryOnly(ctx)
	switch {
	case err != nil && qerr != nil:
		return fmt.Errorf("%w; then %w", s.explain(err), qerr)
	case err != nil:
		return s.explain(err)
	case qerr != nil:
		return qerr
	}
	if err := dbshell.Write(s.out, s.mode, res); err != nil {
		return err
	}
	if s.timer {
		if _, err := fmt.Fprintf(s.errOut, "Run Time: %.3fs\n", time.Since(start).Seconds()); err != nil {
			return err
		}
	}
	return nil
}

// explain puts the read-only sentence before SQLite's own error when a
// read-only shell's statement tried to write (SQLITE_READONLY).
func (s *shellSession) explain(err error) error {
	var se sqlcipher.Error
	if s.readOnly && errors.As(err, &se) && se.Code == sqlcipher.ErrReadonly {
		return fmt.Errorf("%w (%w)", dbshell.ErrReadOnly, err)
	}
	return err
}

// checkQueryOnly is the read-only shell's last line behind the mode=ro open
// and dbshell.Check: should a statement still have turned query_only off,
// it is turned back on and the statement reported refused.
func (s *shellSession) checkQueryOnly(ctx context.Context) error {
	if !s.readOnly {
		return nil
	}
	var on bool
	if err := s.conn.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&on); err != nil {
		return fmt.Errorf("checking the read-only handle: %w", err)
	}
	if on {
		return nil
	}
	if _, err := s.conn.ExecContext(ctx, `PRAGMA query_only = 1`); err != nil {
		return fmt.Errorf("restoring the read-only handle: %w", err)
	}
	return dbshell.ErrReadOnly
}

func (s *shellSession) query(ctx context.Context, q string, args ...any) (dbshell.Result, error) {
	rows, err := s.conn.QueryContext(ctx, q, args...)
	if err != nil {
		return dbshell.Result{}, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return dbshell.Result{}, err
	}
	res := dbshell.Result{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return dbshell.Result{}, err
		}
		res.Rows = append(res.Rows, vals)
	}
	return res, rows.Err()
}
