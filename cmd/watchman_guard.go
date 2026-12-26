package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmanblock"
)

// The owner's answer to a command the guard stopped for him (spec
// 2026-12-25-watchman-fewer-handoffs part 3): allow, deny and retry are the
// app's buttons and refuse under an agent; allow and deny also need the owner's
// confirmation in the running app (WATCHMAN-01, AGENT-07). push-check is the
// pre-push hook's question; it can only use up a pass, so it runs anywhere.

const (
	// watchmanGuardPushBusy is push-check's wait for the write lock.
	watchmanGuardPushBusy = 2 * time.Second
	// watchmanGuardPushBytes caps the ref lines push-check reads.
	watchmanGuardPushBytes = 1 << 20
	// watchmanGuardPushWait bounds push-check's git; the hook waits 5 s in all.
	watchmanGuardPushWait = 2 * time.Second
)

var (
	watchmanGuardPushFlagDB     string
	watchmanGuardPushFlagGitDir string
	watchmanGuardPushFlagRemote string
	watchmanGuardPushFlagURL    string
	watchmanGuardPushFlagLook   bool

	// watchmanGuardGH runs gh for allow and retry; tests replace it.
	watchmanGuardGH watchmanact.RunFunc = watchmanact.ExecRun
)

func init() {
	guard := &cobra.Command{
		Use:   "guard",
		Short: "Answer a command Watchman's guard stopped for you",
	}
	verb := func(use, short, long string, run ownerPressFunc) {
		c := &cobra.Command{Use: use + " <item>", Short: short, Long: long, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error { return runWatchmanGuardVerb(cmd, use, args[0], run) }}
		addOwnerPressFlags(c)
		if use != "retry" { // it answers nothing
			addOwnerSeenFlag(c)
		}
		guard.AddCommand(c)
	}
	verb("allow", "Let the agent run the stopped command once, within 30 minutes",
		"The agent's identical command runs once within 30 minutes. A merge is read from GitHub again first: the\n"+
			"pass is for the merge of the commit you were asked about, and for new commits you are asked again.", runWatchmanGuardAllow)
	verb("deny", "Settle the stopped command without letting it run", "", runWatchmanGuardDeny)
	verb("retry", "Read the stopped merge's pull request from GitHub again", "", runWatchmanGuardRetry)
	show := &cobra.Command{
		Use:   "show <item>...",
		Short: "What you are asked about stopped commands",
		Long: "Prints the question of each stopped command you have still to answer; --json adds its buttons and details.\n" +
			"Settled and unknown items are left out. It only reads.",
		Args: cobra.MinimumNArgs(1),
		RunE: runWatchmanGuardShow,
	}
	show.Flags().BoolVar(&ownerPressFlagJSON, "json", false, "print JSON")
	guard.AddCommand(show)
	check := &cobra.Command{
		Use:    "push-check",
		Short:  "The pre-push hook's question: did the owner allow this very push (uses the pass up)",
		Hidden: true,
		Args:   cobra.NoArgs,
		// The hook names the database; no config is read.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE:              runWatchmanGuardPushCheck,
	}
	check.Flags().StringVar(&watchmanGuardPushFlagDB, "db", "", "the workspace database")
	check.Flags().StringVar(&watchmanGuardPushFlagGitDir, "git-dir", "", "the pushing worktree's git dir")
	check.Flags().StringVar(&watchmanGuardPushFlagRemote, "remote", "", "the remote's name")
	check.Flags().StringVar(&watchmanGuardPushFlagURL, "url", "", "the remote's address")
	check.Flags().BoolVar(&watchmanGuardPushFlagLook, "look", false, "only answer; the pass stays unused")
	guard.AddCommand(check)
	watchmanCmd.AddCommand(guard)
}

func runWatchmanGuardVerb(cmd *cobra.Command, verb, arg string, run ownerPressFunc) error {
	if err := refuseUnderAgent("watchman guard " + verb); err != nil {
		return err
	}
	if err := needsSeen(cmd); err != nil {
		return err
	}
	return runOwnerPress(cmd, arg, run)
}

