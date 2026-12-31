package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmanblock"
)

// The owner's buttons on a blocked task (spec
// 2026-12-25-watchman-fewer-handoffs part 3), and what they share with those
// on a stopped command (watchman_guard.go). They speak to the agent in the
// owner's name, so each refuses under an agent and needs his confirmation in
// the running app (WATCHMAN-01, AGENT-07).

var (
	ownerPressFlagJSON bool
	ownerPressFlagNote string
	ownerPressFlagSeen string

	// watchmanReadsLater is when the agent reads a line, for the owner; "" =
	// now: one of readers runs in the host and a daemon is there to type it.
	// err is a host that could not be asked. Tests replace it.
	watchmanReadsLater = func(ctx context.Context, cfg *config.Config, readers []int64) (later string, err error) {
		switch {
		case len(readers) == 0:
			return readsWithSession, nil
		case !watchmanDaemonRunning(cfg):
			return readsWithDaemon, nil
		}
		ctx, cancel := context.WithTimeout(ctx, watchmanAgentRunsWait)
		defer cancel()
		runs, err := watchmanHostRuns(ctx, cfg)
		if err != nil || !slices.ContainsFunc(readers, func(session int64) bool { return runs[session] }) {
			return readsWithSession, err
		}
		return "", nil
	}
)

// watchmanHostRuns is the sessions the host runs; tests replace it.
var watchmanHostRuns = hostRuns

const (
	readsWithSession = "Saved. The agent reads it when its session runs."
	readsWithDaemon  = "Saved. The agent reads it when Watchtower's background service runs."
)

// watchmanAgentRunsWait bounds the look at the session host after a press.
const watchmanAgentRunsWait = 3 * time.Second

func init() {
	block := &cobra.Command{
		Use:   "block",
		Short: "Settle what holds a blocked task, and tell its agent",
	}
	for _, v := range []struct {
		verb        watchmanact.BlockVerb
		short, said string
	}{
		{watchmanact.BlockDone, "You did the step the task waits for", "The task goes on."},
		{watchmanact.BlockCant, "You cannot do the step; the agent finds another way", "The task goes on another way."},
		{watchmanact.BlockUnblock, "End the block, whatever it is", "The task is not blocked any more."},
		{watchmanact.BlockGoOn, "End your own hold or the task's wait", "The task goes on."},
		{watchmanact.BlockKeep, "Keep waiting for something outside, 24 hours more", "It waits 24 hours more."},
		{watchmanact.BlockAsk, "Ask the agent what it needs", "The agent is asked."},
		{watchmanact.BlockSend, "Tell an agent that cannot say what it needs what to do (--note)", "The task goes on."},
	} {
		c := &cobra.Command{Use: string(v.verb) + " <target>", Short: v.short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return runWatchmanBlockVerb(cmd, v.verb, args[0], v.said)
			}}
		addOwnerPressFlags(c)
		addOwnerSeenFlag(c)
		block.AddCommand(c)
	}
	show := &cobra.Command{
		Use:   "show <target>...",
		Short: "What holds blocked tasks, and what you are asked",
		Long: "Prints the question or step of each blocked task of a workbench, handed to Watchman or not; --json adds its\n" +
			"buttons and details. Tasks that are not blocked and unknown ones are left out. It only reads.",
		Args: cobra.MinimumNArgs(1),
		RunE: runWatchmanBlockShow,
	}
	show.Flags().BoolVar(&ownerPressFlagJSON, "json", false, "print JSON")
	block.AddCommand(show)
	watchmanCmd.AddCommand(block)
}

// maxBlockShow is how many tasks one `watchman block show` takes.
const maxBlockShow = 50

// watchmanBlockShowJSON is `watchman block show --json` (pinned by TestBlockShow).
type watchmanBlockShowJSON struct {
	Blocks []watchmanblock.TaskBlock `json:"blocks"`
}

