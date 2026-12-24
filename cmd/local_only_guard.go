package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/catchup"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/kb"
	"watchtower/internal/tools"
)

// The raw text of a source ticked in Settings → AI → On This Mac Only
// (ai.local_only) goes only to a local model. An AI agent that runs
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

// localOnlySources are the sources that can be ticked, in display order, with
// the names the settings screen gives them.
var localOnlySources = []struct{ id, name string }{
	{config.LocalOnlySlack, "Slack"},
	{config.LocalOnlyEmail, "Email"},
	{config.LocalOnlyMeetings, "Meetings"},
}

// rawHiddenText stands in for raw text left out of a row that is still shown.
const rawHiddenText = "hidden"

// rawHiddenFromAgent returns those of sources (none given means every source)
// whose raw text this process must not print: the ticked ones under an AI
// agent, none in the owner's own terminal.
func rawHiddenFromAgent(cfg *config.Config, sources ...string) []string {
	if !aiconsent.UnderAgent() {
		return nil
	}
	var hidden []string
	for _, s := range localOnlySources {
		if (len(sources) == 0 || slices.Contains(sources, s.id)) && cfg.AI.LocalOnly.Covers(s.id) {
			hidden = append(hidden, s.id)
		}
	}
	return hidden
}

// loadRawHiddenFromAgent is rawHiddenFromAgent for a command with no config at
// hand. Under an agent a config that cannot be read is an error, never "nothing
// is ticked".
func loadRawHiddenFromAgent(sources ...string) ([]string, error) {
	if !aiconsent.UnderAgent() {
		return nil, nil
	}
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	return rawHiddenFromAgent(cfg, sources...), nil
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
	return errors.New(rawKeptNotice(hidden))
}

// rawKeptNotice says why the raw text of the hidden sources is not shown.
func rawKeptNotice(hidden []string) string {
	var names []string
	for _, s := range localOnlySources {
		if slices.Contains(hidden, s.id) {
			names = append(names, s.name)
		}
	}
	if len(names) == 1 {
		return names[0] + " is kept on this Mac, so its raw content isn't available here. Summaries are."
	}
	last := len(names) - 1
	return strings.Join(names[:last], ", ") + " and " + names[last] +
		" are kept on this Mac, so their raw content isn't available here. Summaries are."
}

// noteRawHidden says on stderr, so that --json output stays valid, how many
// entries lost raw text and why. Nothing for n = 0.
func noteRawHidden(cmd *cobra.Command, n int, hidden []string) {
	if n > 0 {
		fmt.Fprintf(cmd.ErrOrStderr(), "%d hidden: %s\n", n, rawKeptNotice(hidden))
	}
}

// hideText replaces each non-empty field with rawHiddenText and reports
// whether it replaced any.
func hideText(fields ...*string) bool {
	hid := false
	for _, f := range fields {
		if *f != "" {
			*f, hid = rawHiddenText, true
		}
	}
	return hid
}

