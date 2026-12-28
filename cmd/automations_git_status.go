package cmd

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"watchtower/internal/automations"
	"watchtower/internal/automations/gitpush"
	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/workbenchgit"
)

func newAutomationsGitStatusCmd() *cobra.Command {
	c := newAutomationsSubcommand("git-status", "Show whether main has the recipes of In Git folders",
		cobra.NoArgs, runAutomationsGitStatus)
	c.Flags().BoolVar(&autoFlags.JSON, "json", false, "output as JSON")
	c.Flags().StringVar(&autoFlags.Compare, "compare", "", "show main's text of this recipe file beside this Mac's approved one")
	return c
}

// runAutomationsGitStatus only reads, and nothing from the network, so it is
// open to agents. Under On This Mac Only an agent does not get the texts that
// may hold raw content (hideComparison, hideCheckOutput).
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
		kept := rawHiddenFromAgent(cfg)
		c, err := gitpush.Compare(ctx, runner, path)
		if len(kept) > 0 && errors.Is(err, workbenchgit.ErrNotOnThisMac) {
			// err names a command that prints main's text.
			return fmt.Errorf("comparing with main: main's version of this recipe is %w", workbenchgit.ErrNotOnThisMac)
		}
		if err != nil {
			return fmt.Errorf("comparing with main: %w", err)
		}
		if len(kept) > 0 && hideComparison(database, path, &c, tools.KeptOnThisMac(kept...)) {
			noteRawHidden(cmd, 1, kept)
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
	if kept := rawHiddenFromAgent(cfg); len(kept) > 0 {
		noteRawHidden(cmd, hideCheckOutput(recipes), kept)
	}
	if autoFlags.JSON {
		return writeJSON(out, map[string]any{"recipes": recipes})
	}
	printRecipesGitStatus(out, recipes)
	return nil
}

// hideComparison puts notice in place of the recipe texts an agent must not
// read and reports whether it replaced any. Main's text always counts: it may
// come from another Mac, and nothing here tells the origin of its instruction.
// The approved one counts as in `automations show`, and also when the recipe
// is not in the app's list.
func hideComparison(database *db.DB, path string, c *gitpush.Comparison, notice string) bool {
	hid := false
	if c.MainText != nil {
		c.MainText, hid = &notice, true
	}
	if c.MineText == nil {
		return hid
	}
	a, err := database.GetAutomationByPath(path)
	if err != nil && !errors.Is(err, db.ErrAutomationNotFound) {
		log.Printf("on this Mac only: the approved text of %s counts as of unknown origin: %v", path, err)
	}
	unknown := err != nil || automations.InstructionOriginUnknown(database, a)
	if !unknown {
		approved := *a // the list may have a newer text than the queue
		approved.RecipeText = *c.MineText
		unknown = automations.InstructionOriginUnknown(database, &approved)
	}
	if unknown {
		c.MineText, hid = &notice, true
	}
	return hid
}

// hideCheckOutput takes what git and the repository's check printed out of the
// banners and returns how many had some. The check reads the whole repository,
// so what it quotes can be of any recipe. The app's own fixed advice, which comes
// in the same field, goes with it on purpose.
func hideCheckOutput(recipes []gitpush.RecipeStatus) int {
	n := 0
	for _, r := range recipes {
		if r.Banner != nil && hideText(&r.Banner.Tooltip) {
			r.Banner.Text = tools.HiddenText
			n++
		}
	}
	return n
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
