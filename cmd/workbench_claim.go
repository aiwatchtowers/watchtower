package cmd

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

var workbenchClaimCmd = &cobra.Command{
	Use:   "claim",
	Short: "Named resources the sessions of a workbench hold",
	Long: "take and release act for this terminal session ($WATCHTOWER_TERMINAL_SESSION_ID) as the MCP tool claim\n" +
		"does (agents use the tool; the CLI is for tests and scripts): one session holds a key at a time, a held\n" +
		"key is refused held_by with the holder's id. list shows every claim of the workbench and needs no session.",
}

var (
	claimFlagWorkbench int64
	claimFlagKey       string
	claimFlagNote      string
	claimFlagJSON      bool
)

func init() {
	take := &cobra.Command{Use: "take", Short: "Take a key for this session", Args: cobra.NoArgs, RunE: runWorkbenchClaimTake}
	release := &cobra.Command{Use: "release", Short: "Release this session's claim on a key", Args: cobra.NoArgs, RunE: runWorkbenchClaimRelease}
	list := &cobra.Command{Use: "list", Short: "List the workbench's claims", Args: cobra.NoArgs, RunE: runWorkbenchClaimList}
	take.Flags().StringVar(&claimFlagNote, "note", "", "what the session does with the key")
	for _, c := range []*cobra.Command{take, release, list} {
		c.Flags().Int64Var(&claimFlagWorkbench, "workbench", 0, "the workbench id (required)")
		c.Flags().BoolVar(&claimFlagJSON, "json", false, "output JSON")
		if c != list {
			c.Flags().StringVar(&claimFlagKey, "key", "", "the resource's name")
		}
		workbenchClaimCmd.AddCommand(c)
	}
	workbenchCmd.AddCommand(workbenchClaimCmd)
}

// claimRow is one claim in list's --json answer.
type claimRow struct {
	Key          string `json:"key"`
	SessionID    int64  `json:"session_id"`
	SessionTitle string `json:"session_title"`
	Note         string `json:"note,omitempty"`
	Since        string `json:"since"`
}

// claimResult is take's and release's --json answer.
type claimResult struct {
	Key   string `json:"key"`
	State string `json:"state"`
}

// claimCaller opens the database and returns the calling terminal session,
// which must belong to --workbench.
func claimCaller(cmd *cobra.Command) (*db.DB, int64, string, error) {
	if claimFlagWorkbench <= 0 {
		return nil, 0, "", usageError("--workbench: a positive workbench id is required")
	}
	key, err := agentbus.NormalizeKey(claimFlagKey)
	if err != nil {
		return nil, 0, "", claimRefused(cmd, err)
	}
	caller, err := envTerminalSession(os.LookupEnv)
	if err != nil {
		return nil, 0, "", err
	}
	if caller == 0 {
		return nil, 0, "", usageError("claims are held by a terminal session (%s): run this inside one", terminalSessionEnv)
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return nil, 0, "", err
	}
	s, err := database.GetTerminalSession(caller)
	if err != nil || s.WorkbenchID.Int64 != claimFlagWorkbench {
		_ = database.Close()
		if err != nil && !errors.Is(err, db.ErrTerminalSessionNotFound) {
			return nil, 0, "", err
		}
		return nil, 0, "", usageError("terminal session %d is not a session of workbench %d", caller, claimFlagWorkbench)
	}
	return database, caller, key, nil
}

func runWorkbenchClaimTake(cmd *cobra.Command, _ []string) error {
	database, caller, key, err := claimCaller(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := agentbus.Take(cmdContext(cmd), database, claimFlagWorkbench, caller, key, claimFlagNote, time.Now()); err != nil {
		return claimRefused(cmd, err)
	}
	return printClaimResult(cmd, key, "held")
}

func runWorkbenchClaimRelease(cmd *cobra.Command, _ []string) error {
	database, caller, key, err := claimCaller(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := agentbus.Release(cmdContext(cmd), database, claimFlagWorkbench, caller, key); err != nil {
		return claimRefused(cmd, err)
	}
	return printClaimResult(cmd, key, "released")
}

func printClaimResult(cmd *cobra.Command, key, state string) error {
	if claimFlagJSON {
		return writeJSON(cmd.OutOrStdout(), claimResult{Key: key, State: state})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", plainText(key), state)
	return nil
}

func runWorkbenchClaimList(cmd *cobra.Command, _ []string) error {
	if claimFlagWorkbench <= 0 {
		return usageError("--workbench: a positive workbench id is required")
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := workbenchListScope(database, claimFlagWorkbench, "claims"); err != nil {
		return err
	}
	claims, err := agentbus.List(cmdContext(cmd), database, claimFlagWorkbench)
	if err != nil {
		return err //nolint:wrapcheck // List names the workbench
	}
	rows := make([]claimRow, 0, len(claims))
	for _, c := range claims {
		rows = append(rows, claimRow{Key: c.Key, SessionID: c.SessionID, SessionTitle: c.SessionTitle, Note: c.Note, Since: c.Since})
	}
	if claimFlagJSON {
		return writeJSON(cmd.OutOrStdout(), rows)
	}
	for _, r := range rows {
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t#%d %s\t%s\t%s\n", plainText(r.Key), r.SessionID, plainText(r.SessionTitle), r.Since, plainText(r.Note))
	}
	return nil
}

// claimRefused answers a claim refusal ("<code>: <sentence>", spec D42): with
// --json an ok:false result with its code, exit 1 either way; any other error
// as is.
func claimRefused(cmd *cobra.Command, err error) error {
	var r *workbenchfolders.Refusal
	if !errors.As(err, &r) {
		return err
	}
	if claimFlagJSON {
		if werr := writeJSON(cmd.OutOrStdout(), sessionStartRefusal{ErrorCode: r.Code, Error: r.Error()}); werr != nil {
			return werr
		}
	}
	// The text names a key, title and note other agents wrote: print it plain.
	return &exitCodeError{code: 1, err: errors.New(plainText(r.Error()))}
}

// plainText is s for a terminal: every control, format (Cf) and line-separator
// rune becomes a visible \uXXXX escape and every invalid UTF-8 byte \xNN, so no
// stored text disappears. Printable runes, backslashes included, print as
// stored, so a listed key can be pasted into release. A key that literally
// contains an escape text stays ambiguous (accepted: release needs the holder
// to match). JSON output stays raw.
func plainText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size <= 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029':
			if r > 0xFFFF {
				fmt.Fprintf(&b, `\U%08x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// workbenchListScope confines a caller inside a terminal session to its own
// workbench's rows (what names them: claims, wakes), and one under another
// agent marker (no session to scope by) is refused; the owner's sessionless
// use is unrestricted.
func workbenchListScope(database *db.DB, workbenchID int64, what string) error {
	caller, err := envTerminalSession(os.LookupEnv)
	if err != nil {
		return err
	}
	if caller == 0 {
		for _, name := range agentEnvMarkers {
			if os.Getenv(name) != "" {
				return usageError("refusing to list %s under an AI agent (%s is set) outside a workbench session", what, name)
			}
		}
		return nil
	}
	s, err := database.GetTerminalSession(caller)
	if err != nil && !errors.Is(err, db.ErrTerminalSessionNotFound) {
		return err //nolint:wrapcheck // GetTerminalSession names the session
	}
	if err != nil || s.WorkbenchID.Int64 != workbenchID {
		return usageError("inside terminal session %d only its own workbench's %s can be listed", caller, what)
	}
	return nil
}
