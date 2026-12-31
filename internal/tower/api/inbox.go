package api

import "encoding/json"

// FeedVersion is Feed.V: the feed document's shape. It moves only when a
// change is not additive.
const FeedVersion = 1

// FeedRequest asks for the Inbox feed (inbox.feed). Every stamp the feed
// carries is UTC and every displayed time is the client's to format; TZ is
// the client's zone only for the day each card's Group is read against.
type FeedRequest struct {
	// Folder narrows the cards to one folder; every folder is still sent.
	Folder *int64 `json:"folder,omitempty"`
	// Limit caps the cards (the phone sends 300; 0 = none): the waiting
	// cards first, then today's, then the earlier ones, each newest first;
	// the cut counted per folder in Feed.More. A waiting card is never cut
	// while a card that does not wait is kept.
	Limit int `json:"limit,omitempty"`
	// EarlierLimit caps the earlier cards (Card.Group "earlier") before
	// Limit counts the cards (0 = none): the newest EarlierLimit stay, the
	// rest are counted in Feed.More with Group "earlier". The Mac and the
	// phone send 0 and fold on the client.
	EarlierLimit int `json:"earlier_limit,omitempty"`
	// Clip clips each card's body to 16 KB on a rune boundary.
	Clip bool `json:"clip,omitempty"`
	// OmitMacOnly leaves out the cards only the Mac has a pane for
	// (Watchman's morning journal) before Limit and More count the cards:
	// the hub's phone feed sets it.
	OmitMacOnly bool `json:"omit_mac_only,omitempty"`
	// Day is a Morning brief day ("2006-01-02") the client has open (a
	// route to an older, read day): it is listed in the root while it has a
	// briefing or a day plan, as today's and the unread days are. "" = none.
	Day string `json:"day,omitempty"`
	// TZ is the client's zone (an IANA name such as "Europe/Berlin"): the
	// day Card.Group calls today. "" or a name the tower does not know =
	// the tower's own zone.
	TZ string `json:"tz,omitempty"`
	// HistoryBefore ("2006-01-02") asks for the brief card's next History
	// page (LegacySection.HistoryMore): the days strictly before it. "" =
	// the first page, the days before the root brief card's own.
	HistoryBefore string `json:"history_before,omitempty"`
	// FoldedLimit caps the rows of the folded card (Card.Group "folded"):
	// the newest FoldedLimit, 200 when it is 0. Feed.Folded is the full
	// count.
	FoldedLimit int `json:"folded_limit,omitempty"`
}

// Feed is the Inbox as one read-only snapshot: every folder with its counts
// and the cards in list order (folders in pre-order, each folder's cards in
// its own order).
type Feed struct {
	V int `json:"v"`
	// BuiltAt is when the feed was built (RFC 3339 UTC).
	BuiltAt string   `json:"built_at"`
	Folders []Folder `json:"folders"`
	Cards   []Card   `json:"cards"`
	// More counts, per folder and group, the cards Limit and the earlier
	// fold left out: a folder appears at most once per FolderMore.Group
	// (the fold's "earlier" entries first, then Limit's ""), so a reader
	// sums a folder's entries.
	More []FolderMore `json:"more,omitempty"`
	// Setup is where the Inbox setup and the one-time fresh start stand.
	// Absent from a tower that predates it: then nothing is offered.
	Setup *FeedSetup `json:"setup,omitempty"`
	// Folded is how many open items the owner's rules fold, past the rows
	// the folded card carries too; 0 while Waiting for me is turned off.
	Folded int `json:"folded,omitempty"`
}

// FeedSetup is the Inbox setup as the screens read it (inbox_setup).
type FeedSetup struct {
	// State is new (not set up), rules or skipped.
	State string `json:"state"`
	// FreshStart is none, pending or done; FreshStartAt the moment it ran
	// (Unix seconds, 0 = never) and FreshStartError why its last try failed.
	FreshStart      string `json:"fresh_start"`
	FreshStartAt    int64  `json:"fresh_start_at,omitempty" swift:"zero"`
	FreshStartError string `json:"fresh_start_error,omitempty" swift:"zero"`
	// Waiting is how many items wait on the owner, every one counted (no
	// limit), approvals and folded items left out; 0 while Waiting for me is
	// turned off.
	Waiting int `json:"waiting"`
}

// FolderKind is a folder's kind: the one root, the one Needs approval, or
// one of the owner's.
type FolderKind string

// The folder kinds.
const (
	FolderRoot      FolderKind = "root"
	FolderApprovals FolderKind = "approvals"
	FolderOwner     FolderKind = "owner"
)

