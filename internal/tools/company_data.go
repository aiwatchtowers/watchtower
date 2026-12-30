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
	"session_work":         "the git state and pull request of the owner's own session, no synced content",
	"session_file":         "a file of the folder of the owner's own session, no synced content",
	"session_replies":      "what the agent of the owner's own session wrote to him",
	"read_channel":         "posts of this workbench's own agents",
	"read_goal_channel":    "posts of this workbench's own agents",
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
	"get_automation":       "the owner's own recipe; one whose instruction is of unknown origin is hidden while a source is kept",
	"list_automation_runs": "run metadata only (trigger, status, times, tokens, error); no step results or outputs",
	"inbox_presses":        "counts per automation and the owner's own recipe names; no card text",
}

// processedReadTools are the CompanyData tools marked RawProcessed, each with
// the reason a cloud model may read it while its sources are kept on this Mac.
var processedReadTools = map[string]string{
	"get_agent_instructions":    "the owner's own agent files, no synced content",
	"get_agent_report":          "usage numbers of coding agents, no synced content",
	"get_agent_session":         "usage numbers of coding agents, no synced content",
	"list_agent_sessions":       "usage numbers of coding agents, no synced content",
	"get_llm_usage":             "spend per purpose, no synced content",
	"get_prompt":                "Watchtower's own prompts",
	"list_prompts":              "Watchtower's own prompts",
	"get_skill":                 "skill files",
	"list_skills":               "skill files",
	"list_coach_proposals":      "the coach's own proposals",
	"get_chat_history":          "the chat's own words; the turns of the local model are left out (leavesOutLocalTurns)",
	"list_chat_artifacts":       "written by a chat; what the local model wrote is left out (leavesOutLocalTurns)",
	"get_chat_artifact":         "written by a chat; what the local model wrote is left out (leavesOutLocalTurns)",
	"get_writing_style":         "an AI-made profile: processed data with its quotes (spec section 1)",
	"get_confluence_page":       "Confluence is not a source that can be kept",
	"list_calendar_events":      "the calendar is not a source that can be kept",
	"list_upcoming_events":      "the calendar is not a source that can be kept",
	"get_jira_issue":            "Jira is not a source that can be kept",
	"list_jira_issues":          "Jira is not a source that can be kept",
	"get_jira_status_history":   "Jira is not a source that can be kept",
	"get_jira_time_in_status":   "Jira is not a source that can be kept",
	"list_jira_sprints":         "Jira is not a source that can be kept",
	"list_jira_releases":        "Jira is not a source that can be kept",
	"get_linear_issue":          "Linear is not a source that can be kept",
	"list_linear_issues":        "Linear is not a source that can be kept",
	"get_linear_status_history": "Linear is not a source that can be kept",
	"list_linear_cycles":        "Linear is not a source that can be kept",
	"find_experts":              "names, counts, times and message refs; no message text",
	"get_today_briefing":        "written by Watchtower's AI",
	"list_day_plans":            "written by Watchtower's AI",
	"get_day_plan":              "written by Watchtower's AI",
	"list_digests":              "written by Watchtower's AI",
	"get_digest":                "written by Watchtower's AI",
	"list_people":               "written by Watchtower's AI, and message counts",
	"get_person":                "written by Watchtower's AI, and message counts",
	"memory_map":                "written by Watchtower's AI",
	"memory_open":               "written by Watchtower's AI",
	"memory_recall":             "written by Watchtower's AI",
	"list_ideas":                "title and essence, written by Watchtower's AI or the owner; quotes are in get_idea",
	"list_meeting_recaps":       "the meeting's title and times; the recap's source is in get_meeting_recap",
	"list_meeting_notes":        "the owner's own questions and notes",
	"list_reminders":            "a note the owner approved, and a message ref",
}

// UndecidedReadTools returns one problem per read tool in ts that is neither
// CompanyData nor in the unmarked list, or is both, and per CompanyData tool
// that does not say what it does with raw text, sorted — READ-01's guard,
// run over the tools package's list and over cmd's full registry.
func UndecidedReadTools(ts []*Tool) []string {
	var out []string
	for _, t := range ts {
		if t.Access != AccessRead {
			continue
		}
		if problem := rawMarkProblem(t); problem != "" {
			out = append(out, t.Name+" "+problem)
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

// rawMarkProblem says what is wrong with t's RawText mark, "" when nothing is.
// An unmarked read may go without one: unmarkedReadTools says why it returns
// no synced content.
func rawMarkProblem(t *Tool) string {
	_, reason := processedReadTools[t.Name]
	if reason != (t.CompanyData && t.RawText == RawProcessed) {
		return "must be CompanyData and RawProcessed exactly when processedReadTools has its reason"
	}
	switch t.RawText {
	case RawUndecided:
		if t.CompanyData {
			return "is undecided: set RawText (what it does with the raw text of a source kept on this Mac)"
		}
	case RawRefuse, RawFilter:
		if len(t.RawSources) == 0 {
			return "returns raw text but names no RawSources"
		}
		for _, s := range t.RawSources {
			if !slices.Contains(AllLocalSources(), s) {
				return fmt.Sprintf("names %q in RawSources, which cannot be kept on this Mac", s)
			}
		}
	case RawProcessed: // its reason is checked above
	}
	return ""
}
