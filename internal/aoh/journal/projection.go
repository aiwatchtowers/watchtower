package journal

// Projection is the part of a per-host row that travels: its sync
// watermarks, matched on the receiving host by KeyColumns (spec §6.3
// "Cursors"). The account row itself, with its grants, stays local (§5.1).
type Projection struct {
	Table string
	// KeyColumns (comma-separated) identify the row on both hosts by
	// values that do not depend on the host; "" for the singleton
	// workspace row.
	KeyColumns string
	// Namespaced key columns carry the local "<account id>:" prefix of a
	// Slack id (slack.Namespace); the key compares them without it.
	Namespaced []string
	Columns    []string
}

// Projections lists every shipped watermark of the account tables and the
// workspace row.
var Projections = []Projection{
	{
		Table: "slack_accounts", KeyColumns: "team_id,current_user_id", Namespaced: []string{"current_user_id"},
		Columns: []string{
			"search_last_date", "deletion_sweep_day", "roster_synced_at",
			// REACT-03: the reaction seeds ran once; the other host must not
			// replay old reactions as fresh commands.
			"reaction_commands_seeded_at", "reaction_events_seeded_at",
			// first write wins (SetSlackFirstCycleAtOnce): the earlier stamp stays.
			"first_cycle_at",
			// the one-time prune deletes journalled people_cards; done once is done for both hosts.
			"people_prune_done_at",
		},
	},
	{Table: "google_accounts", KeyColumns: "email", Columns: []string{"gmail_last_internal_date", "deletions_checked_at", "ideas_email_floor"}},
	// port as stored: internal/imap dials host:port with no default, so the
	// stored value is the effective one (two accounts may differ only by it).
	{Table: "email_accounts", KeyColumns: "provider,host,port,email_address,folder", Columns: []string{"last_uid", "uidvalidity", "ideas_email_floor"}},
	{Table: "jira_accounts", KeyColumns: "cloud_id,owner_account_id", Columns: []string{"ideas_jira_floor"}},
	{Table: "linear_accounts", KeyColumns: "org_id,owner_user_id", Columns: []string{"moved_watermark", "ideas_floor"}},
	{
		Table: "workspace",
		Columns: []string{
			"inbox_last_processed_ts", "compose_last_run_ts",
			"ideas_digest_floor", "ideas_stream_digest_floor", "ideas_transcript_floor",
			"digest_fastforward_ts",
		},
	},
}

// ProjectionFor returns a table's projection.
func ProjectionFor(table string) (Projection, bool) {
	for _, p := range Projections {
		if p.Table == table {
			return p, true
		}
	}
	return Projection{}, false
}

const (
	primaryOnly = "memory extraction runs on the primary only (spec §6.3)"
	authLocal   = "each host's own sign-in health"
)

// keepLocal names the watermark-like columns of the account tables and the
// workspace row that do not travel, each with its reason.
var keepLocal = map[string]string{
	"google_accounts.memory_gmail_last_extracted_ts": primaryOnly,
	"jira_accounts.memory_jira_last_extracted_ts":    primaryOnly,
	"linear_accounts.memory_last_extracted_ts":       primaryOnly,
	"workspace.memory_last_extracted_ts":             primaryOnly,
	"workspace.memory_last_ingested_situation_id":    primaryOnly,
	"workspace.memory_chat_turn_floor":               primaryOnly,
	"workspace.memory_calendar_last_extracted_ts":    primaryOnly,
	"workspace.memory_last_situation_feedback_id":    primaryOnly,
	"workspace.memory_last_interaction_id":           primaryOnly,
	"workspace.ideas_chat_floor":                     "chat stays on the primary (P7)",
	"workspace.synced_at":                            "the host's own last sync, shown in its status",
	"jira_accounts.last_pdr_at":                      "each host reports the personal data it stores itself",
	"slack_accounts.refresh_token_expires_at":        "belongs to the host's own token",
	"google_accounts.access_ok_at":                   authLocal,
	"google_accounts.revoked_at":                     authLocal,
	"jira_accounts.access_ok_at":                     authLocal,
	"jira_accounts.revoked_at":                       authLocal,
	"linear_accounts.access_ok_at":                   authLocal,
	"linear_accounts.revoked_at":                     authLocal,
	"slack_accounts.access_ok_at":                    authLocal,
	"slack_accounts.revoked_at":                      authLocal,
}