// EnumValues lists every FolderKind.
func (FolderKind) EnumValues() []string { return []string{"root", "approvals", "owner"} }

// Folder is one folder of the Inbox menu.
type Folder struct {
	ID    int64      `json:"id"`
	Kind  FolderKind `json:"kind"`
	Slug  string     `json:"slug"`
	Title string     `json:"title"`
	// Icon is an SF Symbol name; "" draws the default folder icon.
	Icon string `json:"icon"`
	// ParentID is nil only for the root.
	ParentID *int64 `json:"parent_id,omitempty"`
	Position int    `json:"position"`
	// Hidden is the effective value, not the row's own flag: set when the
	// folder or one of its ancestors is hidden. Such a folder leaves the menu
	// (unless the owner shows hidden folders) and the badge; which ancestor
	// hid it is found by walking parent_id.
	Hidden bool `json:"hidden"`
	// OwnHidden is the folder's own flag: set where the owner hid this
	// folder itself, whatever its ancestors are (the Mac's Show Hidden
	// Folders draws each such folder as hidden).
	OwnHidden bool `json:"own_hidden"`
	// Count is the folder's own count (not its children's).
	Count int `json:"count"`
	// Waiting is the part of Count that waits on the owner.
	Waiting int `json:"waiting"`
	// WaitingOlder is the part of Waiting whose rows are older than 7 × 24 h
	// at the read: the folder's cards' Card.WaitingOlder summed, as Waiting
	// sums their Waiting. Omitted when 0; a tower that predates it reads as
	// nothing older.
	WaitingOlder int `json:"waiting_older,omitempty" swift:"zero"`
}

// FolderMore is how many of a folder's cards FeedRequest.Limit (or
// FeedRequest.EarlierLimit's fold) left out; one entry per folder per
// Group.
type FolderMore struct {
	FolderID int64 `json:"folder_id"`
	Count    int   `json:"count"`
	// Group is "" for Limit's cut and "earlier" for EarlierLimit's fold.
	// Omitted when "" (swift:"zero": a payload without it decodes as "").
	Group string `json:"group,omitempty" swift:"zero"`
	// Waiting is the cut cards' Card.Waiting summed: rows, not cards, the
	// unit of Folder.Waiting, so the kept cards' Waiting plus it is the
	// folder's Waiting ("N more waiting"). Omitted when 0.
	Waiting int `json:"waiting,omitempty" swift:"zero"`
	// WaitingOlder is the part of Waiting the cut cards held as older rows
	// (their Card.WaitingOlder summed). Omitted when 0.
	WaitingOlder int `json:"waiting_older,omitempty" swift:"zero"`
}

// CardKind is what a card shows.
type CardKind string

// The card kinds.
const (
	CardArtifact       CardKind = "artifact"
	CardApprovalNative CardKind = "approval_native"
	CardReminder       CardKind = "reminder"
	CardNotice         CardKind = "notice"
	CardLegacy         CardKind = "legacy"
)

// EnumValues lists every CardKind.
func (CardKind) EnumValues() []string {
	return []string{"artifact", "approval_native", "reminder", "notice", "legacy"}
}

// CardGroup is the part of a list a card is drawn in (Card.Group).
type CardGroup string

// The card groups, in root order.
const (
	// GroupWaiting: the card waits on the owner (Card.Waiting > 0).
	GroupWaiting CardGroup = "waiting"
	// GroupToday: nothing waits and its Stamp falls on the client's today.
	GroupToday CardGroup = "today"
	// GroupEarlier: everything else (an older, a later or an unreadable
	// Stamp).
	GroupEarlier CardGroup = "earlier"
	// GroupFolded: the one card of the items the owner's rules fold, last in
	// the root. It waits for nothing and is never unread.
	GroupFolded CardGroup = "folded"
)

// EnumValues lists every CardGroup.
func (CardGroup) EnumValues() []string { return []string{"waiting", "today", "earlier", "folded"} }

