package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inboxsetup"
	"watchtower/internal/prompts"
)

// `inbox setup draft` is Set Up Inbox (quiet start spec §1.5): one cheap-tier
// model call turns the owner's words into rules to check. It writes nothing;
// the app saves with inbox.setup.save after Looks Right.

// errInboxSetupDraftTimeout is what screen 9 shows after
// inboxSetupDraftTimeout. A local model's call is not bound by it: it drops the
// caller's deadline and has its own limits (internal/localonly), so in a
// terminal it may take minutes; in the app the 100 s watchdog ends it with the
// same line. A variable for the timeout test only.
var (
	errInboxSetupDraftTimeout = errors.New("No answer from the AI in 90 seconds") //nolint:staticcheck // the line the screen shows
	inboxSetupDraftTimeout    = 90 * time.Second
)

// inboxSetupGeneratorFactory builds the draft's generator; the words go to the
// provider on stdin, never argv (CHAT-04).
var inboxSetupGeneratorFactory = func(cfg *config.Config) digest.Generator { return cliGenerator(cfg) }

var inboxSetupDraftFlagJSON bool

func init() {
	setup := &cobra.Command{
		Use:   "setup",
		Short: "Set the Inbox up from the owner's words",
	}
	draft := &cobra.Command{
		Use:   "draft",
		Short: "Draft Inbox rules from the owner's words",
		Long: "Reads {\"words\": \"...\", \"important\": [{\"kind\": \"person\", \"id\": \"...\"}]} from standard input and asks the " +
			"model once for rules. Prints {rules, wishes}: wishes are lines saying what did not become a rule and why. " +
			"Writes nothing. Refused under an AI agent.",
		Args: cobra.NoArgs,
		RunE: runInboxSetupDraft,
	}
	draft.Flags().BoolVar(&inboxSetupDraftFlagJSON, "json", false, "print JSON")
	setup.AddCommand(draft)
	inboxCmd.AddCommand(setup)
}

func runInboxSetupDraft(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("draft the Inbox setup"); err != nil {
		return err
	}
	var in inboxsetup.DraftInput
	if err := json.NewDecoder(cmd.InOrStdin()).Decode(&in); err != nil {
		return fmt.Errorf("reading the words from standard input: %w", err)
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
	stopped, stop := notifyShutdownContext(cmd.Context(), silentShutdownLogf)
	defer stop()
	ctx, cancel := context.WithTimeout(stopped, inboxSetupDraftTimeout)
	defer cancel()
	draft, err := inboxsetup.MakeDraft(ctx, database, inboxSetupGeneratorFactory(cfg), prompts.New(database, nil), in, time.Now())
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errInboxSetupDraftTimeout
		}
		return err
	}
	if inboxSetupDraftFlagJSON {
		return writeJSON(cmd.OutOrStdout(), draft)
	}
	w := cmd.OutOrStdout()
	for _, r := range draft.Rules {
		fmt.Fprintf(w, "%-4s  %s\n", r.Action, r.Label)
	}
	for _, line := range draft.Wishes {
		fmt.Fprintf(w, "  -   %s\n", line)
	}
	return nil
}