func runWatchmanGuardAllow(ctx context.Context, database *db.DB, id int64, note string) (ownerPress, error) {
	res, to, err := watchmanact.AllowGuardStop(ctx, database, watchmanGuardGH, ownerConfirms("allow a stopped command"), id, note, ownerPressFlagSeen, time.Now)
	said := "Allowed once, for 30 minutes."
	switch {
	case res.Unseen:
		said = questionChanged
	case res.Moved:
		said = "The pull request changed. Nothing is allowed; look at it and allow it again."
	case res.Command != "":
		said = "Allowed once, for 30 minutes: " + res.Command
	}
	return ownerPress{settled: res.Settled, moved: res.Moved, notDone: res.Unseen, to: to, said: said}, err
}

const questionChanged = "The question changed since you saw it. Nothing is done; look at it and press again."

// maxGuardShow is how many items one `watchman guard show` takes.
const maxGuardShow = 50

// watchmanGuardShowJSON is `watchman guard show --json` (pinned by TestGuardShow).
type watchmanGuardShowJSON struct {
	Blocks []watchmanblock.StopBlock `json:"blocks"`
}

func runWatchmanGuardShow(cmd *cobra.Command, args []string) error {
	if len(args) > maxGuardShow {
		return fmt.Errorf("%d items asked, at most %d fit", len(args), maxGuardShow)
	}
	items := make([]int64, 0, len(args))
	for _, arg := range args {
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 {
			return fmt.Errorf("%q is no item number", arg)
		}
		items = append(items, id)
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
		return fmt.Errorf("reading the stopped commands: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	blocks, err := watchmanblock.LoadStops(ctx, tx, items, time.Now())
	if err != nil {
		return err
	}
	w := cmd.OutOrStdout()
	if ownerPressFlagJSON {
		return writeJSON(w, watchmanGuardShowJSON{Blocks: blocks})
	}
	for _, b := range blocks {
		fmt.Fprintf(w, "%d: %s\n", b.Item, strings.Join(b.Block.Lines, "\n  "))
	}
	return nil
}

// ownerConfirms is confirmWithOwner for verb.
func ownerConfirms(verb string) watchmanact.OwnerConfirms {
	return func(detail string) error { return confirmWithOwner(verb, detail) }
}

func runWatchmanGuardDeny(ctx context.Context, database *db.DB, id int64, note string) (ownerPress, error) {
	res, err := watchmanact.DenyGuardStop(ctx, database, ownerConfirms("turn down a stopped command"), id, note, ownerPressFlagSeen, time.Now)
	said := "Not allowed."
	if res.Moved {
		said = questionChanged
	}
	return ownerPress{settled: res.Settled, moved: res.Moved, notDone: res.Moved, to: res.Recipient, said: said}, err
}

func runWatchmanGuardRetry(ctx context.Context, database *db.DB, id int64, note string) (ownerPress, error) {
	if note != "" {
		return ownerPress{}, errors.New("nothing is typed to the agent, so --note has no reader")
	}
	return ownerPress{said: "The pull request was read."}, watchmanact.RetryGuardPR(ctx, database, watchmanGuardGH, id, time.Now())
}

// runWatchmanGuardPushCheck answers PushAllowed for the one push the owner
// allowed, whose pass it takes; anything else, a failure included, is an
// error, and the hook then refuses the push.
func runWatchmanGuardPushCheck(cmd *cobra.Command, _ []string) error {
	raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), watchmanGuardPushBytes+1))
	if err != nil {
		return fmt.Errorf("reading the push: %w", err)
	}
	if len(raw) > watchmanGuardPushBytes {
		return errors.New("the push is too large to check")
	}
	refs, old, err := watchmanact.ParsePushRefs(string(raw))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), watchmanGuardPushWait)
	defer cancel()
	watchmanact.MarkForced(ctx, watchmanact.GitRead, watchmanGuardPushFlagGitDir, refs, old)
	database, err := db.OpenExistingRW(watchmanGuardPushFlagDB, watchmanGuardPushBusy)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	answer := database.TakePushPass
	if watchmanGuardPushFlagLook {
		answer = database.HasPushPass
	}
	taken, err := answer(db.GuardPush{Remote: watchmanGuardPushFlagRemote, URLs: []string{watchmanact.PushAddress(watchmanGuardPushFlagURL)},
		GitDir: watchmanGuardPushFlagGitDir, Refs: refs}, time.Now())
	if err != nil {
		return err
	}
	if !taken {
		fmt.Fprintln(cmd.OutOrStdout(), watchmanact.PushRefused)
		return errors.New("the owner did not allow this push")
	}
	fmt.Fprintln(cmd.OutOrStdout(), watchmanact.PushAllowed)
	return nil
}
