// Package journal holds the always-on hub's hand-back journal: which tables
// travel between the hosts, which of their columns, and by which key (spec
// §6.3). Task 8 fixes the classification; later tasks build the triggers,
// the ship and the apply on top of it.
package journal

import "strings"

// Class says whether and how a table's rows travel between the hosts.
type Class int

const (
	// Journal rows are written by the lease holder and shipped by it alone.
	Journal Class = iota
	// JournalOwner rows are inserted by the holder, and their owner state
	// (read, done, dismissed, status) is edited on either host; both ship
	// such edits and apply merges them by relay order (P17).
	JournalOwner
	// HostScoped rows are each host's own ledger; both hosts ship them,
	// keyed by (host, origin_id) or another host-unique id (P18).
	HostScoped
	// Config rows are the primary's settings, published in the config
	// record (Task 22) rather than the row journal.
	Config
	// HostLocal rows stay on the host that wrote them (grants, meters,
	// caches, the journal machinery).
	HostLocal
	// Never rows are private or workbench data; they never leave the
	// primary (AOH-03).
	Never
)

func (c Class) String() string {
	switch c {
	case Journal:
		return "Journal"
	case JournalOwner:
		return "JournalOwner"
	case HostScoped:
		return "HostScoped"
	case Config:
		return "Config"
	case HostLocal:
		return "HostLocal"
	case Never:
		return "Never"
	}
	return "Class(?)"
}

// TableSpec is one table's journal contract.
type TableSpec struct {
	Class Class
	// OneWay rows are shipped by the primary only and never back (spec
	// §6.3: meeting recaps and notes go primary → AOH); the AOH's
	// triggers do not log them.
	OneWay bool
	// NaturalKey identifies a row on both hosts; it defaults to the
	// primary key. Columns named in Remap are compared after remapping.
	// One "@<rule>" element names a key with precedence instead of columns:
	// "@automation_key" is builtin_id when set, else (scope, slug) — a
	// built-in and an owner recipe may share a slug (spec P16).
	NaturalKey []string
	// Columns is the allow-list of shipped columns: never "*".
	Columns []string
	// Denied names every other column; with Columns it covers the table.
	Denied []string
	// Fill gives the receiver's value, on insert, for a Denied column it
	// must still write: an SQL literal ('' or NULL), or "@<rule>" for a
	// value the apply computes locally ("@recipe_path": the local recipe
	// file, Task 21).
	Fill map[string]string
	// Remap names, for a shipped column holding a host-local id, how the
	// receiver translates it: a table name (through that table's natural
	// key; (host, origin_id) for a host-scoped one; the account map for an
	// account table), or "@calendar_id" (a CalDAV/ICS id
	// "<provider>:<account id>[:uid]" rewritten through the account map;
	// Google ids pass through), "@media_parent" (recomputed from the
	// remapped parent columns, db.MediaParent.Key and Scope) or
	// "@agent_action_context" (agent_actions.context_id by context_type:
	// an automation_runs id for "automation_run", "<automation_outputs
	// id>:<index>:<hash>" for "automation_output" — the output id remapped —,
	// an inbox_items id for "inbox_item", and "<namespaced channel>@<ts>"
	// for "reaction", its Slack account prefix translated; the run and
	// output ids ship as the parent's shipped key) or "@action_source"
	// (targets.source_id "action:<agent_actions id>", action_refs.go). A
	// parent the receiver does not hold (a row its Where kept back) maps to
	// NULL.
	Remap map[string]string
	// RemapIf limits a Remap column to the rows whose column [0] holds the
	// value [1]; other rows ship the column as it is.
	// day_plan_items.source_id is a target id only when source_type is
	// 'task' (a Jira or Linear key, a calendar event id otherwise).
	RemapIf map[string][2]string
	// Scrub names, for a shipped JSON column whose content is built partly
	// from data that never ships, the rule that strips that part before the
	// value leaves the host: "@drop_attention_sources:<type>,<type>" drops
	// the entries of those source_types from a JSON array of attention items
	// (briefings.attention drops "project", from gatherWorkbenches, and every
	// "automation" entry: briefing validation blanks an automation entry's
	// source_id (resolveAttentionSource), so a workbench recipe's entry
	// cannot be told from a personal one); "@drop_workbench_automation_notes" (briefings.what_happened:
	// items without a digest_id, which come from automation notes; the
	// recipe behind a note is not recorded, so every such item is dropped).
	Scrub map[string]string
	// AltKey is a second UNIQUE key a shipped row also matches by when its
	// natural key finds no row here: the local row of that key is updated
	// in place and keeps its own natural key. automation_outputs' living
	// artifacts ((automation_id, output_key), output_key set): each host
	// upserts its own row of a key, so a peer's row of the same key is
	// the same artifact. A delete matches by the natural key only (a
	// delete ships no columns): a peer's delete of its own row of a key
	// leaves this host's row.
	AltKey []string
	// Where is the SQL predicate, over the bare table name, on the rows
	// that may ship, in the seed and incrementally; "" = every row.
	Where string
	// Account names the account a row belongs to, so apply can map it to
	// the receiving host's account (Task 15); nil = no account column.
	Account *AccountRef
	// Raw30d names the time column that bounds the link-time seed to 30
	// days; "" seeds the whole table.
	Raw30d string
	// SeedKeep is the predicate on rows the seed keeps although older
	// than Raw30d's 30 days (open tracker issues).
	SeedKeep string
}

// AccountRef names the accounts a row's values belong to, so apply maps them
// to the receiving host's accounts and a purge finds them (Task 15).
type AccountRef struct {
	// Source is the kind of IDColumn's account (slack, google, imap, jira,
	// linear), or "@<column>" when a row column names the kind; "" when
	// the row only carries namespaced Slack ids.
	Source string
	// IDColumn holds the local account id.
	IDColumn string
	// ZeroIsNone says that 0 in IDColumn names no account, where the
	// column is NOT NULL and part of the key (inbox_fresh_seen: an event of
	// a calendar that names no account, always under source 'google', since
	// only a "caldav:"/"ics:" calendar id gives 'calendar' and that one
	// carries its account). Such a row is logged with no
	// account and ships under the no-account tag; without it the journal
	// would look account 0 up, find no such account and drop the row as one
	// of an account gone here. Apply never maps a zero id (mapIDValue).
	ZeroIsNone bool
	// ByKind, with Source "@<column>", names per value of that column the
	// column that holds the account: a local account id, or a namespaced
	// column listed in NamespacedColumns.
	ByKind map[string]string
	// NamespacedColumns hold one Slack id namespaced by the local Slack
	// account, "<slack account id>:<raw id>" (slack.Namespace), whatever
	// Source is; a row may span several accounts.
	NamespacedColumns []string
	// NamespacedEmbedded hold such ids inside a value: a JSON array of ids
	// (tracks.channel_ids), a single namespaced string (message_ref
	// "<channel>@<ts>"), or the strings at a JSON path. An entry is a
	// column (its JSON value an array of ids, else the value itself), or
	// "<column>:<JSON path>" when only that path holds them (briefings
	// "team_pulse:$[*].user_id", tracks "participants:$[*].user_id").
	// Apply maps only those places, never every string (mapEmbedded); the
	// path subset is "[*]", "[?(@.k=='v')]" and ".field" (parseJSONPath).
	NamespacedEmbedded []string
	// Rules hold account ids whose place or kind depends on the row:
	// column → rule. "@inbox_source_key" (inbox_items channel_id and
	// sender_user_id by trigger_type: namespaced Slack ids for Slack
	// triggers; "gmail:<account>:<thread>" and
	// "imap:<account>:<uidvalidity>:<folder>" in channel_id for mail (the
	// sender is an address); a CalDAV/ICS event id in both for calendar
	// triggers, translated like "@calendar_id"; Jira and Linear issue keys
	// and the fixed briefing values carry no account). "@agent_action_context"
	// (the Slack account prefix of a reaction's "<channel>@<ts>").
	// "@calendar_account" (calendar_events: the account of the event's
	// calendar, a Google one; an ICS/CalDAV calendar has none).
	// "@learned_rule_scope" (inbox_learned_rules.scope_key, optionally
	// behind a pipeline prefix: "channel:<slack account>:<id>",
	// "sender:<slack account>:<id>", "channel:gmail:<account>:…",
	// "channel:imap:<account>:…"; a mail sender's address names none).
	// "@inbox_rule_ids" (inbox_rules.senders and channels: a JSON array
	// whose every element is mapped like "@inbox_source_key", being an
	// inbox item's sender_user_id or channel_id; a mail address, a Jira or
	// Linear key and text that is not a JSON array pass. An element of an
	// account gone here leaves the array; when that leaves an array that
	// named somebody empty, the row is dropped, because an empty array
	// means "any" and the rule would match everybody).
	// "@agent_action_args" (args_json: "$.account_id" of the tool's connector
	// account — Slack for send_slack_message, which also pins
	// "$.target.account_id" or, when the recipient is in several
	// workspaces, "$.candidates[*].account_id" (pinSlackRecipients; the
	// owner's pick copies a candidate into target, reviseSlackSend); Jira,
	// Linear or Atlassian for their tools).
	Rules map[string]string
}

