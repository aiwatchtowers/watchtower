package cmd

import (
	"context"
	"errors"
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
		"with --keep mine: the main_blob that git-status --compare showed (empty when main has no file)")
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
	mainBlob := autoFlags.MainBlob
	withBlob := cmd.Flags().Changed("main-blob")
	if autoFlags.Keep == "mine" {
		if !withBlob {
			return nil, errors.New("--keep mine needs --main-blob, the version of main it replaces")
		}
		return func(ctx context.Context, r *gitpush.Runner, path string) error {
			return r.KeepMine(ctx, path, mainBlob)
		}, nil
	}
	if withBlob {
		return nil, errors.New("--main-blob goes with --keep mine only")
	}
	if autoFlags.Restore {
		return func(ctx context.Context, r *gitpush.Runner, path string) error { return r.Restore(ctx, path) }, nil
	}
	if autoFlags.Keep == "main" {
		return func(ctx context.Context, r *gitpush.Runner, path string) error { return r.TakeMain(ctx, path) }, nil
	}
	return nil, fmt.Errorf("--keep is mine or main, not %q", autoFlags.Keep)
}
