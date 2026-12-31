package cmd

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

var (
	watchmanAcceptFlagRepos []string
	watchmanAcceptFlagUndo  bool
	watchmanAcceptFlagJSON  bool
)

func init() {
	accept := &cobra.Command{
		Use:   "accept-unprotected",
		Short: "Stop warning that a repository's main branch is not protected on GitHub",
		Long: "Accepts, for each --repo, that nothing on GitHub stops an agent's `gh pr merge` into its default branch:\n" +
			"a hand-over to Watchman then neither checks the branch's protection nor warns about it. Watchman's own guard on\n" +
			"the Mac stays as it is. --undo brings the check and the warning back.",
		Args: cobra.NoArgs,
		RunE: runWatchmanAcceptUnprotected,
	}
	accept.Flags().StringArrayVar(&watchmanAcceptFlagRepos, "repo", nil, "a workbench folder's path, as the warning's protection_repos lists it (repeatable)")
	accept.Flags().BoolVar(&watchmanAcceptFlagUndo, "undo", false, "check and warn again")
	accept.Flags().BoolVar(&watchmanAcceptFlagJSON, "json", false, "print JSON")
	_ = accept.MarkFlagRequired("repo")
	watchmanCmd.AddCommand(accept)
}

// watchmanAcceptJSON is `watchman accept-unprotected --json`.
type watchmanAcceptJSON struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

func runWatchmanAcceptUnprotected(cmd *cobra.Command, _ []string) error {
	err := watchmanAcceptUnprotected(cmd)
	if watchmanAcceptFlagJSON {
		out := watchmanAcceptJSON{OK: err == nil}
		if err != nil {
			out.Error = logredact.Full(err)
		}
		if werr := writeJSON(cmd.OutOrStdout(), out); werr != nil && err == nil {
			err = werr
		}
		return err
	}
	if err != nil {
		return err
	}
	text := "Accepted: Watchman no longer warns that %s has no protected main branch.\n"
	if watchmanAcceptFlagUndo {
		text = "Watchman checks the main branch of %s again at each hand-over.\n"
	}
	for _, repo := range watchmanAcceptFlagRepos {
		fmt.Fprintf(cmd.OutOrStdout(), text, repo)
	}
	return nil
}

// watchmanAcceptUnprotected is an owner verb (AGENT-07): an agent must not
// silence the warning about what it can merge.
func watchmanAcceptUnprotected(cmd *cobra.Command) error {
	if err := refuseUnderAgent("accept an unprotected main branch"); err != nil {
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
	err = database.SetProtectionAccepted(cmd.Context(), watchmanAcceptFlagRepos, !watchmanAcceptFlagUndo, time.Now())
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return fmt.Errorf("not a workbench folder: %w", err)
	}
	return err
}
