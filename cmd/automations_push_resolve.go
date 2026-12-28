package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"watchtower/internal/automations/gitpush"
)

func newAutomationsPushResolveCmd() *cobra.Command {
	c := newAutomationsSubcommand("push-resolve <path>",
		"Settle a recipe that main refused or changed: keep one version, or restore a deleted recipe (owner only)",
		cobra.ExactArgs(1), runAutomationsPushResolve)
	c.Flags().StringVar(&autoFlags.Keep, "keep", "", "mine: push this Mac's text over main's; main: take main's text")
	c.Flags().StringVar(&autoFlags.MainBlob, "main-blob", "",
		"with --keep: the main_blob that git-status --compare showed (empty when main has no file)")
	c.Flags().Int64Var(&autoFlags.Generation, "generation", 0, "with --keep: the generation that git-status --compare showed")
	c.Flags().BoolVar(&autoFlags.Restore, "restore", false, "bring a deleted recipe back, turned off (needs the network)")
	c.MarkFlagsMutuallyExclusive("keep", "restore")
	c.MarkFlagsOneRequired("keep", "restore")
	return c
}

// runAutomationsPushResolve applies the owner's choice (spec 2026-12-27 §6).
// It decides what is sent to main, so it is the owner's gesture (AGENT-07).
func runAutomationsPushResolve(cmd *cobra.Command, args []string) error {
	choose, err := pushChoice(cmd)
	if err != nil {
		return err
	}
	if err := requireOwner("settle a recipe with main"); err != nil {
		return err
	}
	path, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	ctx, stop := signal.NotifyContext(cmdContext(cmd), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := choose(ctx, newPushRunner(cfg, database), path); err != nil {
		return fmt.Errorf("settling the recipe: %w", err)
	}
	return nil
}

// pushChoice is the choice the flags name.
func pushChoice(cmd *cobra.Command) (func(context.Context, *gitpush.Runner, string) error, error) {
	if autoFlags.Restore {
		for _, name := range []string{"main-blob", "generation"} {
			if cmd.Flags().Changed(name) {
				return nil, fmt.Errorf("--%s goes with --keep only", name)
			}
		}
		return func(ctx context.Context, r *gitpush.Runner, path string) error { return r.Restore(ctx, path) }, nil
	}
	keep, ok := map[string]func(*gitpush.Runner, context.Context, string, gitpush.Shown) error{
		"mine": (*gitpush.Runner).KeepMine, "main": (*gitpush.Runner).TakeMain,
	}[autoFlags.Keep]
	if !ok {
		return nil, fmt.Errorf("--keep is mine or main, not %q", autoFlags.Keep)
	}
	for _, name := range []string{"main-blob", "generation"} {
		if !cmd.Flags().Changed(name) { // an empty blob is an answer too
			return nil, fmt.Errorf("--keep %s needs --%s, as git-status --compare showed it", autoFlags.Keep, name)
		}
	}
	shown := gitpush.Shown{MainBlob: autoFlags.MainBlob, Generation: autoFlags.Generation}
	return func(ctx context.Context, r *gitpush.Runner, path string) error { return keep(r, ctx, path, shown) }, nil
}
