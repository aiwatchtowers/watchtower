package cmd

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
)

// The owner's instruction for a handed session or target (tuning spec §2,
// #2140), or a workbench's project goal (#2707), which the target's and the
// session's refine: `watchman instruct` sets it, armed or not; `watchman arm
// --instructions-file` sets it with the arming. Both are owner verbs
// (AGENT-07). The twin reads it only for an armed scope and it never lifts
// a hard limit (WATCHMAN-01, -04).

var (
	watchmanInstructFlagSession  int64
	watchmanInstructFlagTarget   int64
	watchmanInstructFlagBench    int64
	watchmanInstructFlagTextFile string
	watchmanInstructFlagJSON     bool
)

func init() {
	instruct := &cobra.Command{
		Use:   "instruct",
		Short: "Set the instruction Watchman follows for a session, a target or a workbench",
		Long: "Sets the instruction for --session N or --target N from --text-file F (`-` = stdin), handed to Watchman " +
			"or not: the next hand-over starts from it. --workbench N sets the project goal, which a target's and a " +
			"session's instruction refine (a workbench is instructed, never armed). An empty file clears it. The text " +
			"is trimmed and clipped to 2000 characters; it never lifts a hard limit.",
		Args: cobra.NoArgs,
		RunE: runWatchmanInstruct,
	}
	instruct.Flags().Int64Var(&watchmanInstructFlagSession, "session", 0, "terminal session id")
	instruct.Flags().Int64Var(&watchmanInstructFlagTarget, "target", 0, "target id")
	instruct.Flags().Int64Var(&watchmanInstructFlagBench, "workbench", 0, "workbench id (the project goal)")
	instruct.Flags().StringVar(&watchmanInstructFlagTextFile, "text-file", "", "file with the instruction (- = stdin; empty = clear)")
	instruct.Flags().BoolVar(&watchmanInstructFlagJSON, "json", false, "print JSON")
	watchmanCmd.AddCommand(instruct)
}

// watchmanInstructJSON is `watchman instruct --json` (keys pinned by
// TestWatchmanInstruct_JSONKeysPinned; the Desktop's sheet reads it).
// Instructions is the stored text after the trim and the clip.
type watchmanInstructJSON struct {
	OK           bool   `json:"ok"`
	Scope        string `json:"scope"`
	RefID        int64  `json:"ref_id"`
	Instructions string `json:"instructions"`
	Error        string `json:"error"`
}

// watchmanInstructionMaxBytes bounds an instruction file: a bigger one is
// refused with nothing written; within it the stored text is clipped to
// db.WatchmanInstructionMaxRunes.
const watchmanInstructionMaxBytes = 64 << 10

// readWatchmanFile reads what (an instruction, a goal file) from path (`-` =
// stdin), at most watchmanInstructionMaxBytes.
func readWatchmanFile(cmd *cobra.Command, path, what string) ([]byte, error) {
	var r io.Reader
	if path == "-" {
		r = cmd.InOrStdin()
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("reading the %s: %w", what, err)
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, watchmanInstructionMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the %s: %w", what, err)
	}
	// Refused, not cut: a cut could leave only blanks, which would clear.
	if len(b) > watchmanInstructionMaxBytes {
		return nil, fmt.Errorf("the %s is over %d KiB; Watchman keeps at most %d characters of an instruction",
			what, watchmanInstructionMaxBytes>>10, db.WatchmanInstructionMaxRunes)
	}
	return b, nil
}

// readWatchmanInstruction reads an instruction file (`-` = stdin), trimmed
// and clipped as it is stored.
func readWatchmanInstruction(cmd *cobra.Command, path string) (string, error) {
	b, err := readWatchmanFile(cmd, path, "instruction")
	if err != nil {
		return "", err
	}
	// Refused too: the Desktop reads text up to its first NUL, so a stored
	// NUL would show (and re-save) a cut text. The Desktop Goal Save refuses
	// the same input (`WatchmanInstructionQueries.saveWorkbenchText`, #2727).
	if bytes.IndexByte(b, 0) >= 0 {
		return "", errors.New("the instruction contains a NUL character")
	}
	return db.ClipWatchmanInstruction(string(b)), nil
}

func runWatchmanInstruct(cmd *cobra.Command, _ []string) error {
	out := watchmanInstructJSON{}
	err := watchmanInstruct(cmd, &out)
	out.OK = err == nil
	if err != nil {
		out.Error = err.Error()
	}
	if watchmanInstructFlagJSON {
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	if out.Instructions == "" {
		fmt.Fprintf(cmd.OutOrStdout(), "Instruction for %s %d cleared.\n", out.Scope, out.RefID)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "Instruction for %s %d saved.\n", out.Scope, out.RefID)
	}
	return nil
}

func watchmanInstruct(cmd *cobra.Command, out *watchmanInstructJSON) error {
	if err := refuseUnderAgent("set a Watchman instruction"); err != nil {
		return err
	}
	if !exactlyOne(watchmanInstructFlagSession != 0, watchmanInstructFlagTarget != 0, watchmanInstructFlagBench != 0) {
		return errors.New("name exactly one of --session N, --target N or --workbench N")
	}
	switch {
	case watchmanInstructFlagTarget != 0:
		out.Scope, out.RefID = "target", watchmanInstructFlagTarget
	case watchmanInstructFlagBench != 0:
		out.Scope, out.RefID = "workbench", watchmanInstructFlagBench
	default:
		out.Scope, out.RefID = "session", watchmanInstructFlagSession
	}
	if watchmanInstructFlagTextFile == "" {
		return errors.New("--text-file is required (an empty file clears the instruction)")
	}
	text, err := readWatchmanInstruction(cmd, watchmanInstructFlagTextFile)
	if err != nil {
		return err
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	if err := watchmanInstructRefExists(database, out.Scope, out.RefID); err != nil {
		return err
	}
	if err := database.SetWatchmanInstruction(out.Scope, out.RefID, text); err != nil {
		// A workbench is checked inside the write's transaction: one merged
		// or deleted since is refused, never written (spec #2727 §2).
		if errors.Is(err, db.ErrWorkbenchNotFound) {
			return fmt.Errorf("there is no workbench %d", out.RefID)
		}
		return err
	}
	out.Instructions = text
	return nil
}

// watchmanInstructRefExists refuses an instruction for a session or target
// that is not there (a workbench: SetWatchmanInstruction).
func watchmanInstructRefExists(database *db.DB, scope string, id int64) error {
	var err error
	switch scope {
	case "session":
		if _, err = database.GetTerminalSession(id); errors.Is(err, db.ErrTerminalSessionNotFound) {
			return fmt.Errorf("there is no session %d", id)
		}
	case "target":
		if _, err = database.WatchmanTargetWorkbench(id); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("there is no target %d", id)
		}
	}
	// A workbench is checked by the write itself, inside its transaction.
	return err
}
