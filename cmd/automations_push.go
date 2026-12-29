package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/gitpush"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

func newAutomationsPushCmd() *cobra.Command {
	c := newAutomationsSubcommand("push", "Send the approved recipes of In Git folders to main (owner only)",
		cobra.NoArgs, runAutomationsPush)
	c.Flags().BoolVar(&autoFlags.JSON, "json", false, "output as JSON")
	c.Flags().BoolVar(&autoFlags.RetryNow, "retry-now", false,
		"try the waiting recipes and the refused folders now, not at their next retry time")
	c.Flags().StringVar(&autoFlags.Path, "path", "", "try only this recipe file, now")
	c.Flags().StringVar(&autoFlags.Notified, "notified", "",
		"push nothing: record that the owner was told about this recipe file (with --generation)")
	c.Flags().Int64Var(&autoFlags.Generation, "generation", 0, "the save the notice was about, as push reported it")
	c.MarkFlagsMutuallyExclusive("retry-now", "path", "notified")
	c.MarkFlagsRequiredTogether("notified", "generation")
	return c
}

// runAutomationsPush sends the queue (spec 2026-12-27 §3). It pushes to the
// owner's repositories with the owner's credentials, so it is the owner's
// gesture (AGENT-07).
func runAutomationsPush(cmd *cobra.Command, _ []string) error {
	if err := requireOwner("push recipes to main"); err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	if cmd.Flags().Changed("notified") {
		return markPushNotified(database, autoFlags.Notified, autoFlags.Generation)
	}
	req := gitpush.Request{RetryNow: autoFlags.RetryNow}
	if cmd.Flags().Changed("path") {
		if req.Path, err = filepath.Abs(autoFlags.Path); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(cmdContext(cmd), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := newPushRunner(cfg, database).Run(ctx, req)
	if err != nil {
		return fmt.Errorf("pushing recipes: %w", err)
	}
	if autoFlags.JSON {
		return writeJSON(cmd.OutOrStdout(), rep)
	}
	printPushReport(cmd.OutOrStdout(), rep)
	return nil
}

func newPushRunner(cfg *config.Config, database *db.DB) *gitpush.Runner {
	return &gitpush.Runner{DB: database, WorkspaceDir: cfg.WorkspaceDir(), Clock: automations.RealClock{},
		Step: workbenchgit.StepFolder}
}

// markPushNotified records the notice about path's save number generation. A
// newer save has its own state to tell, and a row that is gone has none.
func markPushNotified(database *db.DB, path string, generation int64) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	p, err := database.GetAutomationPush(path)
	if errors.Is(err, db.ErrAutomationPushNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	p.Generation = generation
	return database.MarkAutomationPushNotified(*p, time.Now())
}

func printPushReport(w io.Writer, rep gitpush.Report) {
	switch {
	case rep.Busy:
		fmt.Fprintln(w, "Another push is running.")
	case len(rep.Results) == 0:
		fmt.Fprintln(w, "Nothing to push.")
	}
	for _, r := range rep.Results {
		fmt.Fprintf(w, "%s: %s\n", r.Path, r.State)
		if r.Detail != "" {
			fmt.Fprintf(w, "  %s\n", r.Detail)
		}
	}
}