// Card is one entry of a folder's list.
type Card struct {
	// ID is typed so that ids never collide: o<output>, a<action>,
	// r<reminder>, n<built-in move>, brief-<date>, tracks, ideas,
	// thread-briefs, messages.
	ID       string   `json:"id"`
	FolderID int64    `json:"folder_id"`
	CardKind CardKind `json:"card_kind"`
	Title    string   `json:"title"`
	// SourceLine is where the card came from, with no time: the screen
	// models append the time from Stamp in the client's zone.
	SourceLine string `json:"source_line"`
	// Preview is the body as one line of plain text, clipped.
	Preview string `json:"preview"`
	// Stamp is the card's time (RFC 3339 UTC): a living card's last write,
	// else its creation.
	Stamp  string `json:"stamp"`
	Living bool   `json:"living"`
	Unread bool   `json:"unread"`
	// Priority is high, medium or low.
	Priority string `json:"priority"`
	// Pinned is set on a card listed before the timed ones (Waiting for me
	// while it has rows that wait on the owner).
	Pinned bool `json:"pinned"`
	// Waiting is the card's share of its folder's Waiting: 1 for an open
	// approval or a due reminder, an artifact's rows whose record waits on
	// the owner, 0 for every other card. The folder's cards sum to it.
	// Omitted when 0; swift:"zero" keeps it non-optional in Swift with a
	// missing key read as 0, so a card from a tower that predates it decodes.
	Waiting int `json:"waiting,omitempty" swift:"zero"`
	// WaitingOlder is the part of Waiting whose rows are older than 7 × 24 h
	// at the read: an approval's or a reminder's whole Waiting when its
	// stamp (created_at, remind_at) is, an artifact's waiting rows whose
	// RefFacts.Older is set. Never more than Waiting; omitted when 0.
	WaitingOlder int `json:"waiting_older,omitempty" swift:"zero"`
	// Group is where the card is drawn: waiting while Waiting > 0, else
	// today when its Stamp falls on the client's today (FeedRequest.TZ),
	// else earlier. Tolerant as Waiting is: a missing key decodes as ""
	// (Swift .unknown("")).
	Group      CardGroup       `json:"group,omitempty" swift:"zero"`
	Automation *CardAutomation `json:"automation,omitempty"`
	// Blocks is the stored block document, or "" for a markdown card.
	Blocks string `json:"blocks"`
	Body   string `json:"body"`
	// BodyClipped is set when FeedRequest.Clip cut Body.
	BodyClipped bool `json:"body_clipped"`
	// Link is the card's own link (automation_outputs.link), the Mac's
	// common-row Open; "" for none and for every card that is not an
	// artifact.
	Link string `json:"link"`
	// ContentHash is the version drawn (an output's content hash, a native
	// approval's args SHA-256): every guarded write carries it back.
	ContentHash string `json:"content_hash"`
	// Unwritten: Blocks and Body are the shipped Waiting for me card as its
	// next run will write it, because the stored one lacks an item it should
	// list. It has no Done and Dismiss of its own until then: they would
	// close the stored card, and this one would come straight back.
	Unwritten bool         `json:"unwritten,omitempty"`
	Actions   []CardAction `json:"actions"`
	RefFacts  []RefFacts   `json:"ref_facts"`
	// Approval is set on approval cards only.
	Approval *Approval `json:"approval,omitempty"`
	// Legacy is set on legacy cards only.
	Legacy *LegacySection `json:"legacy,omitempty"`
	// ApprovalGroup is set on an open (pending or failed) proposal of one
	// external agent's personal targets (`watchtower mcp --targets`): the
	// cards of one group share its Key, and the Mac's Approve all sends
	// their ids in one approve_all. Omitted on every other card.
	ApprovalGroup *ApprovalGroup `json:"approval_group,omitempty"`
}

// ApprovalGroup is the group of an external agent's proposals a card
// belongs to.
type ApprovalGroup struct {
	// Key is the agent's connection id (agent_actions.context_id of an
	// mcp_targets row): one `watchtower mcp --targets` process.
	Key string `json:"key"`
	// Client is the MCP client's name the proposals carry ("Claude Code"),
	// for the group's header only — never part of a key or a check; "" when
	// the client sent none.
	Client string `json:"client"`
}

// CardAutomation is the automation behind an artifact card.
type CardAutomation struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	BuiltinID string `json:"builtin_id"`
	RunID     int64  `json:"run_id"`
	// Inputs is the recipe's start form (automations.inputs_json, the
	// array of fields, #2683): Run Now opens it and sends the values as
	// ActParams.Input. Absent for a recipe without a form.
	Inputs json.RawMessage `json:"inputs,omitempty"`
}

// ActionState is how a card's button draws.
type ActionState string

// The action states.
const (
	ActionEnabled  ActionState = "enabled"
	ActionDisabled ActionState = "disabled"
	ActionPressed  ActionState = "pressed"
	ActionMacOnly  ActionState = "mac_only"
)

// EnumValues lists every ActionState.
func (ActionState) EnumValues() []string {
	return []string{"enabled", "disabled", "pressed", "mac_only"}
}

