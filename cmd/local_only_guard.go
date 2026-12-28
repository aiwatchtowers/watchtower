package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/kb"
	"watchtower/internal/tools"
)

// The raw text of a source ticked in Settings → AI → On This Mac Only
// (ai.local_only) is kept from cloud models. The owner's choice to send it while
// the local model is missing covers Watchtower's own calls, never what an agent
// reads. An AI agent that runs
// `watchtower` hands what a command prints to its own cloud model, so under an
// agent's marker (aiconsent.UnderAgent) the commands that print synced text
// refuse it or leave it out. The owner's terminal and the Desktop, which
// strips the markers, see everything.
//
// Limit: the marker is a barrier against an agent acting normally. An agent
// that sets out to get around it (clears its environment, names another
// --config, opens the database itself) runs with the owner's rights and is not
// stopped here.
//
// Every command's decision is in cmd/local_only_guard_test.go; a new command
// fails that test until it has one.

// rawHiddenFromAgent returns those of sources (none given means every source)
// whose raw text this process must not print: the ticked ones under an AI
// agent, none in the owner's own terminal. cfg is the config the command has
// loaded, nil when it has none at hand; the setting itself is read anew, by
// the rule of localOnlySettings.
func rawHiddenFromAgent(cfg *config.Config, sources ...string) []string {
	if !aiconsent.UnderAgent() {
		return nil
	}
	if cfg != nil {
		noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	}
	var hidden []string
	for _, s := range keptRawSources() {
		if len(sources) == 0 || slices.Contains(sources, s) {
			hidden = append(hidden, s)
		}
	}
	return hidden
}

// refuseRawForAgent refuses a command that prints raw text of sources (none
// given means it may print any) while an AI agent runs it and one is ticked.
func refuseRawForAgent(cfg *config.Config, sources ...string) error {
	return rawRefusal(rawHiddenFromAgent(cfg, sources...))
}

// openInboxForReader is openDBFromConfig for the commands that read the text of
// Inbox items: messages and mail.
func openInboxForReader() (*db.DB, error) {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	if err := refuseRawForAgent(cfg, config.LocalOnlySlack, config.LocalOnlyEmail); err != nil {
		return nil, err
	}
	return openDBFromConfig()
}

// rawRefusal is the refusal naming the hidden sources, nil when there is none.
func rawRefusal(hidden []string) error {
	if len(hidden) == 0 {
		return nil
	}
	return errors.New(tools.KeptOnThisMac(hidden...))
}

// noteRawHidden says on stderr, so that --json output stays valid, how many
// entries lost raw text and why. Nothing for n = 0.
func noteRawHidden(cmd *cobra.Command, n int, hidden []string) {
	if n > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "%d hidden: %s\n", n, tools.KeptOnThisMac(hidden...))
	}
}

// runErrorText is the error of an automation's run as this process may print it:
// the script words it, so it can quote what the run read.
func runErrorText(text string) string {
	if hidden := rawHiddenFromAgent(nil); len(hidden) > 0 && hideText(&text) {
		return text + ": " + tools.KeptOnThisMac(hidden...)
	}
	return text
}

// hideText replaces each non-empty field with tools.HiddenText and reports
// whether it replaced any.
func hideText(fields ...*string) bool {
	hid := false
	for _, f := range fields {
		if *f != "" {
			*f, hid = tools.HiddenText, true
		}
	}
	return hid
}

// hideJSON is hideText for fields that hold JSON.
func hideJSON(fields ...*string) bool {
	hid := false
	for _, f := range fields {
		if *f != "" {
			*f, hid = `"`+tools.HiddenText+`"`, true
		}
	}
	return hid
}

// hideRunText drops from automation runs what a script may have copied from a
// message: its error, its summary and its start-form values.
func hideRunText(runs []db.AutomationRun) int {
	n := 0
	for i := range runs {
		r := &runs[i]
		hid := hideText(&r.Error, &r.Summary)
		if r.InputJSON != nil {
			input := *r.InputJSON // the caller's string stays as it is
			hid = hideJSON(&input) || hid
			r.InputJSON = &input
		}
		if hid {
			n++
		}
	}
	return n
}

// hideStepText drops from run steps what the script read or passed on. A step's
// name and permission can be the script's words too, so they stay only when a
// tool of reg or a primitive has them.
func hideStepText(steps []db.AutomationRunStep, reg automations.ToolRegistry) int {
	n := 0
	for i := range steps {
		s := &steps[i]
		hid := hideJSON(&s.ArgsJSON)
		if !automations.KnownStepName(s.Name, reg) {
			hid = hideText(&s.Name) || hid
		}
		if !automations.KnownStepPermission(s.Permission, reg) {
			hid = hideText(&s.Permission) || hid
		}
		if hideText(&s.ResultSummary, &s.Error) || hid {
			n++
		}
	}
	return n
}

// actionForReader is row as the caller may see it, with the note on stderr
// when its text is left out.
func actionForReader(cmd *cobra.Command, row db.AgentAction) db.AgentAction {
	rows := []db.AgentAction{row}
	actionsForReader(cmd, rows)
	return rows[0]
}

// actionsForReader is actionForReader for a list, changed in place.
func actionsForReader(cmd *cobra.Command, rows []db.AgentAction) {
	hidden := rawHiddenFromAgent(nil)
	if len(hidden) == 0 {
		return
	}
	n := 0
	for i := range rows {
		if tools.HideActionText(&rows[i]) {
			n++
		}
	}
	noteRawHidden(cmd, n, hidden)
}

// searchKBForReader is kb.Search without the documents of the hidden sources,
// and how many matches that left out (at most the request's limit per search).
// A request for hidden sources only is refused.
func searchKBForReader(ctx context.Context, database *db.DB, req kb.Request, hidden []string) (kb.Result, int, error) {
	if kb.OnlyHiddenSources(req.Sources, hidden) {
		return kb.Result{}, 0, rawRefusal(kb.HiddenIn(req.Sources, hidden))
	}
	req.Hidden = hidden
	res, err := kb.Search(ctx, database, req)
	if err != nil || len(hidden) == 0 {
		return res, 0, err
	}
	left, err := countHiddenMatches(ctx, database, req)
	return res, left, err
}

// countHiddenMatches counts the matches req.Hidden leaves out. It searches only
// the sources that can hold a hidden document, so that matches from the others
// do not use up the limit.
func countHiddenMatches(ctx context.Context, database *db.DB, req kb.Request) (int, error) {
	asked := req.Sources
	if len(asked) == 0 {
		asked = kb.SourceNames()
	}
	req.Sources = nil
	for _, s := range asked {
		if len(kb.HiddenIn([]string{s}, req.Hidden)) > 0 {
			req.Sources = append(req.Sources, s)
		}
	}
	if len(req.Sources) == 0 {
		return 0, nil
	}
	shown, err := kb.Search(ctx, database, req)
	if err != nil {
		return 0, err
	}
	req.Hidden = nil
	all, err := kb.Search(ctx, database, req)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range all.Hits {
		if !slices.ContainsFunc(shown.Hits, func(s kb.Hit) bool { return s.Ref == h.Ref }) {
			n++
		}
	}
	return n, nil
}