// Deny lists the table name prefixes that are never journalled, whatever
// Tables says (spec §6.3, AOH-03): chat, Knowledge, Confluence, the memory
// index, terminal and review state, spec review, Watchman and the workbench.
var Deny = []string{"chat_", "kb_", "ext_", "memory_", "terminal_", "review_", "spec_review", "watchman_", "workbench_"}

// Spec returns a table's contract. A table under a Deny prefix is Never; a
// table Tables does not know reports false.
func Spec(table string) (TableSpec, bool) {
	for _, p := range Deny {
		if strings.HasPrefix(table, p) {
			return TableSpec{Class: Never}, true
		}
	}
	s, ok := Tables[table]
	return s, ok
}

// agent_actions' Where and its kept-local complement are built from one set
// of pieces so the two never drift (TestAOHAgentActionKeptLocalAgreesWithTheJournal).
// A recipe proposal names its parent in context_id: an automation_runs id
// for "automation_run", "<automation_outputs id>:<index>:<hash>" for
// "automation_output".
const (
	actionRunID    = "CAST(context_id AS INTEGER)"
	actionOutputID = "CAST(substr(context_id, 1, instr(context_id, ':') - 1) AS INTEGER)"
	runsOfScope    = "SELECT r.id FROM automation_runs r JOIN automations a ON a.id = r.automation_id WHERE a.scope "
	outputsOfScope = "SELECT o.id FROM automation_outputs o JOIN automations a ON a.id = o.automation_id WHERE a.scope "

	// agentActionsWhere ships a proposal unless it is a chat, workbench or
	// project one, or a workbench recipe's.
	agentActionsWhere = "conversation_id = 0 AND surface != 'project' AND context_type != 'project'" +
		" AND (context_type != 'automation_run' OR " + actionRunID + " IN (" + runsOfScope + "= 'personal'))" +
		" AND (context_type != 'automation_output' OR " + actionOutputID + " IN (" + outputsOfScope + "= 'personal'))"

	// agentActionKeptLocalWhere is the positive form of NOT agentActionsWhere,
	// read off the row's own columns and a parent that still exists: a row
	// this host wrote (host '') that is a chat, workbench or project
	// proposal, or a recipe proposal whose run or output exists under a
	// non-personal (workbench) recipe. For every row whose parent exists it
	// is exactly the complement of the Where; a row whose parent is gone (an
	// output a later run replaced, a run or recipe deleted) matches neither
	// branch, so it reads as journalled — a peer may hold its copy, the
	// writer-lease fence stays on. AgentActionKeptLocal reads it.
	agentActionKeptLocalWhere = "host = '' AND (conversation_id != 0 OR surface = 'project' OR context_type = 'project'" +
		" OR (context_type = 'automation_run' AND " + actionRunID + " IN (" + runsOfScope + "!= 'personal'))" +
		" OR (context_type = 'automation_output' AND " + actionOutputID + " IN (" + outputsOfScope + "!= 'personal')))"
)