// CardAction is one button of a card.
type CardAction struct {
	// Index is the press address: the position in the card's flattened
	// action list (its own actions, then its blocks' in document order).
	Index int    `json:"index"`
	Kind  string `json:"kind"`
	// Label is the label the Mac draws ("Sent — run #N" on a pressed Reply).
	Label string      `json:"label"`
	State ActionState `json:"state"`
	// Detail is the button's own state where State is coarser: a Reply's
	// (ready, sent, needs_confirmation, off, unreadable, removed) or a
	// target's (idle, waiting, creating, stuck, failed, created); "" for
	// the other kinds.
	Detail string `json:"detail"`
	// Note is the line the Mac draws with it: a Reply's caption ("Needs
	// confirmation", "Off", …) or a failed target's message; "" for none.
	Note string `json:"note"`
	// Until is when Detail stops holding by time alone (RFC 3339 UTC): a
	// creating target reads as stuck from then on, with no write to wake a
	// watch, so a client compares it with its own clock; "" otherwise.
	Until string `json:"until"`
}

// RefKind is the kind of record a list row's ref points at.
type RefKind string

// The ref kinds.
const (
	RefInboxItem RefKind = "inbox_item"
	RefTrack     RefKind = "track"
	RefIdea      RefKind = "idea"
	RefReminder  RefKind = "reminder"
	RefAction    RefKind = "action"
	RefPlanItem  RefKind = "plan_item"
)

// EnumValues lists every RefKind.
func (RefKind) EnumValues() []string {
	return []string{"inbox_item", "track", "idea", "reminder", "action", "plan_item"}
}

// RefFacts is what a row's record is now.
type RefFacts struct {
	Kind RefKind `json:"kind"`
	ID   int64   `json:"id"`
	// Open: the row is drawn. Waits: it waits on the owner (counted): an
	// item a rule folds is open and does not wait.
	Open  bool `json:"open"`
	Waits bool `json:"waits"`
	// Reply: the record can be replied to; ReplyWaiting: a reply proposal
	// for it is open.
	Reply        bool   `json:"reply"`
	ReplyWaiting bool   `json:"reply_waiting"`
	Link         string `json:"link"`
	// The facts the Mac's row buttons read (InboxRowActionsContent.Kind);
	// "", false or 0 on the other kinds. TriggerType is an inbox item's
	// trigger (its Open in … label); Custom a custom track (Delete… and Go to
	// Target in place of Make a Task) and LinkedTargetID its target; IdeaKind
	// (idea, note, decision) and IdeaStatus an idea's (ideaButtons).
	TriggerType    string `json:"trigger_type"`
	Custom         bool   `json:"custom"`
	LinkedTargetID int64  `json:"linked_target_id"`
	IdeaKind       string `json:"idea_kind"`
	IdeaStatus     string `json:"idea_status"`
	// The row's own words from the block document (a waiting thread row's
	// "Colleague A · #release-acme" and its first line); "" for the
	// Messages card's items and for an older payload.
	Title    string `json:"title,omitempty" swift:"zero"`
	Subtitle string `json:"subtitle,omitempty" swift:"zero"`
	// Stamp is the record's own time (RFC 3339 UTC): an inbox item's
	// message time (its last news), an action's created_at, a reminder's
	// remind_at, a track's or an idea's updated_at (as the Ideas card stamps it); "" when the
	// record is gone or has none (a plan item).
	Stamp string `json:"stamp,omitempty" swift:"zero"`
	// Older: Stamp is more than 7 × 24 h before the read (false when Stamp
	// is "").
	Older bool `json:"older,omitempty" swift:"zero"`
	// Top: the owner's rules raise this inbox item: it comes first among
	// the messages.
	Top bool `json:"top,omitempty"`
}

