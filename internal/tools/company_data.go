package tools

import (
	"fmt"
	"slices"
)

// unmarkedReadTools are the read tools that are NOT company data, each with
// the reason. Every other read tool sets Tool.CompanyData and counts against
// the read budget (READ-01). A new read tool must land in one of the two;
// UndecidedReadTools is the guard.
var unmarkedReadTools = map[string]string{
	"browser_request":      "the owner's yes or no to the agent browser, no synced content",
	"workbench_info":       "the owner's own board",
	"workbench_board":      "the owner's own board",
	"list_workbenches":     "the owner's own workbenches: names and folders",
	"list_targets":         "the owner's own board",
	"get_target":           "the owner's own board",
	"list_comments":        "the owner's own board",
	"get_ask":              "the owner's own asks",
	"list_asks":            "the owner's own asks",
	"list_sessions":        "the owner's own sessions: titles, folders, states, targets and summaries",
	"read_channel":         "posts of this workbench's own agents",
	"get_review":           "the owner's own code review",
	"get_spec_review":      "the owner's own review loop",
	"load_skill":           "a skill file",
	"workbench_skills":     "skill files of the workbench folder",
	"list_jira_projects":   "project names only, no issue content",
	"list_linear_teams":    "team names only, no issue content",
	"list_slack_channels":  "channel names only, no message content",
	"list_inbox_folders":   "folder titles and the owner's routes",
	"get_track_counts":     "counts only, no track content",
	"draft_automation":     "the owner's own recipe draft",
	"list_automations":     "the owner's own recipes",
	"get_automation":       "the owner's own recipe",
	"list_automation_runs": "run metadata only (trigger, status, times, tokens, error); no step results or outputs",
	"inbox_presses":        "counts per automation and the owner's own recipe names; no card text",
}

// UndecidedReadTools returns one problem per read tool in ts that is neither
// CompanyData nor in the unmarked list, or is both, sorted — READ-01's guard,
// run over the tools package's list and over cmd's full registry.
func UndecidedReadTools(ts []*Tool) []string {
	var out []string
	for _, t := range ts {
		if t.Access != AccessRead {
			continue
		}
		_, unmarked := unmarkedReadTools[t.Name]
		switch {
		case t.CompanyData && unmarked:
			out = append(out, fmt.Sprintf("%s is CompanyData and in unmarkedReadTools; pick one", t.Name))
		case !t.CompanyData && !unmarked:
			out = append(out, fmt.Sprintf("%s is undecided: set CompanyData or list it in unmarkedReadTools with a reason", t.Name))
		}
	}
	slices.Sort(out)
	return out
}