// Tables fixes, for every table the schema has, its class and shipped
// columns (spec §6.3; plan Task 8). A table under a Deny prefix has no row
// here; Spec reports it as Never.
var Tables = map[string]TableSpec{
	// Raw synced rows (spec §6.3). Raw30d bounds the link-time seed to 30 days
	// (Decision 22); "" = the whole table (directories and issue state).
	// Slack messages; ts is the Slack epoch string
	"messages": {
		Class:      Journal,
		NaturalKey: []string{"channel_id", "ts"},
		Raw30d:     "ts",
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id", "user_id"}},
		Columns:    []string{"channel_id", "ts", "user_id", "text", "thread_ts", "reply_count", "is_edited", "is_deleted", "subtype", "permalink", "raw_json", "synced_at"},
		Denied: []string{
			"ts_unix", // generated from ts; the receiver computes its own
		},
	},
	// Slack reactions, windowed by their message
	"reactions": {
		Class:      Journal,
		NaturalKey: []string{"channel_id", "message_ts", "user_id", "emoji"},
		Raw30d:     "message_ts",
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id", "user_id"}},
		Columns:    []string{"channel_id", "message_ts", "user_id", "emoji"},
	},
	// Slack file metadata, windowed by their message
	"files": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Raw30d:     "message_ts",
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"message_channel_id"}},
		Columns:    []string{"id", "message_channel_id", "message_ts", "name", "mimetype", "size", "permalink"},
	},
	// Slack channel directory
	"channels": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"id", "dm_user_id"}},
		Columns:    []string{"id", "name", "type", "topic", "purpose", "is_archived", "is_member", "dm_user_id", "num_members", "last_read", "updated_at", "digest_considered_ts"},
	},
	// Slack user directory
	"users": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"id"}},
		Columns:    []string{"id", "name", "display_name", "real_name", "email", "is_bot", "is_deleted", "is_stub", "is_bot_override", "is_muted_for_llm", "profile_json", "updated_at"},
	},
	// workspace emoji directory; not namespaced by account
	"custom_emojis": {
		Class:      Journal,
		NaturalKey: []string{"name"},
		Columns:    []string{"name", "url", "alias_for", "updated_at"},
	},
	// Gmail mail
	"gmail_messages": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Raw30d:     "internal_date",
		Account:    &AccountRef{Source: "google", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "thread_id", "from_email", "from_name", "to_json", "cc_json", "subject", "snippet", "body_text", "internal_date", "labels_json", "is_unread", "permalink", "synced_at", "updated_at"},
	},
	// IMAP mail
	"imap_messages": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "uidvalidity", "uid"},
		Raw30d:     "internal_date",
		Account:    &AccountRef{Source: "imap", IDColumn: "account_id"},
		Columns:    []string{"account_id", "uid", "uidvalidity", "from_email", "from_name", "to_json", "cc_json", "subject", "snippet", "body_text", "internal_date", "is_unread", "permalink", "synced_at", "updated_at"},
	},
	// Google, CalDAV and ICS calendars; a CalDAV/ICS id embeds the local calendar account (<provider>:<id>)
	"calendar_calendars": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "google", IDColumn: "account_id"},
		Columns:    []string{"id", "name", "is_primary", "is_selected", "color", "synced_at", "account_id"},
		Remap: map[string]string{
			"id": "@calendar_id",
		},
	},
	// events; the account is the calendar's (calendar_id, @calendar_account); the window keeps every future event
	"calendar_events": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "google", Rules: map[string]string{"calendar_id": "@calendar_account"}},
		Raw30d:     "start_time",
		Columns:    []string{"id", "calendar_id", "title", "description", "location", "start_time", "end_time", "organizer_email", "attendees", "is_recurring", "is_all_day", "event_status", "event_type", "html_link", "raw_json", "synced_at", "updated_at", "ical_uid", "conference_url", "time_changed_at", "rsvp_changed"},
		Remap: map[string]string{
			"id":          "@calendar_id",
			"calendar_id": "@calendar_id",
		},
	},
	// attendee email → Slack user
	"calendar_attendee_map": {
		Class:      Journal,
		NaturalKey: []string{"email"},
		Account:    &AccountRef{NamespacedColumns: []string{"slack_user_id"}},
		Columns:    []string{"email", "slack_user_id", "resolved_at"},
	},
	// images and links found in sync; only Slack, Gmail and IMAP parents ship. The primary also inserts chat and target-image rows outside the lease (§6.3 Row ids), so rows match by (parent_key, kind, locator), parent_key and scope recomputed from the remapped parent
	"media_items": {
		Class:      Journal,
		NaturalKey: []string{"parent_key", "kind", "locator"},
		Where:      "parent_kind IN ('slack', 'gmail', 'imap')",
		Raw30d:     "content_at",
		Account:    &AccountRef{Source: "@parent_kind", NamespacedColumns: []string{"slack_channel_id"}, ByKind: map[string]string{"slack": "slack_channel_id", "gmail": "gmail_account_id", "imap": "imap_account_id"}},
		Columns:    []string{"id", "kind", "parent_kind", "parent_key", "slack_channel_id", "slack_ts", "gmail_account_id", "gmail_message_id", "imap_account_id", "imap_uidvalidity", "imap_uid", "anchor", "locator", "fetch_url", "name", "media_type", "size_bytes", "content_key", "scope", "from_owner", "content_at", "status", "attempts", "error", "title", "body", "image_text", "keys_json", "kb_source", "kb_ref", "discovered_at", "described_at", "next_try_at"},
		Denied: []string{
			"chat_attachment_id", // chat stays on the primary (P7); chat-parented rows never ship
			"target_image_id",    // project_target_images is Never (local absolute paths)
			"ext_source_id",      // Confluence (ext_*) is never journalled
			"ext_id",             // Confluence (ext_*) is never journalled
		},
		Fill: map[string]string{
			"chat_attachment_id": "NULL",
			"target_image_id":    "NULL",
			"ext_source_id":      "NULL",
			"ext_id":             "NULL",
		},
		Remap: map[string]string{
			"parent_key": "@media_parent",
			"scope":      "@media_parent",
		},
	},
	// Tracker data (spec §6.3 jira_* and linear_* data tables).
	// Jira data the holder syncs
	"jira_boards": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "name", "project_key", "board_type", "is_selected", "issue_count", "synced_at", "raw_columns_json", "raw_config_json", "llm_profile_json", "workflow_summary", "user_overrides_json", "config_hash", "profile_generated_at"},
	},
	// Jira data the holder syncs
	"jira_comments": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Raw30d:     "updated_at",
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "issue_key", "id", "author", "author_account_id", "body_text", "created_at", "updated_at", "synced_at"},
	},
	// Jira data the holder syncs
	"jira_issue_changelog": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "issue_key", "history_id", "field"},
		Raw30d:     "changed_at",
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "issue_key", "history_id", "field", "from_value", "from_string", "to_value", "to_string", "author_account_id", "author_display_name", "changed_at"},
	},
	// Jira data the holder syncs
	"jira_issue_links": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "source_key", "target_key", "link_type", "synced_at"},
	},
	// Jira data the holder syncs; the seed keeps open issues older than 30 days, which still drive the briefing
	"jira_issues": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "key"},
		Raw30d:     "updated_at",
		SeedKeep:   "status_category != 'done' AND is_deleted = 0",
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id", NamespacedColumns: []string{"assignee_slack_id", "reporter_slack_id"}},
		Columns:    []string{"account_id", "key", "id", "project_key", "board_id", "summary", "description_text", "issue_type", "issue_type_category", "is_bug", "status", "status_category", "status_category_changed_at", "assignee_account_id", "assignee_email", "assignee_display_name", "assignee_slack_id", "reporter_account_id", "reporter_email", "reporter_display_name", "reporter_slack_id", "priority", "story_points", "due_date", "sprint_id", "sprint_name", "epic_key", "labels", "components", "fix_versions", "created_at", "updated_at", "resolved_at", "raw_json", "custom_fields_json", "synced_at", "is_deleted"},
	},
	// Jira data the holder syncs; whole table: the linked issues of the issues above
	"jira_linked_issues": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "key"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "key", "id", "project_key", "summary", "issue_type", "status", "status_category", "assignee_account_id", "assignee_display_name", "created_at", "updated_at", "resolved_at", "fetch_error", "synced_at"},
	},
	// Jira data the holder syncs
	"jira_releases": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "project_key", "name", "description", "release_date", "released", "archived", "synced_at"},
	},
	// Jira data the holder syncs
	"jira_sprints": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "board_id", "name", "state", "goal", "start_date", "end_date", "complete_date", "synced_at"},
	},
	// discovered and classified by the Jira sync on the holder
	"jira_custom_fields": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "name", "field_type", "items_type", "is_useful", "usage_hint", "synced_at"},
	},
	// discovered and classified by the Jira sync on the holder
	"jira_board_field_map": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "board_id", "field_id"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "board_id", "field_id", "role"},
	},
	// Jira user → Slack user; jira_account_id is a Jira user id, not our account
	"jira_user_map": {
		Class:      Journal,
		NaturalKey: []string{"jira_account_id"},
		Account:    &AccountRef{NamespacedColumns: []string{"slack_user_id"}},
		Columns:    []string{"jira_account_id", "email", "slack_user_id", "display_name", "match_method", "match_confidence", "resolved_at"},
	},
	// Linear data the holder syncs
	"linear_comments": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Raw30d:     "updated_at",
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "issue_id", "issue_key", "author_id", "author_display_name", "body_text", "mentioned_user_ids", "created_at", "updated_at", "synced_at"},
	},
	// Linear data the holder syncs
	"linear_cycles": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "team_id", "number", "name", "starts_at", "ends_at", "completed_at", "progress", "synced_at"},
	},
	// Linear data the holder syncs
	"linear_issue_history": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id", "field"},
		Raw30d:     "changed_at",
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "field", "issue_id", "from_value", "from_string", "to_value", "to_string", "actor_id", "actor_display_name", "changed_at"},
	},
	// Linear data the holder syncs; the seed keeps open issues older than 30 days, as jira_issues
	"linear_issues": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Raw30d:     "updated_at",
		SeedKeep:   "completed_at = '' AND canceled_at = '' AND is_deleted = 0",
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id", NamespacedColumns: []string{"assignee_slack_id", "creator_slack_id"}},
		Columns:    []string{"account_id", "id", "key", "previous_keys", "team_id", "team_key", "title", "description_text", "state_name", "state_type", "status_category", "state_changed_at", "assignee_id", "assignee_email", "assignee_display_name", "assignee_slack_id", "creator_id", "creator_email", "creator_display_name", "creator_slack_id", "priority", "estimate", "due_date", "cycle_id", "project_id", "parent_id", "labels", "url", "created_at", "updated_at", "completed_at", "canceled_at", "raw_json", "synced_at", "is_deleted"},
	},
	// Linear data the holder syncs
	"linear_labels": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "team_id", "name"},
	},
	// Linear data the holder syncs
	"linear_projects": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "name", "state", "progress", "target_date", "lead_id", "url", "synced_at"},
	},
	// Linear data the holder syncs
	"linear_relations": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "issue_id", "related_issue_id", "type"},
	},
	// Linear data the holder syncs
	"linear_teams": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "id", "key", "name", "is_selected"},
	},
	// Linear data the holder syncs
	"linear_workflow_states": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "team_id", "id", "name", "type", "position"},
	},
	// Linear user → Slack user; not namespaced by account
	"linear_user_map": {
		Class:      Journal,
		NaturalKey: []string{"linear_user_id"},
		Account:    &AccountRef{NamespacedColumns: []string{"slack_user_id"}},
		Columns:    []string{"linear_user_id", "email", "display_name", "slack_user_id", "match_method", "match_confidence", "resolved_at"},
	},
	// Cursors and watermarks (spec §6.3). An account column with an @ names the
	// row's own source column (history_backfill.source_kind, …).
	// Slack per-channel cursors
	"sync_state": {
		Class:      Journal,
		NaturalKey: []string{"channel_id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"channel_id", "last_synced_ts", "oldest_synced_ts", "is_initial_sync_complete", "cursor", "messages_synced", "last_sync_at", "error"},
	},
	// Jira per-project cursors
	"jira_sync_state": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "project_key"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "project_key", "last_synced_at", "issues_synced", "last_error", "last_error_at", "fields_refetch_after_id", "fields_refetch_pending"},
	},
	// Jira changelog cursors
	"jira_changelog_sync": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "issue_key"},
		Account:    &AccountRef{Source: "jira", IDColumn: "account_id"},
		Columns:    []string{"account_id", "issue_key", "issue_updated_at", "synced_at"},
	},
	// Linear per-team cursors
	"linear_sync_state": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "team_id"},
		Account:    &AccountRef{Source: "linear", IDColumn: "account_id"},
		Columns:    []string{"account_id", "team_id", "watermark", "last_synced_at", "last_error"},
	},
	// sync columns plus the owner's mute, favourite and exclude marks, which the Mac may edit while away (P17)
	"channel_settings": {
		Class:      JournalOwner,
		NaturalKey: []string{"channel_id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"channel_id", "is_muted_for_llm", "is_favorite", "updated_at", "sync_excluded", "excluded_at", "catchup_from", "catchup_to", "muted_by_exclusion", "muted_at"},
	},
	// backfill progress per source
	"history_backfill": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "@source_kind", IDColumn: "account_id"},
		Columns:    []string{"id", "source_kind", "account_id", "floor_ts", "upper_ts", "reached_ts", "status", "waiting", "chunk_failures", "last_error", "started_at", "updated_at", "done_at", "held_since"},
	},
	// Slack backfill receipts
	"history_backfill_considered": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "channel_id", "from_ts", "to_ts"},
		Account:    &AccountRef{Source: "slack", IDColumn: "account_id", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"account_id", "channel_id", "from_ts", "to_ts", "reached_ts"},
	},
	// Slack backfill daily-digest receipts
	"history_backfill_daily": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "chunk_from", "chunk_to", "day_from"},
		Account:    &AccountRef{Source: "slack", IDColumn: "account_id"},
		Columns:    []string{"account_id", "chunk_from", "chunk_to", "day_from", "digest_id"},
	},
	// ideas extraction receipts
	"ideas_extraction_windows": {
		Class:      Journal,
		NaturalKey: []string{"source", "account_id", "window_key"},
		Account:    &AccountRef{Source: "@source", IDColumn: "account_id"},
		Columns:    []string{"source", "account_id", "window_key", "from_value", "to_value", "reached_value", "complete"},
	},
	// Derived rows (spec §6.3). JournalOwner = the owner edits existing rows
	// (read, done, dismissed, status) on either host; merged by relay order (P17).
	// channel digests ('' channel = cross-channel); read_at is the owner's
	"digests": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"id", "channel_id", "period_from", "period_to", "type", "summary", "topics", "decisions", "action_items", "message_count", "model", "input_tokens", "output_tokens", "cost_usd", "created_at", "read_at", "prompt_version", "people_signals", "situations", "running_summary", "daily_attempt_id"},
	},
	// child of digests
	"digest_participants": {
		Class:      Journal,
		NaturalKey: []string{"digest_id", "user_id", "situation_idx"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"user_id"}},
		Columns:    []string{"digest_id", "user_id", "situation_idx", "role", "topic_id"},
	},
	// child of digests
	"digest_topics": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "digest_id", "idx", "title", "summary", "decisions", "action_items", "situations", "key_messages", "ideas"},
	},
	// Gmail/Jira/Linear stream digests; read_at is the owner's
	"stream_digests": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "@source", IDColumn: "account_id"},
		Columns:    []string{"id", "source", "account_id", "scope", "period_from", "period_to", "topics_json", "created_at", "read_at"},
	},
	// derived
	"period_summaries": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "period_from", "period_to", "summary", "attention", "model", "input_tokens", "output_tokens", "cost_usd", "created_at"},
	},
	// derived
	"people_cards": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"user_id"}},
		Columns:    []string{"id", "user_id", "period_from", "period_to", "message_count", "channels_active", "threads_initiated", "threads_replied", "avg_message_length", "active_hours_json", "volume_change_pct", "summary", "communication_style", "decision_role", "red_flags", "highlights", "accomplishments", "communication_guide", "decision_style", "tactics", "relationship_context", "status", "model", "input_tokens", "output_tokens", "cost_usd", "prompt_version", "created_at"},
	},
	// derived
	"people_card_summaries": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "period_from", "period_to", "summary", "attention", "tips", "model", "input_tokens", "output_tokens", "cost_usd", "prompt_version", "created_at"},
	},
	// derived
	"user_analyses": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"user_id"}},
		Columns:    []string{"id", "user_id", "period_from", "period_to", "message_count", "channels_active", "threads_initiated", "threads_replied", "avg_message_length", "active_hours_json", "volume_change_pct", "summary", "communication_style", "decision_role", "red_flags", "highlights", "style_details", "recommendations", "concerns", "accomplishments", "model", "input_tokens", "output_tokens", "cost_usd", "prompt_version", "created_at"},
	},
	// derived in the gated phases
	"user_interactions": {
		Class:      Journal,
		NaturalKey: []string{"user_a", "user_b", "period_from", "period_to"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"user_a", "user_b"}, NamespacedEmbedded: []string{"shared_channel_ids"}},
		Columns:    []string{"user_a", "user_b", "period_from", "period_to", "messages_to", "messages_from", "shared_channels", "thread_replies_to", "thread_replies_from", "shared_channel_ids", "dm_messages_to", "dm_messages_from", "mentions_to", "mentions_from", "reactions_to", "reactions_from", "interaction_score", "connection_type"},
	},
	// the Inbox; mixed sources (trigger_type), resolved per row by Task 15
	"inbox_items": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedEmbedded: []string{"waiting_user_ids", "mentions:$[*].sender", "unlisted_messages:$[*].sender"}, Rules: map[string]string{"channel_id": "@inbox_source_key", "sender_user_id": "@inbox_source_key"}},
		Remap:      map[string]string{"target_id": "targets"},
		Columns:    []string{"id", "channel_id", "message_ts", "thread_ts", "sender_user_id", "trigger_type", "snippet", "context", "raw_text", "permalink", "status", "priority", "ai_reason", "resolved_reason", "snooze_until", "waiting_user_ids", "target_id", "read_at", "created_at", "updated_at", "item_class", "archived_at", "archive_reason", "why_matters", "thread_digest", "draft_reply", "card_status", "card_generated_at", "composed_at", "mentions", "mentions_earlier", "mentioned_at", "rule_action", "rule_key", "unlisted_messages"},
	},
	// what the fresh start remembered as already stored (quiet start §1.1):
	// the detectors on either host ask it what is old. The account is named
	// by source; ('google', 0) is an event of a calendar that names none, the
	// date of a brief or the clearing's marker, and no other source has an
	// account 0. A CalDAV or ICS event id in ref
	// embeds the calendar account
	"inbox_fresh_seen": {
		Class:      Journal,
		NaturalKey: []string{"source", "account_id", "kind", "ref"},
		Account:    &AccountRef{Source: "@source", IDColumn: "account_id", ZeroIsNone: true},
		Columns:    []string{"source", "account_id", "kind", "ref", "version"},
		Remap:      map[string]string{"ref": "@calendar_id"},
		RemapIf:    map[string][2]string{"ref": {"kind", "event"}},
	},
	// derived from the owner's Inbox feedback; scope_key is mixed-source
	"inbox_learned_rules": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedEmbedded: []string{"scope_key"}, Rules: map[string]string{"scope_key": "@learned_rule_scope"}},
		Columns:    []string{"id", "rule_type", "scope_key", "weight", "source", "evidence_count", "last_updated", "pipeline"},
	},
	// read_at is the owner's
	"briefings": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedColumns: []string{"user_id"}, NamespacedEmbedded: []string{"team_pulse:$[*].user_id", "coaching:$[*].related_user_id", "attention:$[?(@.source_type=='people')].source_id"}},
		Scrub:      map[string]string{"attention": "@drop_attention_sources:project,automation", "what_happened": "@drop_workbench_automation_notes"},
		Columns:    []string{"id", "workspace_id", "user_id", "date", "role", "attention", "your_day", "what_happened", "team_pulse", "coaching", "model", "input_tokens", "output_tokens", "cost_usd", "prompt_version", "read_at", "created_at"},
	},
	// the owner regenerates and reads plans
	"day_plans": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedColumns: []string{"user_id"}},
		Columns:    []string{"id", "user_id", "plan_date", "status", "has_conflicts", "conflict_summary", "generated_at", "last_regenerated_at", "regenerate_count", "feedback_history", "prompt_version", "briefing_id", "read_at", "created_at", "updated_at"},
	},
	// the owner checks items off
	"day_plan_items": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Remap:      map[string]string{"source_id": "targets"},
		RemapIf:    map[string][2]string{"source_id": {"source_type", "task"}},
		Columns:    []string{"id", "day_plan_id", "kind", "source_type", "source_id", "title", "description", "rationale", "start_time", "end_time", "duration_min", "priority", "status", "order_index", "tags", "created_at", "updated_at"},
	},
	// the owner reads and dismisses tracks; channel_ids span accounts; automation_id has no FK
	"tracks": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedColumns: []string{"assignee_user_id", "ball_on", "owner_user_id", "requester_user_id"}, NamespacedEmbedded: []string{"channel_ids", "participants:$[*].user_id"}},
		Columns:    []string{"id", "assignee_user_id", "text", "context", "category", "ownership", "ball_on", "owner_user_id", "requester_name", "requester_user_id", "blocking", "decision_summary", "decision_options", "sub_items", "participants", "source_refs", "tags", "channel_ids", "related_digest_ids", "priority", "due_date", "fingerprint", "read_at", "has_updates", "dismissed_at", "model", "input_tokens", "output_tokens", "cost_usd", "prompt_version", "created_at", "updated_at", "origin", "instruction", "enabled", "last_run_at", "linked_target_id", "scan_attempts", "scan_attempted_at", "automation_id"},
		Remap: map[string]string{
			"automation_id":    "automations",
			"linked_target_id": "targets",
		},
	},
	// read_at and action_status are the owner's
	"track_events": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "track_id", "summary", "detail", "source_type", "source_id", "source_refs", "decision", "proposed_action", "action_status", "read_at", "created_at", "source_permalink"},
	},
	// child of tracks
	"track_states": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedColumns: []string{"ball_on", "owner_user_id", "requester_user_id"}, NamespacedEmbedded: []string{"participants:$[*].user_id"}},
		Columns:    []string{"id", "track_id", "text", "context", "category", "ownership", "ball_on", "owner_user_id", "requester_name", "requester_user_id", "blocking", "decision_summary", "decision_options", "sub_items", "participants", "tags", "priority", "due_date", "source", "model", "prompt_version", "created_at"},
	},
	// child of tracks
	"track_retry_digests": {
		Class:      Journal,
		NaturalKey: []string{"digest_id"},
		Columns:    []string{"digest_id", "attempts", "last_charged_day", "updated_at"},
	},
	// the owner rates, snoozes and converts ideas
	"ideas": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Remap:      map[string]string{"converted_target_id": "targets"},
		Columns:    []string{"id", "kind", "title", "essence", "status", "source", "snooze_until", "needs_review", "review_reason", "similar_to_id", "merged_into_id", "superseded_by_id", "converted_target_id", "owner_rating", "rating_comment", "last_mention_at", "created_at", "updated_at", "seen_at", "chat_born"},
	},
	// child of ideas; chat mentions quote the chat verbatim, and chat stays on the primary (P7)
	"idea_mentions": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Where:      "source != 'chat'",
		Columns:    []string{"id", "idea_id", "source", "ref", "quote", "author", "said_at", "created_at"},
	},
	// the holder's ledger of the owner actions it applied (Task 18, P4):
	// written in the same transaction as the row the action inserted, so it
	// ships with it (the same batch, or the one right after at a batch's
	// size boundary)
	"owner_actions": {
		Class:      JournalOwner,
		NaturalKey: []string{"sender", "n"},
		Columns:    []string{"sender", "n", "kind", "result_id", "refusal", "applied_by", "applied_at"},
	},
	// each host's record of the phone Inbox presses its tower took (AOH
	// migration v10, #3277): both hosts ship their own rows, with or without
	// the lease, so either host answers a rerouted press from the record
	"owner_presses": {
		Class:      HostScoped,
		NaturalKey: []string{"host", "origin_id"},
		Columns:    []string{"id", "host", "origin_id", "press_id", "command", "target", "verb", "state", "result_json", "request_id", "at"},
	},
	// the owner marks reminders done
	"reminders": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", IDColumn: "account_id", NamespacedEmbedded: []string{"message_ref"}},
		Columns:    []string{"id", "account_id", "message_ref", "note", "remind_at", "status", "created_at", "done_at"},
	},
	// reaction ledger
	"reaction_events": {
		Class:      Journal,
		NaturalKey: []string{"account_id", "channel_id", "message_ts", "emoji"},
		Account:    &AccountRef{Source: "slack", IDColumn: "account_id", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"account_id", "channel_id", "message_ts", "emoji", "seen_at"},
	},
	// derived in the gated phases
	"reaction_commands": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", IDColumn: "account_id", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"id", "account_id", "channel_id", "message_ts", "emoji", "status", "action_id", "error", "created_at"},
		// action_id is the dispatched command's agent_actions row (0 otherwise)
		Remap:   map[string]string{"action_id": "agent_actions"},
		RemapIf: map[string][2]string{"action_id": {"status", "dispatched"}},
	},
	// derived in the gated phases
	"reaction_command_map": {
		Class:      Journal,
		NaturalKey: []string{"emoji"},
		Columns:    []string{"emoji", "kind", "tool", "handler_id", "enabled", "created_at", "updated_at"},
	},
	// derived in the gated phases
	"issue_slack_links": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{Source: "slack", NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"id", "tracker", "issue_key", "channel_id", "message_ts", "track_id", "digest_id", "link_type", "detected_at"},
	},
	// acknowledged_at is the owner's
	"catchup_recaps": {
		Class:      JournalOwner,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "period_from", "period_to", "status", "tldr", "body_json", "coverage_json", "error", "regen_of_id", "acknowledged_at", "model", "input_tokens", "output_tokens", "cost_usd", "created_at", "updated_at"},
	},
	// the owner approves or dismisses actions; chat proposals (P7), workbench proposals and those of workbench recipes stay on the primary
	// both hosts insert actions (the primary's private proposals outside
	// the lease): keyed by (host, origin_id), AOH migration v9, so a
	// shipped action never lands on a receiver's own row of the same id
	"agent_actions": {
		Class:      JournalOwner,
		NaturalKey: []string{"host", "origin_id"},
		Where:      agentActionsWhere, // its kept-local complement: agentActionKeptLocalWhere
		Account:    &AccountRef{Rules: map[string]string{"context_id": "@agent_action_context", "args_json": "@agent_action_args"}},
		Columns:    []string{"id", "tool", "external", "args_json", "reason", "surface", "conversation_id", "context_type", "context_id", "turn_id", "status", "trust_at_create", "result_json", "error", "created_at", "decided_at", "applied_at", "dismissed_at", "host", "origin_id"},
		Denied: []string{
			"session_token", // a chat-session process's claim on its row; meaningless on another host
		},
		Remap: map[string]string{
			"context_id": "@agent_action_context",
		},
	},
	// inserted through the holder (P4), edited by the owner on either host; workbench targets (project_id set) never ship
	// both hosts insert targets (the primary outside the lease): keyed by
	// (host, origin_id), AOH migration v4 (owner ask #2469 (a))
	"targets": {
		Class:      JournalOwner,
		NaturalKey: []string{"host", "origin_id"},
		Where:      "project_id IS NULL",
		Account:    &AccountRef{NamespacedColumns: []string{"ball_on"}},
		// source_id is "action:<agent_actions id>" for a task an approved
		// create_target made (source_type 'chat'): "@action_source"
		Remap:   map[string]string{"parent_id": "targets", "source_id": "@action_source"},
		Columns: []string{"id", "text", "intent", "level", "custom_label", "period_start", "period_end", "parent_id", "status", "priority", "ownership", "ball_on", "due_date", "snooze_until", "blocking", "tags", "sub_items", "notes", "progress", "source_type", "source_id", "ai_level_confidence", "created_at", "updated_at", "notified_at", "next_step", "next_step_at", "next_step_attempts", "next_step_attempted_at", "status_actor", "host", "origin_id"},
		Denied: []string{
			"project_id",          // workbench board link (workbench data never ships)
			"board_column_id",     // workbench board column
			"workbench_folder_id", // workbench folder
			"branch",              // workbench branch
			"pr",                  // workbench pull request
			"blocked_who",         // workbench block: who can unblock the task
			"blocked_on",          // workbench block: the target it waits for
			"blocked_step",        // workbench block: the step that unblocks it
			"blocked_why",         // workbench block: why
			"blocked_until",       // workbench block: when to look again
			"blocked_at",          // workbench block: when it was stored
			"blocked_asked_at",    // workbench block: when Watchman asked the agent
			"needs_owner_at",      // workbench block: since when it needs the owner
			"needs_owner_text",    // workbench block: the notification's text
			"blocked_by_plan",     // workbench block: the hold came from a plan's "Depends on:" line
			"blocked_plan_line",   // workbench block: that line
		},
		Fill: map[string]string{
			"project_id":          "NULL",
			"board_column_id":     "NULL",
			"workbench_folder_id": "NULL",
		},
	},
	// child of targets, without the workbench targets'
	// Keyed by its host-local id: its only writers are main's
	// targets_status_history_* triggers, for a workbench target only
	// (project_id NOT NULL), which this Where keeps back; the always-on
	// host has no workbenches (#982) and writes none. A target moved out
	// of a workbench writes no new history. So no two hosts write rows
	// that ship, and the ids never meet. A writer for personal targets
	// would need (host, origin_id) here (migration v4).
	"target_status_history": {
		Class:      Journal,
		NaturalKey: []string{"id"},
		Where:      "target_id IN (SELECT id FROM targets WHERE project_id IS NULL)",
		Remap:      map[string]string{"target_id": "targets"},
		Columns:    []string{"id", "target_id", "from_status", "to_status", "changed_at", "actor"},
	},
	// child of targets, without links that touch a workbench target
	// Keyed by its UNIQUE: both hosts insert links, so the host-local id
	// would collide; the target columns ship as the targets' shipped keys.
	// Limit (deferred, verify round codex V-c4): the UNIQUE treats a NULL
	// target_target_id as distinct, so duplicate external-only links of one
	// (source, external_ref, relation) can exist here, and they collapse to
	// one journal key: the receiver holds one row of them. Writers can make
	// such duplicates: db.CreateTargetLink and the Desktop's target creation
	// (TargetQueries, secondary links) insert without a check, and the
	// INSERT OR IGNORE writers (targets.insertLinkTx, the Desktop's link
	// action) do not catch a NULL-target duplicate either.
	"target_links": {
		Class:      Journal,
		NaturalKey: []string{"source_target_id", "target_target_id", "external_ref", "relation"},
		Where:      "source_target_id IN (SELECT id FROM targets WHERE project_id IS NULL) AND (target_target_id IS NULL OR target_target_id IN (SELECT id FROM targets WHERE project_id IS NULL))",
		Remap:      map[string]string{"source_target_id": "targets", "target_target_id": "targets"},
		Columns:    []string{"id", "source_target_id", "target_target_id", "external_ref", "relation", "confidence", "created_by", "created_at"},
	},
	// primary to AOH only (§6.3), without recaps of private recordings (db.RecapNotPrivate)
	"meeting_recaps": {
		Class:      Journal,
		OneWay:     true,
		NaturalKey: []string{"id"},
		Where:      "NOT EXISTS (SELECT 1 FROM meeting_transcripts pt WHERE pt.id = meeting_recaps.transcript_id AND pt.private = 1)",
		Columns:    []string{"id", "event_id", "recap_json", "created_at", "updated_at"},
		Denied: []string{
			"source_text",   // the whole transcript text (cmd/meeting_transcript.go)
			"transcript_id", // meeting_transcripts is Never (MEETPRIV)
		},
		Fill: map[string]string{
			"source_text":   "''",
			"transcript_id": "NULL",
		},
		Remap: map[string]string{
			"event_id": "@calendar_id",
		},
	},
	// primary to AOH only, with their recap. Notes carry no recording id, only event_id; a recap item may have been added to them (MEETPRIV-04), so an event with a private recording keeps its notes back
	"meeting_notes": {
		Class:      Journal,
		OneWay:     true,
		NaturalKey: []string{"id"},
		Where:      "NOT EXISTS (SELECT 1 FROM meeting_transcripts pt WHERE pt.event_id = meeting_notes.event_id AND pt.private = 1)",
		Columns:    []string{"id", "event_id", "type", "text", "is_checked", "sort_order", "task_id", "created_at", "updated_at"},
		Remap: map[string]string{
			"event_id": "@calendar_id",
		},
	},
	// Host-scoped ledgers (spec §6.3 "Row ids", P16, P18): both hosts ship their
	// own rows. Children carry their run's run_id, remapped through the run's
	// (host, origin_id) on apply (Task 14). The automation run tables below
	// keep the same keys but are Journal class (Task 21).
	// pipeline run ledger
	"pipeline_runs": {
		Class:      HostScoped,
		NaturalKey: []string{"host", "origin_id"},
		Columns:    []string{"id", "pipeline", "source", "model", "status", "error_msg", "items_found", "input_tokens", "output_tokens", "cost_usd", "total_api_tokens", "period_from", "period_to", "started_at", "finished_at", "duration_seconds", "cache_read_tokens", "cache_creation_tokens", "host", "origin_id"},
	},
	// child of pipeline_runs. (run_id, step, channel_id) collides inside one
	// run (concurrent digest batches report the same step with an empty
	// channel_id, cmd/digest.go) and the primary writes phaseMemory steps
	// outside the lease: keyed by (host, origin_id), AOH migration v4 (#2469 (a))
	"pipeline_steps": {
		Class:      HostScoped,
		NaturalKey: []string{"host", "origin_id"},
		Account:    &AccountRef{NamespacedColumns: []string{"channel_id"}},
		Columns:    []string{"id", "run_id", "step", "total", "status", "channel_id", "channel_name", "input_tokens", "output_tokens", "cost_usd", "total_api_tokens", "message_count", "period_from", "period_to", "duration_seconds", "created_at", "host", "origin_id"},
		Remap: map[string]string{
			"run_id": "pipeline_runs",
		},
	},
	// LLM usage ledger, without chat and workbench calls; automation_id and automation_run_id have no FK.
	// The daemon and the CLI record chat and workbench work on surface
	// "watchtower" too: chat titles (chat.title), the tuning chat
	// (prompts.tune), the agent coach (coach.propose), Watchman — the
	// owner's twin over workbench asks (watchman.decide, .profile, .judge,
	// .label, any watchman.*) — and agent instruction suggestions
	// (instructions.suggest); those purposes stay back
	"llm_calls": {
		Class:      HostScoped,
		NaturalKey: []string{"call_id"},
		Where:      "surface = 'watchtower' AND purpose NOT IN ('chat.title', 'prompts.tune', 'coach.propose', 'instructions.suggest') AND purpose NOT LIKE 'watchman.%' AND (automation_id IS NULL OR automation_id IN (SELECT id FROM automations WHERE scope = 'personal'))",
		Columns:    []string{"id", "call_id", "at", "surface", "purpose", "process", "provider", "model", "input_tokens", "cache_read_tokens", "cache_write_5m_tokens", "cache_write_1h_tokens", "output_tokens", "usage_estimated", "reported_cost_usd", "est_cost_usd", "duration_ms", "ok", "automation_id", "automation_run_id", "operation_id", "attempt", "config_revision", "host"},
		Remap: map[string]string{
			"automation_id":     "automations",
			"automation_run_id": "automation_runs",
		},
	},
	// automation run ledger of personal recipes. Journal, not HostScoped
	// (Task 21, AUTO-08 across hosts): only the lease holder runs personal
	// recipes, and it resumes a run the peer started, so its writes to the
	// peer's row (and that row's steps and replay log) must ship back; keyed
	// [host, origin_id], they land on the origin's own row (localKey). A
	// write after the lease is lost is fenced like any holder row.
	"automation_runs": {
		Class:      Journal,
		NaturalKey: []string{"host", "origin_id"},
		Where:      "automation_id IN (SELECT id FROM automations WHERE scope = 'personal')",
		Columns:    []string{"id", "automation_id", "trigger", "scheduled_for", "event_cycle", "event_json", "rerun_of", "status", "waiting_reason", "recipe_hash", "recipe_snapshot", "budget_tokens", "budget_minutes", "input_tokens", "output_tokens", "tokens_estimated", "reported_cost_usd", "active_ms", "error", "error_kind", "summary", "queued_at", "started_at", "finished_at", "resume_pending", "not_resumable", "random_seed", "live_slack", "input_json", "host", "origin_id"},
		Remap: map[string]string{
			"automation_id": "automations",
			"rerun_of":      "automation_runs",
		},
	},
	// child of automation_runs, UNIQUE (run_id, seq)
	"automation_run_steps": {
		Class:      Journal,
		NaturalKey: []string{"run_id", "seq"},
		Where:      "run_id IN (SELECT r.id FROM automation_runs r JOIN automations a ON a.id = r.automation_id WHERE a.scope = 'personal')",
		// ask_id: always NULL on a journalled row: only a workbench recipe may
		// declare ask:owner (D7, TestAsk_PersonalDenied), and those runs are
		// never journalled, so an automation's ask stays with the primary that
		// runs its recipe (owner decision ask #2468, Task 21,
		// TestAOHAutomationAsksStayWithTheirRecipe).
		Columns: []string{"id", "run_id", "seq", "kind", "name", "args_json", "result_summary", "status", "auto", "permission", "action_id", "ask_id", "input_tokens", "output_tokens", "tokens_estimated", "reported_cost_usd", "duration_ms", "error", "started_at", "finished_at"},
		Denied: []string{
			"session_id", // terminal_sessions id (workbench); no FK
		},
		Fill: map[string]string{
			"session_id": "NULL",
		},
		Remap: map[string]string{
			"run_id":    "automation_runs",
			"action_id": "agent_actions", // the write the step proposed; no FK
		},
	},
	// child of automation_runs; the replay log a waiting run resumes from (AUTO-08)
	"automation_run_replay": {
		Class:      Journal,
		NaturalKey: []string{"run_id", "seq"},
		Where:      "run_id IN (SELECT r.id FROM automation_runs r JOIN automations a ON a.id = r.automation_id WHERE a.scope = 'personal')",
		Columns:    []string{"run_id", "seq", "kind", "name", "args_hash", "result_json", "error_json", "clock_json", "pending"},
		Remap: map[string]string{
			"run_id": "automation_runs",
		},
	},
	// Automations of personal and built-in recipes (spec §6.3, P16). Workbench
	// recipes never ship; Task 21 filters rows and fixes the natural keys.
	// personal recipes only; by natural key (builtin_id, else scope + slug); the owner enables and disables recipes; the primary also inserts outside the lease (P16)
	"automations": {
		Class:      JournalOwner,
		NaturalKey: []string{"@automation_key"},
		Where:      "scope = 'personal'",
		Columns:    []string{"id", "slug", "scope", "name", "trigger_kind", "trigger_spec", "missed_policy", "concurrency", "budget_tokens", "budget_minutes", "pause_timeout_hours", "permissions_json", "outputs_json", "recipe_text", "content_hash", "approval_hash", "confirmed_hash", "parse_error", "enabled", "last_scheduled_for", "next_run_at", "removed_at", "created_at", "updated_at", "disabled_reason", "disabled_at", "origin", "builtin_id", "overridden", "builtin_base_hash", "inputs_json"},
		Denied: []string{
			"path",       // an absolute local path; apply writes the local recipe path (P16)
			"project_id", // projects is Never; always NULL for a personal recipe
		},
		Fill: map[string]string{
			"path":       "@recipe_path",
			"project_id": "NULL",
		},
	},
	// the owner reads, dismisses and presses outputs
	// both hosts insert outputs (the primary's button presses outside the
	// lease): keyed by (host, origin_id), AOH migration v4 (#2469 (a))
	"automation_outputs": {
		Class:      JournalOwner,
		NaturalKey: []string{"host", "origin_id"},
		Where:      "automation_id IN (SELECT id FROM automations WHERE scope = 'personal')",
		Columns:    []string{"id", "automation_id", "run_id", "kind", "title", "body", "priority", "created_at", "read_at", "dismissed_at", "link", "actions_json", "done_at", "pressed_action", "pressed_run_id", "pressed_at", "blocks_json", "output_key", "content_hash", "written_at", "changed_at", "folder_id", "host", "origin_id"},
		Remap: map[string]string{
			"automation_id":  "automations",
			"run_id":         "automation_runs",
			"pressed_run_id": "automation_runs",
		},
		AltKey: []string{"automation_id", "output_key"},
	},
	// per-automation state; run_id has no FK
	"automation_state": {
		Class:      Journal,
		NaturalKey: []string{"automation_id"},
		Where:      "automation_id IS NULL OR automation_id IN (SELECT id FROM automations WHERE scope = 'personal')",
		Columns:    []string{"automation_id", "state_json", "run_id", "updated_at"},
		Remap: map[string]string{
			"automation_id": "automations",
			"run_id":        "automation_runs",
		},
	},
	// per-automation tool grants
	"automation_tool_grants": {
		Class:      Journal,
		NaturalKey: []string{"automation_id", "tool"},
		Where:      "automation_id IN (SELECT id FROM automations WHERE scope = 'personal')",
		Columns:    []string{"automation_id", "tool", "grant_hash", "granted_at"},
		Remap: map[string]string{
			"automation_id": "automations",
		},
	},
	// built-in recipe migration ledger
	"builtin_migrations": {
		Class:      Journal,
		NaturalKey: []string{"builtin_id"},
		Columns:    []string{"builtin_id", "status", "error", "attempts", "updated_at", "first_attempted_at"},
	},
	// Settings the primary publishes in the config record (spec §6.3 "Settings",
	// Task 22). Only the primary writes them, so they never merge.
	// customised prompts
	"prompts": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "template", "version", "language", "updated_at", "customized"},
	},
	// prompt additions
	"prompt_additions": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "prompt_id", "text", "created_at"},
		Denied: []string{
			"proposal_id", // coach_proposals is workbench (Never)
		},
		Fill: map[string]string{
			"proposal_id": "NULL",
		},
	},
	// owner instructions
	"owner_instructions": {
		Class:      Config,
		NaturalKey: []string{"scope"},
		Columns:    []string{"scope", "body", "updated_at"},
	},
	// Inbox folders
	"inbox_folders": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "kind", "parent_id", "slug", "title", "icon", "position", "hidden", "created_at", "updated_at"},
	},
	// Inbox folder revision
	"inbox_folder_state": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "revision"},
	},
	// Inbox folder routes of personal recipes
	"inbox_folder_routes": {
		Class:      Config,
		NaturalKey: []string{"automation_id"},
		Where:      "automation_id IS NULL OR automation_id IN (SELECT id FROM automations WHERE scope = 'personal')",
		Columns:    []string{"automation_id", "folder_id"},
		Remap: map[string]string{
			"automation_id": "automations",
		},
	},
	// the owner's Inbox rules (quiet start §1.1); senders and channels hold
	// the ids of inbox items, each mapped to this host's account
	"inbox_rules": {
		Class:      Config,
		NaturalKey: []string{"rule_key"},
		Account:    &AccountRef{Rules: map[string]string{"senders": "@inbox_rule_ids", "channels": "@inbox_rule_ids"}},
		Columns:    []string{"rule_key", "action", "senders", "channels", "projects", "kinds", "label", "origin", "position", "created_at"},
	},
	// the Inbox setup and the fresh start: the AOH never runs the fresh
	// start and learns its state and moment from the primary
	"inbox_setup": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "state", "words", "revision", "fresh_start", "fresh_start_at", "fresh_start_error", "updated_at"},
	},
	// the owner's profile steers the pipelines
	"user_profile": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Account:    &AccountRef{NamespacedColumns: []string{"slack_user_id", "manager"}, NamespacedEmbedded: []string{"reports", "peers", "starred_channels", "starred_people"}},
		Columns:    []string{"id", "slack_user_id", "role", "team", "responsibilities", "reports", "peers", "manager", "starred_channels", "starred_people", "pain_points", "track_focus", "onboarding_done", "custom_prompt_context", "created_at", "updated_at"},
	},
	// the owner's watch list steers the pipelines; entity_id is a
	// namespaced Slack id ("<account>:<channel or user>"), so it is mapped
	// to this host's account like every other one
	"watch_list": {
		Class:      Config,
		NaturalKey: []string{"entity_type", "entity_id"},
		Account:    &AccountRef{NamespacedColumns: []string{"entity_id"}},
		Columns:    []string{"entity_type", "entity_id", "entity_name", "priority", "created_at"},
	},
	// the owner's exclude list steers the people pipeline
	"people_card_exclusions": {
		Class:      Config,
		NaturalKey: []string{"user_id"},
		Account:    &AccountRef{NamespacedColumns: []string{"user_id"}},
		Columns:    []string{"user_id", "created_at"},
	},
	// the owner's notification choices: per-kind overrides of the catalog
	// defaults, and the single row of global rules (pause, quiet hours,
	// phone mode, reminder lead)
	"notification_routes": {
		Class:      Config,
		NaturalKey: []string{"kind_id"},
		Columns:    []string{"kind_id", "mac", "phone", "updated_at"},
	},
	"notification_settings": {
		Class:      Config,
		NaturalKey: []string{"id"},
		Columns:    []string{"id", "paused_mac", "paused_phone", "quiet_enabled", "quiet_start_min", "quiet_end_min", "phone_mode", "reminder_minutes", "imported_at", "updated_at", "quiet_tz"},
	},
	// Per-host state: each host keeps its own.
	"calendar_accounts": {Class: HostLocal}, // per-host grants (§5.1); no watermark to project
	"email_accounts":    {Class: HostLocal}, // per-host grants (§5.1); watermarks in Projections
	"google_accounts":   {Class: HostLocal}, // per-host grants (§5.1); watermarks in Projections
	"jira_accounts":     {Class: HostLocal}, // per-host grants (§5.1); watermarks in Projections
	"linear_accounts":   {Class: HostLocal}, // per-host grants (§5.1); watermarks in Projections
	"slack_accounts":    {Class: HostLocal}, // per-host grants (§5.1); watermarks in Projections
	"slack_app_setups":  {Class: HostLocal}, // Mac-side app creation state
	"slack_live_status": {Class: HostLocal}, // per-host connector state
	// per-day rollup of this host's llm_calls, imported peer calls included;
	// derived, so shipping it would count the peer's calls twice
	"llm_daily":                 {Class: HostLocal},
	"plan_usage_samples":        {Class: HostLocal}, // meters of this host's own logins
	"plan_usage_status":         {Class: HostLocal}, // meters of this host's own logins
	"db_maintenance":            {Class: HostLocal}, // per-file maintenance state
	"decision_reads":            {Class: HostLocal}, // Desktop marks
	"feedback":                  {Class: HostLocal}, // Desktop marks
	"learn_seen":                {Class: HostLocal}, // Desktop marks
	"user_checkpoints":          {Class: HostLocal}, // the Desktop's last catch-up mark
	"automation_draft_cache":    {Class: HostLocal}, // Desktop draft cache
	"automation_pushes":         {Class: HostLocal}, // the push queue of this Mac's checkouts
	"external_connections":      {Class: HostLocal}, // each host signs its own Quick Connections in (spec §3 mcp(), Task 24)
	"external_connection_tools": {Class: HostLocal}, // each host lists its own Quick Connection tools
	"media_state":               {Class: HostLocal}, // the media phase runs per host
	"ai_local_state":            {Class: HostLocal}, // work waiting for, or failed on, this host's own local model
	"ai_local_outage":           {Class: HostLocal}, // how long this host's own local model is missing
	"ai_local_sent":             {Class: HostLocal}, // calls this host sent to a provider meanwhile
	"module_state":              {Class: HostLocal}, // the Desktop's marks of modules set up or removed
	"meeting_prep_cache":        {Class: HostLocal}, // cache
	// the outbox of notices this host detected, read by this host's own
	// hub and pruned after 7 days; a peer's rows would push them twice
	"notification_events":       {Class: HostLocal},
	"messages_fts":              {Class: HostLocal}, // filled by local triggers on apply
	"prompt_history":            {Class: HostLocal}, // the prompts writer adds its rows as a side effect; the AOH's prompt apply writes its own
	"workspace":                 {Class: HostLocal}, // per-host singleton watermarks; memory_* are primary-only
	"tower_requests":            {Class: HostLocal}, // the tower's own request ledger (spec §6.3 never list)
	"account_purges":            {Class: HostLocal}, // per-host purges of per-host grants (spec §6.3 "Deletions")
	"goose_db_version":          {Class: HostLocal}, // main's migration ledger
	"aoh_goose_db_version":      {Class: HostLocal}, // the AOH's migration ledger (P13)
	"handback_log":              {Class: HostLocal}, // journal machinery: the outgoing log itself
	"handback_applying":         {Class: HostLocal}, // journal machinery: the no-echo marker
	"handback_applied":          {Class: HostLocal}, // journal machinery: applied seq per writer host
	"handback_account_map":      {Class: HostLocal}, // journal machinery: account key → local account
	"handback_row_order":        {Class: HostLocal}, // journal machinery: relay order of owner-state rows
	"handback_ship_state":       {Class: HostLocal}, // journal machinery: highest reserved and shipped seq
	"handback_batches":          {Class: HostLocal}, // journal machinery: packed batch header per seq
	"handback_batch_rows":       {Class: HostLocal}, // journal machinery: packed rows per seq, resent as is
	"handback_skipped":          {Class: HostLocal}, // journal machinery: rows too large for one record
	"handback_apply_skipped":    {Class: HostLocal}, // journal machinery: peer rows Apply did not write
	"handback_ship_saving":      {Class: HostLocal}, // journal machinery: own seqs saved and not marked yet
	"handback_ship_replace":     {Class: HostLocal}, // journal machinery: saved records a void must overwrite
	"handback_watermarks":       {Class: HostLocal}, // journal machinery: safe watermarks and the sticky void (#3122)
	"handback_account_stall":    {Class: HostLocal}, // journal machinery: peer account keys not mapped here
	"handback_account_seen":     {Class: HostLocal}, // journal machinery: hashes of the account keys mapped once
	"handback_host_secret":      {Class: HostLocal}, // journal machinery: this host's secret keying handback_account_seen
	"handback_action_outbox":    {Class: HostLocal}, // this host's owner actions not yet finished (Task 18)
	"handback_batch_directory":  {Class: HostLocal}, // journal machinery: a packed seq's account directory
	"handback_purge_generation": {Class: HostLocal}, // purge machinery: a purged key's next generation, by hash
	"handback_purge_pending":    {Class: HostLocal}, // purge machinery: a purged account's key until the runner's next tick
	"handback_map_rekey":        {Class: HostLocal}, // purge machinery: Verify's re-key guard row
	"handback_purge_relay":      {Class: HostLocal}, // purge machinery: the relay-delete queue (opaque tags)
	"handback_purge_peer":       {Class: HostLocal}, // purge machinery: the peer's purge records handled
	// Never journalled (spec §6.3 never list, AOH-03). The Deny prefixes cover
	// chat_, kb_, ext_, memory_, terminal_, review_, spec_review, watchman_ and
	// workbench_ without a row.
	"projects":                  {Class: Never}, // workbench
	"owner_asks":                {Class: Never}, // workbench asks
	"agent_session_tombstones":  {Class: Never}, // workbench terminal ledger
	"agent_log_events":          {Class: Never}, // agent analytics
	"agent_log_files":           {Class: Never}, // agent analytics
	"agent_log_sessions":        {Class: Never}, // agent analytics
	"coach_proposals":           {Class: Never}, // agent coach, workbench
	"instruction_chat_lines":    {Class: Never}, // chat state; chat stays on the primary (P7)
	"instruction_suggestions":   {Class: Never}, // coach state, workbench
	"permission_requests":       {Class: Never}, // workbench hook prompts
	"instruction_chat_outcomes": {Class: Never}, // chat state, as instruction_chat_lines (P7)
	"session_decisions":         {Class: Never}, // workbench session journal
	"session_claims":            {Class: Never}, // agent bus, workbench sessions
	"session_wakes":             {Class: Never}, // agent bus, workbench sessions
	"channel_posts":             {Class: Never}, // agent bus, workbench sessions
	"channel_cursors":           {Class: Never}, // agent bus, workbench sessions
	"orchestrator_now":          {Class: Never}, // Watchman orchestrator, workbench
	"orchestrator_turns":        {Class: Never}, // Watchman orchestrator chat
	"orchestrator_undo":         {Class: Never}, // Watchman orchestrator chat
	"orchestrator_answers":      {Class: Never}, // Watchman orchestrator, workbench asks
	"account_secrets":           {Class: Never}, // sealed sign-ins: the key stays on the Mac
	"browser_grants":            {Class: Never}, // agent browser, workbench sessions
	"browser_logins":            {Class: Never}, // agent browser saved cookies: private
	"browser_sign_ins":          {Class: Never}, // agent browser sign-in asks
	"browser_audit":             {Class: Never}, // agent browser ledger
	"agent_browser_settings":    {Class: Never}, // agent browser in chats: the browser and its chats stay on the Mac
	"session_messages":          {Class: Never}, // workbench sessions
	"session_outside_touches":   {Class: Never}, // workbench sessions
	"project_comments":          {Class: Never}, // board-only projects (PROJ-01)
	"project_sources":           {Class: Never}, // board-only projects (PROJ-01)
	"project_target_images":     {Class: Never}, // board-only projects; absolute local paths
	"doc_links":                 {Class: Never}, // knowledge links
	"meeting_transcripts":       {Class: Never}, // transcripts, audio paths and chapters (MEETPRIV)
	"pending_transcripts":       {Class: Never}, // transcripts (MEETPRIV)
	"transcripts_fts":           {Class: Never}, // transcript search index (MEETPRIV)
	"transcripts_prefix_fts":    {Class: Never}, // transcript word index, private recordings included (MEETPRIV)
	"voice_imports":             {Class: Never}, // voice prints (MEETPRIV)
	"voice_label_queue":         {Class: Never}, // voice prints (MEETPRIV)
	"voice_prints":              {Class: Never}, // voice prints (MEETPRIV)
	"voice_samples":             {Class: Never}, // voice prints (MEETPRIV)
	"owner_presence":            {Class: Never}, // Desktop singleton
	"situations":                {Class: Never}, // retired Dashboard (read-only history)
	"situation_signals":         {Class: Never}, // retired Dashboard (read-only history)
	"skill_pack_overlays":       {Class: Never}, // workbench skill overlays
	"tool_trust":                {Class: Never}, // the owner's tool trust stays on the Mac
}