// Approval is an approval card's proposal.
type Approval struct {
	Tool string `json:"tool"`
	// ToolClass is Tool's neutral class from the harness registry
	// ("connector_call", …), "" for a tool with no class. This tower always
	// sends it; only an older tower leaves it out, and a reader then falls
	// back to the bundled tool_classes and fails closed without them.
	ToolClass  *string `json:"tool_class"`
	Title      string  `json:"title"`
	Summary    string  `json:"summary"`
	ArgsSHA256 string  `json:"args_sha256"`
	Status     string  `json:"status"`
	Error      string  `json:"error"`
	Proposer   string  `json:"proposer"`
	Reason     string  `json:"reason"`
	// EditOnMac is set for a tool whose args the Mac's Edit… changes.
	EditOnMac bool `json:"edit_on_mac"`
	// Recipient is a send_slack_message draft's addressee label
	// ("#release-acme", "Colleague A"); "" for every other tool and for a
	// draft whose addressee does not resolve to one place (only workspace
	// candidates, no recipient). Never a user id.
	Recipient string `json:"recipient,omitempty" swift:"zero"`
	// Target is an Inbox target button's state on its newest proposal (a
	// create_target row of an automation_output context): the
	// CardAction.Detail values of a target (idle, waiting, creating, stuck,
	// failed, created); "" on any other row. The Mac draws it in place of
	// the decision row (AgentActionCardView.targetRow): stuck, or failed on
	// a row that is not itself failed, offers Try again; creating shows
	// progress; anything else keeps the decision row.
	Target     string `json:"target"`
	TargetNote string `json:"target_note"`
	// TargetUntil is when a creating Target reads as stuck (RFC 3339 UTC),
	// as CardAction.Until; "" otherwise.
	TargetUntil string `json:"target_until"`
	// Superseded: an older proposal of an Inbox button whose newest row is
	// another one; it offers no Retry (the CLI refuses it).
	Superseded bool `json:"superseded"`
	// Disclosure is the title of the recipe disclosure a save_automation
	// past pending draws ("Show the whole recipe (N lines)", "Show
	// changes", "No change to the recipe text"); "" for none.
	Disclosure string `json:"disclosure"`
	// RecipeText is a new recipe's whole text behind the disclosure; ""
	// for an edit.
	RecipeText string `json:"recipe_text"`
	// Diff is an edit's line diff against the saved recipe; empty for a
	// new recipe and for an unchanged one.
	Diff []DiffLine `json:"diff"`
	// RecipeClipped is set when FeedRequest.Clip cut RecipeText or Diff to
	// ClipBytes.
	RecipeClipped bool `json:"recipe_clipped"`
	// ArgsDisplay is the proposal's args as the shared approval card draws
	// them off the Mac (tools.ArgsDisplay: indented, cut at 4000
	// characters), so the phone Inbox shows the same per-tool body as the
	// phone chat (mobile Inbox spec §12.1). ArgsComplete is false when it
	// was cut. The approve digest stays ArgsSHA256, over the stored bytes.
	// Optional on the wire (omitempty): a record from an older hub has
	// none, and the phone then draws the summary.
	ArgsDisplay  string `json:"args_display,omitempty"`
	ArgsComplete bool   `json:"args_complete,omitempty"`
	// External is the tool's external flag (it writes outside Watchtower).
	External bool `json:"external,omitempty"`
	// NeedsWorkspace is set on a Slack send still waiting for the
	// workspace to send from, decided from the whole stored args
	// (tools.SlackSendNeedsWorkspace): the phone offers no Approve even
	// when its display args were clipped. Additive and optional on the wire.
	NeedsWorkspace bool `json:"needs_workspace,omitempty"`
	// ActionID is the proposal's agent_actions id on the needs-approval
	// recipe's artifact (o<id>) that carries it: the card an approval act
	// names is a<ActionID>, since the tower decides only a<id> cards. 0
	// (omitted) on a native card, whose own id is a<id>, and from an older
	// tower; a client then draws no decision on a recipe's card.
	ActionID int64 `json:"action_id,omitempty"`
	// RuleSaved and RuleError are an Allow always press's outcome on a
	// chat's built-in call (builtin_tool_call, #2595): the rule was saved,
	// or why it was not (the call was allowed once). Both zero on any
	// other row; additive and optional on the wire.
	RuleSaved bool   `json:"rule_saved,omitempty"`
	RuleError string `json:"rule_error,omitempty"`
	// Surface is the chat surface that proposed the row ("watchman" for the
	// goal chat); the card's retry note names the chat by it. Omitted when
	// "": an older tower sends none, and the phone then names the chat by the
	// tool.
	Surface string `json:"surface,omitempty"`
}

// DiffKind is one diff line's kind.
type DiffKind string

// The diff line kinds.
const (
	DiffSame    DiffKind = "same"
	DiffAdded   DiffKind = "added"
	DiffRemoved DiffKind = "removed"
)

// EnumValues lists every DiffKind.
func (DiffKind) EnumValues() []string { return []string{"same", "added", "removed"} }

// DiffLine is one line of a recipe diff (OwnerAskSnapshotDiff.Line).
type DiffLine struct {
	Kind DiffKind `json:"kind"`
	Text string   `json:"text"`
}

// LegacyKind is a legacy root entry's kind.
type LegacyKind string

// The legacy kinds.
const (
	LegacyMorningBrief LegacyKind = "morning_brief"
	LegacyTracks       LegacyKind = "tracks"
	LegacyIdeas        LegacyKind = "ideas"
	LegacyThreadBriefs LegacyKind = "thread_briefs"
	LegacyMessages     LegacyKind = "messages"
	// LegacyWatchman is Watchman's morning journal: no items, the journal
	// is its own pane.
	LegacyWatchman LegacyKind = "watchman"
)