func runWatchmanBlockShow(cmd *cobra.Command, args []string) error {
	if len(args) > maxBlockShow {
		return fmt.Errorf("%d tasks asked, at most %d fit", len(args), maxBlockShow)
	}
	tasks := make([]int64, 0, len(args))
	for _, arg := range args {
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("%q is no task number", arg)
		}
		tasks = append(tasks, id)
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	// It only reads: it never creates or migrates the database.
	database, err := db.OpenExisting(cfg.DBPath(), watchmanCheckBusy)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	ctx := cmdContext(cmd)
	tx, err := database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("reading the blocked tasks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	blocks, err := watchmanblock.LoadTasks(ctx, tx, tasks, time.Now())
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if ownerPressFlagJSON {
		return writeJSON(w, watchmanBlockShowJSON{Blocks: blocks})
	}
	for _, b := range blocks {
		fmt.Fprintf(w, "%d: %s\n", b.Target, strings.Join(b.Block.Lines, "\n  "))
	}
	return nil
}

func addOwnerPressFlags(c *cobra.Command) {
	c.Flags().BoolVar(&ownerPressFlagJSON, "json", false, "print JSON")
	c.Flags().StringVar(&ownerPressFlagNote, "note", "", "your words to the agent")
}

func addOwnerSeenFlag(c *cobra.Command) {
	c.Flags().StringVar(&ownerPressFlagSeen, "seen", "", "the key of the block you saw; if another question is there now, nothing is done")
}

// needsSeen refuses an empty --seen: a lost key must not press on whatever is
// there.
func needsSeen(cmd *cobra.Command) error {
	if ownerPressFlagSeen == "" && cmd.Flags().Changed("seen") {
		return errors.New("--seen needs the key of the block you saw")
	}
	return nil
}

func runWatchmanBlockVerb(cmd *cobra.Command, verb watchmanact.BlockVerb, arg, said string) error {
	if err := refuseUnderAgent("watchman block " + string(verb)); err != nil {
		return err
	}
	if err := needsSeen(cmd); err != nil {
		return err
	}
	return runOwnerPress(cmd, arg, func(ctx context.Context, database *db.DB, task int64, note string) (ownerPress, error) {
		res, err := watchmanact.PressBlock(ctx, database, ownerConfirms("settle a blocked task"), verb, task, note, ownerPressFlagSeen, time.Now)
		if res.Moved {
			said = "Something else holds the task now. Nothing is done; look at it and press again."
		}
		return ownerPress{settled: res.Settled, moved: res.Moved, notDone: res.Moved, to: res.Recipient, said: said}, err
	})
}

// ownerPressJSON is the --json answer of `watchman guard allow|deny|retry` and
// `watchman block …` (keys pinned by TestBlockVerbs). Settled: somebody was
// first. Moved: the pull request got new commits or another base, nothing is
// allowed, ask again; with ok false and no error, another question or block than
// --seen is there and nothing is written. Told: false after a press that worked
// when the agent reads its line only later; Later says when, for the owner, and
// is left out else.
type ownerPressJSON struct {
	OK      bool   `json:"ok"`
	Settled bool   `json:"settled"`
	Moved   bool   `json:"moved"`
	Told    bool   `json:"told"`
	Later   string `json:"later,omitempty"`
	Error   string `json:"error"`
}

// ownerPress is what one of these verbs did; said is its plain answer.
type ownerPress struct {
	settled, moved bool
	notDone        bool // ok is false though nothing failed
	to             watchmanact.Recipient
	said           string
}

type ownerPressFunc func(ctx context.Context, database *db.DB, id int64, note string) (ownerPress, error)

// runOwnerPress runs a verb that refused under an agent already, on the item
// or task arg, and wakes the daemon for the line it left.
func runOwnerPress(cmd *cobra.Command, arg string, run ownerPressFunc) error {
	id, err := strconv.ParseInt(arg, 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("%q is no item or task number", arg)
	}
	cfg, database, err := openWatchmanLimitsDB()
	if err != nil {
		return err
	}
	defer database.Close()
	ctx := cmdContext(cmd)
	did, err := run(ctx, database, id, ownerPressFlagNote)
	res := ownerPressJSON{OK: err == nil && !did.notDone, Settled: did.settled, Moved: did.moved}
	switch {
	case err != nil:
		res.Error = logredact.Full(err)
	case did.settled:
		did.said = "Already settled."
	case did.moved:
	case !did.to.Stored: // nothing waits for the agent
		res.Told = true
	default:
		watchmanWaitPointWake(cfg)()
		later, lerr := watchmanReadsLater(ctx, cfg, did.to.Readers)
		if lerr != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", lerr)
		}
		if res.Told, res.Later = later == "", later; later != "" {
			did.said += " " + later
		}
	}
	if ownerPressFlagJSON {
		return errors.Join(err, writeJSON(cmd.OutOrStdout(), res))
	}
	if err == nil {
		fmt.Fprintln(cmd.OutOrStdout(), did.said)
	}
	return err
}