// hideJSON is hideText for fields that hold JSON.
func hideJSON(fields ...*string) bool {
	hid := false
	for _, f := range fields {
		if *f != "" {
			*f, hid = `"`+rawHiddenText+`"`, true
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

// hideStepText drops from run steps what the script read or passed on.
func hideStepText(steps []db.AutomationRunStep) int {
	n := 0
	for i := range steps {
		s := &steps[i]
		args := hideJSON(&s.ArgsJSON)
		if hideText(&s.ResultSummary, &s.Error) || args {
			n++
		}
	}
	return n
}

// hideActionText drops the text of proposed actions: a connector call's stored
// result is the messages it read, and an automation's or an Inbox card's
// arguments can quote one. The proposals of agent sessions stay readable: the
// agent wrote them itself.
func hideActionText(rows []db.AgentAction) int {
	n := 0
	for i := range rows {
		a := &rows[i]
		if a.Surface == tools.WorkbenchSurface || a.Surface == tools.TargetsSurface {
			continue
		}
		body := hideJSON(&a.ArgsJSON, &a.ResultJSON)
		if hideText(&a.Reason, &a.Error) || body {
			n++
		}
	}
	return n
}

// actionForReader is row as the caller may see it, with the note on stderr
// when its text is left out.
func actionForReader(cmd *cobra.Command, row db.AgentAction) (db.AgentAction, error) {
	rows := []db.AgentAction{row}
	if err := actionsForReader(cmd, rows); err != nil {
		return db.AgentAction{}, err
	}
	return rows[0], nil
}

// actionsForReader is actionForReader for a list, changed in place.
func actionsForReader(cmd *cobra.Command, rows []db.AgentAction) error {
	hidden, err := loadRawHiddenFromAgent()
	if err != nil {
		return err
	}
	if len(hidden) > 0 {
		noteRawHidden(cmd, hideActionText(rows), hidden)
	}
	return nil
}

// recapHiddenFromAgent returns the sources hidden in a Catch-Up recap: its text
// is the AI's, but the label of an inbox ref is that item's snippet.
func recapHiddenFromAgent() ([]string, error) {
	return loadRawHiddenFromAgent(config.LocalOnlySlack, config.LocalOnlyEmail)
}

// hideRecapSnippets drops the inbox refs' labels from a recap body.
func hideRecapSnippets(body *catchup.Body) int {
	n := 0
	hide := func(refs []db.CatchupRef) {
		for i := range refs {
			if refs[i].Area == "inbox" && hideText(&refs[i].Label) {
				n++
			}
		}
	}
	for _, t := range body.Topics {
		hide(t.Refs)
	}
	for _, d := range body.Decisions {
		hide(d.Refs)
	}
	for _, m := range body.Meetings {
		hide(m.Refs)
	}
	for _, e := range body.NeedsYou {
		hide(e.Refs)
	}
	return n
}

// recapForReader decodes r's body as the caller may see it.
func recapForReader(cmd *cobra.Command, r *db.CatchupRecap) (catchup.Body, error) {
	hidden, err := recapHiddenFromAgent()
	if err != nil {
		return catchup.Body{}, err
	}
	body, err := decodeRecapBody(r)
	if err != nil {
		return catchup.Body{}, err
	}
	if len(hidden) > 0 {
		noteRawHidden(cmd, hideRecapSnippets(&body), hidden)
	}
	return body, nil
}

// recapsForReader is recapForReader for a list that prints the stored bodies,
// changed in place.
func recapsForReader(cmd *cobra.Command, recaps []db.CatchupRecap) error {
	hidden, err := recapHiddenFromAgent()
	if err != nil || len(hidden) == 0 {
		return err
	}
	total := 0
	for i := range recaps {
		body, err := decodeRecapBody(&recaps[i])
		if err != nil {
			return err
		}
		n := hideRecapSnippets(&body)
		if n == 0 {
			continue
		}
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding catchup recap %d body: %w", recaps[i].ID, err)
		}
		recaps[i].BodyJSON = string(data)
		total += n
	}
	noteRawHidden(cmd, total, hidden)
	return nil
}

// kbRawSources are the knowledge sources whose documents are raw text.
var kbRawSources = map[string][]string{
	config.LocalOnlySlack:    {"slack"},
	config.LocalOnlyEmail:    {"gmail", "imap"},
	config.LocalOnlyMeetings: {"transcript"},
}

// searchKBForReader is kb.Search without the documents of the hidden sources,
// and how many matches that left out (at most the request's limit per search).
// A request for hidden sources only is refused.
func searchKBForReader(ctx context.Context, database *db.DB, req kb.Request, hidden []string) (kb.Result, int, error) {
	if len(hidden) == 0 {
		res, err := kb.Search(ctx, database, req)
		return res, 0, err
	}
	var rawSources []string
	for _, s := range hidden {
		rawSources = append(rawSources, kbRawSources[s]...)
	}
	asked := req.Sources
	if len(asked) == 0 {
		asked = kb.SourceNames()
	}
	var open, closed []string
	for _, s := range asked {
		if slices.Contains(rawSources, s) {
			closed = append(closed, s)
		} else {
			open = append(open, s)
		}
	}
	if len(open) == 0 {
		return kb.Result{}, 0, rawRefusal(hidden)
	}
	req.Sources = open
	res, err := kb.Search(ctx, database, req)
	if err != nil {
		return kb.Result{}, 0, err
	}
	left := 0
	if len(closed) > 0 {
		req.Sources = closed
		raw, err := kb.Search(ctx, database, req)
		if err != nil {
			return kb.Result{}, 0, err
		}
		left = len(raw.Hits)
	}
	hits := make([]kb.Hit, 0, len(res.Hits))
	for _, h := range res.Hits {
		quotes, err := quotesHiddenSource(database, h, hidden)
		if err != nil {
			return kb.Result{}, 0, err
		}
		if quotes {
			left++
			continue
		}
		hits = append(hits, h)
	}
	res.Hits = hits
	return res, left, nil
}

// quotesHiddenSource reports whether h is an idea's document that carries a
// quote from a hidden source, or from a chat, whose own source is unknown.
func quotesHiddenSource(database *db.DB, h kb.Hit, hidden []string) (bool, error) {
	if h.Source != "idea" {
		return false, nil
	}
	id, err := strconv.ParseInt(h.Anchor["idea_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("idea document %s has no idea id: %w", h.Ref, err)
	}
	mentions, err := database.ListAgentVisibleIdeaMentions(id)
	if err != nil {
		return false, fmt.Errorf("reading idea %d's quotes: %w", id, err)
	}
	for _, m := range mentions {
		if strings.TrimSpace(m.Quote) == "" {
			continue
		}
		source := ""
		switch m.Source {
		case "chat":
			return true, nil
		case "slack":
			source = config.LocalOnlySlack
		case "gmail", "imap":
			source = config.LocalOnlyEmail
		case "meeting":
			source = config.LocalOnlyMeetings
		}
		if slices.Contains(hidden, source) {
			return true, nil
		}
	}
	return false, nil
}