// EnumValues lists every LegacyKind.
func (LegacyKind) EnumValues() []string {
	return []string{"morning_brief", "tracks", "ideas", "thread_briefs", "messages", "watchman"}
}

// LegacySection is a legacy root entry's list.
type LegacySection struct {
	Kind  LegacyKind   `json:"kind"`
	Items []LegacyItem `json:"items"`
	// Attention is a Morning brief day's attention list (the briefing's
	// attention items, in order); empty for the other kinds.
	Attention []LegacyAttention `json:"attention"`
	// History is the root brief card's past days, newest first, at most
	// 30 (a page: FeedRequest.HistoryBefore), never the card's own date;
	// empty on every other card. A missing key decodes as empty.
	History []BriefDay `json:"history"`
	// HistoryMore is set while a page older than History exists
	// ("Older…"). A missing key decodes as false.
	HistoryMore bool `json:"history_more,omitempty" swift:"zero"`
	// DayTitle is a Morning brief day card's own day in one line, the
	// title its BriefDay carries in History once the day is past ("3
	// meetings · 1 urgent", "Your day"); "" on every other card. Today's
	// says what Short does: "3 things for today", "Nothing urgent today",
	// "Nothing due today". Omitted when "" (swift:"zero": a payload without
	// it decodes as "").
	DayTitle string `json:"day_title,omitempty" swift:"zero"`
	// Short is a Morning brief day card's short brief; nil on every other
	// card, on a day without a readable brief, while no account names the
	// owner, and from an older tower: the client then draws Items and
	// Attention as before.
	Short *ShortBrief `json:"short,omitempty"`
}

// ShortBrief is a brief's few lines of the owner's own
// (docs/superpowers/specs/2026-12-30-short-brief-design.md). Go decides all
// of it; the clients only draw it.
type ShortBrief struct {
	// Lines are at most three, in the order they are drawn.
	Lines []BriefLine `json:"lines"`
	// Waiting is the number in the sentence nothing_due: what waits in the
	// Inbox. 0 = the sentence names no number.
	Waiting int `json:"waiting,omitempty" swift:"zero"`
	// Sentence is what is said when today has no lines; "" = nothing is.
	Sentence BriefSentence `json:"sentence,omitempty" swift:"zero"`
	// RestOpen: the full brief ("What else happened") starts open.
	RestOpen bool `json:"rest_open,omitempty" swift:"zero"`
}

// BriefSentence is the sentence of a brief without lines.
type BriefSentence string

const (
	// BriefNothingUrgent: "Nothing of yours is urgent today".
	BriefNothingUrgent BriefSentence = "nothing_urgent"
	// BriefNothingDue: "Nothing is due today.", and with ShortBrief.Waiting
	// how many wait in the Inbox.
	BriefNothingDue BriefSentence = "nothing_due"
)

// EnumValues lists every BriefSentence.
func (BriefSentence) EnumValues() []string { return []string{"nothing_urgent", "nothing_due"} }

// BriefLine is one line of the short brief: a record, why it matters and
// its one button.
type BriefLine struct {
	Title string `json:"title"`
	// Reason is why it is here. A meeting's is without its hour, which the
	// client adds from Start in its own zone.
	Reason string `json:"reason"`
	// Action is the line's button; "" (or one the client does not know) = a
	// line without a button.
	Action  BriefAction  `json:"action,omitempty" swift:"zero"`
	RefKind BriefRefKind `json:"ref_kind"`
	// RefID is the record's id: a number, an issue's key, or an event's id.
	RefID string `json:"ref_id"`
	// Link is an issue's page.
	Link string `json:"link,omitempty" swift:"zero"`
	// Detail is a target's text and intent, clipped: what the phone's Open
	// shows in place.
	Detail string `json:"detail,omitempty" swift:"zero"`
	// Due is a target's or an issue's due date (yyyy-MM-dd, the client's day).
	Due string `json:"due,omitempty" swift:"zero"`
	// Start is a meeting's start, RFC 3339 UTC. The line leaves then, so the
	// client reads the feed again at that time.
	Start string `json:"start,omitempty" swift:"zero"`
}

// BriefAction is a brief line's button.
type BriefAction string

const (
	// BriefReply opens the Reply of an inbox item.
	BriefReply BriefAction = "reply"
	// BriefPrepare opens a meeting with its preparation.
	BriefPrepare BriefAction = "prepare"
	// BriefOpen opens the record.
	BriefOpen BriefAction = "open"
)

