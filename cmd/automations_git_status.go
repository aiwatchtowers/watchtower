package cmd

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"watchtower/internal/automations/gitpush"
)

func newAutomationsGitStatusCmd() *cobra.Command {
	c := newAutomationsSubcommand("git-status", "Show whether main has the recipes of In Git folders",
		cobra.NoArgs, runAutomationsGitStatus)
	c.Flags().BoolVar(&autoFlags.JSON, "json", false, "output as JSON")
	c.Flags().StringVar(&autoFlags.Compare, "compare", "", "show main's text of this recipe file beside this Mac's approved one")
	return c
}

// runAutomationsGitStatus only reads, and nothing from the network, so it is
// open to agents.
func runAutomationsGitStatus(cmd *cobra.Command, _ []string) error {
	cfg, database, err := openAutomationsCmd()
	if err != nil {
		return err
	}
	defer database.Close()
	ctx, stop := signal.NotifyContext(cmdContext(cmd), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runner := newPushRunner(cfg, database)
	out := cmd.OutOrStdout()
	if cmd.Flags().Changed("compare") {
		path, err := filepath.Abs(autoFlags.Compare)
		if err != nil {
			return err
		}
		c, err := gitpush.Compare(ctx, runner, path)
		if err != nil {
			return fmt.Errorf("comparing with main: %w", err)
		}
		if autoFlags.JSON {
			return writeJSON(out, c)
		}
		printComparison(out, c)
		return nil
	}
	recipes, err := gitpush.Status(ctx, runner)
	if err != nil {
		return fmt.Errorf("reading the recipes' git status: %w", err)
	}
	if autoFlags.JSON {
		return writeJSON(out, map[string]any{"recipes": recipes})
	}
	printRecipesGitStatus(out, recipes)
	return nil
}

func printRecipesGitStatus(w io.Writer, recipes []gitpush.RecipeStatus) {
	if len(recipes) == 0 {
		fmt.Fprintln(w, "No recipes in In Git folders.")
		return
	}
	for _, r := range recipes {
		fmt.Fprintf(w, "%s: %s\n", r.Path, r.Line)
		if r.Banner != nil {
			fmt.Fprintf(w, "  %s\n  %s\n", r.Banner.Title, r.Banner.Text)
		}
	}
}

func printComparison(w io.Writer, c gitpush.Comparison) {
	show := func(title string, text *string) {
		if text == nil {
			fmt.Fprintf(w, "%s: no file\n", title)
			return
		}
		fmt.Fprintf(w, "%s:\n%s\n", title, *text)
	}
	show("On main", c.MainText)
	show("On this Mac", c.MineText)
	fmt.Fprintf(w, "main blob: %s\ngeneration: %d\n", c.MainBlob, c.Generation)
}
