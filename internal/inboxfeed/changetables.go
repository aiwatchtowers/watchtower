package inboxfeed

// ChangeTables are the tables the feed reads: a write to any of them may
// change it, so inbox.feed is re-read and inbox.watch streams a changed
// event (tower.Spec.ChangeTables).
var ChangeTables = []string{
	"automation_outputs", "automation_runs", "automations",
	"inbox_folders", "inbox_folder_state", "inbox_folder_routes",
	// The owner's Inbox rules (a folded row's label) and the setup.
	"inbox_rules", "inbox_setup",
	"inbox_items", "agent_actions", "reminders",
	"tracks", "track_events", "ideas",
	"briefings", "day_plans", "day_plan_items",
	"builtin_migrations",
	// db.OpenAnyInboxClause drops an open Jira item whose issue was deleted at
	// the source: a deletion changes the counts.
	"jira_issues",
	// A target button's task, a save_automation's workbench name, a
	// message's sender and channel.
	"targets", "projects", "users", "channels",
	// The owner (db.OwnerKnownTx): today's placeholder day card waits for one.
	"slack_accounts", "google_accounts", "jira_accounts", "linear_accounts", "email_accounts",
	// Watchman's journal card (db.WatchmanJournalSummaryTx).
	"watchman_items", "watchman_workbenches",
}