// EnumValues lists every BriefAction.
func (BriefAction) EnumValues() []string { return []string{"reply", "prepare", "open"} }

// BriefRefKind is the kind of a brief line's record.
type BriefRefKind string

const (
	BriefInboxItem BriefRefKind = "inbox_item"
	BriefTarget    BriefRefKind = "target"
	// BriefTrack is a thread (Track my threads).
	BriefTrack BriefRefKind = "track"
	// BriefIssue is a Jira or a Linear issue.
	BriefIssue BriefRefKind = "issue"
	// BriefEvent is a calendar event (calendar_events.id).
	BriefEvent BriefRefKind = "event"
	// BriefWorkbench is a workbench (projects.id).
	BriefWorkbench BriefRefKind = "workbench"
)

// EnumValues lists every BriefRefKind.
func (BriefRefKind) EnumValues() []string {
	return []string{"inbox_item", "target", "track", "issue", "event", "workbench"}
}

// BriefDay is one past day of the brief card's History: it opens through
// FeedRequest.Day.
type BriefDay struct {
	Date string `json:"date"`
	// Stamp is the day's briefing time (else its plan's, else the date's
	// first instant in the client's zone), UTC.
	Stamp  string `json:"stamp"`
	Unread bool   `json:"unread"`
	// Title is the day's one-line summary, "3 meetings · 1 urgent" (the
	// plan's time blocks, the high attention items), or "Your day".
	Title string `json:"title"`
}

// LegacyAttention is one attention item of a Morning brief (the briefing's
// AttentionItem).
type LegacyAttention struct {
	Text       string `json:"text"`
	Reason     string `json:"reason"`
	Priority   string `json:"priority"`
	SourceType string `json:"source_type"`
	SourceID   string `json:"source_id"`
}

// LegacyItem is one row of a legacy entry, with the words the Mac's list
// row draws (InboxListRow.content).
type LegacyItem struct {
	RefKind RefKind `json:"ref_kind"`
	ID      int64   `json:"id"`
	Title   string  `json:"title"`
	// Subtitle is the row's source line without its time (the screen
	// models add it from Stamp).
	Subtitle string `json:"subtitle"`
	// Preview is the row's second line ("2 new", an idea's essence, a
	// message's why-it-matters).
	Preview string `json:"preview"`
	// Stamp is the row's time (a plan item's start; "" for a backlog item).
	Stamp string `json:"stamp"`
	// End is a plan item's end (RFC 3339 UTC; "" when it has none): the Mac
	// draws a time block as its start–end range.
	End    string `json:"end"`
	Unread bool   `json:"unread"`
	// High: the row is high priority.
	High    bool `json:"high"`
	Stopped bool `json:"stopped"`
	// Done: a plan item is done.
	Done bool `json:"done"`
	// Date is a Morning brief's day (yyyy-MM-dd); "" otherwise.
	Date string `json:"date"`
	// Rule is the label of the rule that folds the item (the folded card's
	// rows only).
	Rule string `json:"rule,omitempty"`
	// Older: a track, an idea or a decision with nothing new since the
	// one-time clearing of the Inbox (inbox_setup.fresh_start_at). Such rows
	// come last, are never Unread and are in no count.
	Older bool `json:"older,omitempty" swift:"zero"`
}

// WatchRequest opens a watch (inbox.watch): the call answers ok, then the
// socket streams ChangedEvent frames until the client closes it.
type WatchRequest struct{}

// WatchResponse answers a watch request.
type WatchResponse struct{}

// ActVerb is what inbox.act does to its target.
type ActVerb string

// The act verbs.
const (
	ActRead         ActVerb = "read"
	ActDone         ActVerb = "done"
	ActDismiss      ActVerb = "dismiss"
	ActPress        ActVerb = "press"
	ActRunNow       ActVerb = "run_now"
	ActRef          ActVerb = "ref"
	ActReplyPropose ActVerb = "reply_propose"
	ActApproval     ActVerb = "approval"
)

// EnumValues lists every ActVerb.
func (ActVerb) EnumValues() []string {
	return []string{"read", "done", "dismiss", "press", "run_now", "ref", "reply_propose", "approval"}
}

// RefVerb is what a ref act does to its record.
type RefVerb string

// The ref verbs.
const (
	RefResolve  RefVerb = "resolve"
	RefDismiss  RefVerb = "dismiss"
	RefSnooze   RefVerb = "snooze"
	RefDone     RefVerb = "done"
	RefStop     RefVerb = "stop"
	RefRestore  RefVerb = "restore"
	RefMakeTask RefVerb = "make_task"
	RefApprove  RefVerb = "approve"
	RefReject   RefVerb = "reject"
	RefNotNow   RefVerb = "not_now"
	RefCheck    RefVerb = "check"
	RefUncheck  RefVerb = "uncheck"
)

// EnumValues lists every RefVerb.
func (RefVerb) EnumValues() []string {
	return []string{"resolve", "dismiss", "snooze", "done", "stop", "restore", "make_task",
		"approve", "reject", "not_now", "check", "uncheck"}
}

// ApprovalVerb is what an approval act does.
type ApprovalVerb string

// The approval verbs.
const (
	ApprovalApprove ApprovalVerb = "approve"
	ApprovalReject  ApprovalVerb = "reject"
	ApprovalRetry   ApprovalVerb = "retry"
	ApprovalDismiss ApprovalVerb = "dismiss"
	// ApprovalApproveAll approves and applies one agent's proposals
	// (ActParams.Items, one ApprovalGroup) oldest first; the act's target is
	// one of them (a<id>).
	ApprovalApproveAll ApprovalVerb = "approve_all"
)

// EnumValues lists every ApprovalVerb.
func (ApprovalVerb) EnumValues() []string {
	return []string{"approve", "reject", "retry", "dismiss", "approve_all"}
}

// ApproveAllItem is one proposal of an approve_all: its agent_actions id and
// the SHA-256 of the args its card drew (Approval.ArgsSHA256).
type ApproveAllItem struct {
	ID         int64  `json:"id"`
	ArgsSHA256 string `json:"args_sha256"`
}

// ApproveAllResult is one proposal's outcome in an approve_all: status
// applied, failed or applying (its tool still running, or run in the
// background over the hub), with the row's error or the refusal's sentence
// when failed.
type ApproveAllResult struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// ActRequest is one Inbox write (inbox.act).
type ActRequest struct {
	WriteParams
	// Target is a card id (Card.ID).
	Target string    `json:"target"`
	Verb   ActVerb   `json:"verb"`
	Params ActParams `json:"params"`
}

// ActParams are a verb's parameters; each verb reads its own.
type ActParams struct {
	ContentHash string `json:"content_hash,omitempty"`
	Index       *int   `json:"index,omitempty"`
	// ActionKind is a pressed button's kind as drawn (CardAction.Kind:
	// "reply" or "target"): the hub grant a press needs is decided from it,
	// and a press whose button is another kind is refused changed.
	ActionKind string  `json:"action_kind,omitempty"`
	Text       string  `json:"text,omitempty"`
	RefKind    RefKind `json:"ref_kind,omitempty"`
	RefID      int64   `json:"ref_id,omitempty"`
	RefVerb    RefVerb `json:"ref_verb,omitempty"`
	// EventID is the track event a track's make_task applies (ref_id is
	// the track, as for every track verb).
	EventID      int64           `json:"event_id,omitempty"`
	Until        string          `json:"until,omitempty"`
	ApprovalVerb ApprovalVerb    `json:"approval_verb,omitempty"`
	ArgsSHA256   string          `json:"args_sha256,omitempty"`
	Patch        json.RawMessage `json:"patch,omitempty"`
	// Always is an approve's Allow always on a chat's built-in call
	// (#2595): the rule its card offers is saved with the approval
	// (Registry.ApproveSeenAlways). Refused on any other verb and on a row
	// whose card offers no rule.
	Always bool `json:"always,omitempty"`
	// Input is a run_now's start form values (a JSON object, #2683),
	// checked as `automations run --input` checks them. Absent: the form's
	// defaults, or refused when a required field has none (D12).
	Input json.RawMessage `json:"input,omitempty"`
	// Items are approve_all's proposals, each with the args digest its card
	// drew; refused on any other verb.
	Items []ApproveAllItem `json:"items,omitempty"`
}

// ActResult answers inbox.act.
type ActResult struct {
	// Already: a guarded no-op (the write was already in place).
	Already bool `json:"already,omitempty"`
	// Status is an approval's state after the call: applying, applied or
	// failed.
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
	RunID  int64  `json:"run_id,omitempty"`
	// Note is a line for the owner about what was not done here, such as
	// a watch that starts only from the Mac.
	Note string `json:"note,omitempty"`
	// Applied and Failed count an approve_all's proposals by outcome (one
	// still applying counts in neither); Results is each one's outcome, in
	// the order they were applied (oldest first). Unset on any other verb.
	Applied int                `json:"applied,omitempty"`
	Failed  int                `json:"failed,omitempty"`
	Results []ApproveAllResult `json:"results,omitempty"`
}
