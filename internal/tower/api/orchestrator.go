package api

// The Watchman tab's orchestrator chat (internal/orchestrator/commands.go):
// its feed and setup reads, and the owner's gestures on it. Times are
// RFC 3339 strings (the feed's own JSON). Each type mirrors the
// orchestrator's by JSON tag; a test there fails when the two drift.

// OrchestratorFeedRequest reads workbench WorkbenchID's feed
// (orchestrator.feed). Since, RFC 3339, leaves out older lines; "" reads it
// all. Open state (a merge waiting, a coach proposal) shows whatever its age.
type OrchestratorFeedRequest struct {
	WorkbenchID int64  `json:"workbench_id"`
	Since       string `json:"since,omitempty"`
}

// OrchestratorFeed answers orchestrator.feed: its entries in sort_key order.
type OrchestratorFeed struct {
	Entries []OrchestratorEntry `json:"entries"`
}

// OrchestratorEntry is one line of the feed; exactly the payload of Kind
// (message, action, watchman, merge, coach) is set. Clients order entries by
// SortKey alone.
type OrchestratorEntry struct {
	ID       string                     `json:"id"`
	At       string                     `json:"at"`
	Kind     string                     `json:"kind"`
	SortKey  string                     `json:"sort_key"`
	Message  *OrchestratorMessageEntry  `json:"message,omitempty"`
	Action   *OrchestratorActionEntry   `json:"action,omitempty"`
	Watchman *OrchestratorWatchmanEntry `json:"watchman,omitempty"`
	Merge    *OrchestratorMergeEntry    `json:"merge,omitempty"`
	Coach    *OrchestratorCoachEntry    `json:"coach,omitempty"`
}

// OrchestratorMessageEntry is an owner or assistant message of the chat.
type OrchestratorMessageEntry struct {
	MessageID int64  `json:"message_id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	TurnID    string `json:"turn_id"`
}

// OrchestratorActionEntry is an action the chat proposed or took. Cleared:
// the messages of its turn were cleared. MovedFrom: the workbench it acted
// on before a merge of workbenches (0 = this one). Interrupted: what an
// action settled as interrupted left behind.
type OrchestratorActionEntry struct {
	ActionID    int64                   `json:"action_id"`
	Tool        string                  `json:"tool"`
	ArgsJSON    string                  `json:"args_json"`
	Reason      string                  `json:"reason"`
	Status      string                  `json:"status"`
	ResultJSON  string                  `json:"result_json"`
	Error       string                  `json:"error"`
	TurnID      string                  `json:"turn_id"`
	Cleared     bool                    `json:"cleared"`
	MovedFrom   int64                   `json:"moved_from"`
	Undo        *OrchestratorActionUndo `json:"undo,omitempty"`
	Interrupted string                  `json:"interrupted,omitempty"`
}

// OrchestratorActionUndo is an action's undo; UndoneAt "" = not undone yet.
type OrchestratorActionUndo struct {
	Kind     string `json:"kind"`
	UndoneAt string `json:"undone_at"`
}

// OrchestratorWatchmanEntry folds a session's (or, with SessionID 0, a
// target's) twin items and decisions of one local day.
type OrchestratorWatchmanEntry struct {
	SessionID    int64                      `json:"session_id"`
	TargetID     int64                      `json:"target_id"`
	SessionTitle string                     `json:"session_title"`
	Day          string                     `json:"day"`
	Items        []OrchestratorWatchmanItem `json:"items"`
}

// OrchestratorWatchmanItem is a twin item (Source "item") or a decision the
// twin recorded (Source "decision").
type OrchestratorWatchmanItem struct {
	ID         int64  `json:"id"`
	Source     string `json:"source"`
	At         string `json:"at"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Outcome    string `json:"outcome"`
	Question   string `json:"question"`
	Choice     string `json:"choice"`
	Rationale  string `json:"rationale"`
	ParkReason string `json:"park_reason"`
	// Unsure: the twin was not sure; always false on a decision.
	Unsure bool `json:"unsure"`
	// Feedback: the owner's OK / Correct… on an item ("", "ok",
	// "corrected"); "" on a decision.
	Feedback string `json:"feedback"`
	Decision string `json:"decision"`
	Why      string `json:"why"`
}

// OrchestratorMergeEntry is a merge waiting for the owner.
type OrchestratorMergeEntry struct {
	ItemID    int64                 `json:"item_id"`
	SessionID int64                 `json:"session_id"`
	TargetID  int64                 `json:"target_id"`
	Since     string                `json:"since"`
	Card      OrchestratorMergeCard `json:"card"`
	Ask       string                `json:"ask"`
}

// OrchestratorMergeCard is the pull request as the last pass saw it; PR -1 =
// unreadable. PRURL is the pull request's page ("" = none known: Open PR is
// hidden).
type OrchestratorMergeCard struct {
	PR          int    `json:"pr"`
	PRURL       string `json:"pr_url,omitempty"`
	Base        string `json:"base"`
	Branch      string `json:"branch"`
	Title       string `json:"title"`
	HasCI       bool   `json:"has_ci"`
	NotLandedAt string `json:"not_landed_at,omitempty"`
}

// OrchestratorCoachEntry is an open proposal of the agent coach.
type OrchestratorCoachEntry struct {
	ProposalID  int64  `json:"proposal_id"`
	Title       string `json:"title"`
	Why         string `json:"why"`
	Kind        string `json:"kind"`
	Destination string `json:"destination"`
}

// OrchestratorSetupRequest reads a workbench's setup (orchestrator.setup).
type OrchestratorSetupRequest struct {
	WorkbenchID int64 `json:"workbench_id"`
}

// OrchestratorSetup answers orchestrator.setup: what the setup card shows.
type OrchestratorSetup struct {
	WorkbenchID  int64                     `json:"workbench_id"`
	Instructions string                    `json:"instructions"`
	Procedure    string                    `json:"procedure"`
	Columns      []OrchestratorSetupColumn `json:"columns"`
	Goal         string                    `json:"goal"`
	Watchman     OrchestratorSetupWatchman `json:"watchman"`
}

// OrchestratorSetupColumn is one board column.
type OrchestratorSetupColumn struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Description string `json:"description"`
}

// OrchestratorSetupWatchman is the setup's Watchman block.
type OrchestratorSetupWatchman struct {
	Settings      map[string]OrchestratorSetupSetting `json:"settings"`
	ReviewPreFill OrchestratorReviewPreFill           `json:"review_pre_fill"`
	LastSaved     string                              `json:"last_saved"`
	Armed         bool                                `json:"armed"`
	PreFill       string                              `json:"pre_fill"`
	PreFillHint   string                              `json:"pre_fill_hint"`
	Limits        []OrchestratorSetupLimit            `json:"limits"`
	LearningLine  string                              `json:"learning_line"`
}

// OrchestratorSetupSetting is a setting's value and where it came from
// (project or default).
type OrchestratorSetupSetting struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// OrchestratorReviewPreFill is the review settings' pre-fill.
type OrchestratorReviewPreFill struct {
	Design string `json:"design"`
	Spec   string `json:"spec"`
	Plan   string `json:"plan"`
	Hint   string `json:"hint"`
}

// OrchestratorSetupLimit is one hard limit, read-only here.
type OrchestratorSetupLimit struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// OrchestratorNowRefreshRequest asks for a new Now paragraph
// (orchestrator.now_refresh).
type OrchestratorNowRefreshRequest struct {
	WriteParams
	WorkbenchID int64 `json:"workbench_id"`
}

// OrchestratorNowRefreshResult says whether a build started; false = one already runs.
type OrchestratorNowRefreshResult struct {
	Started bool `json:"started"`
}

// OrchestratorUndoRequest undoes action ActionID of the workbench's chat
// (orchestrator.undo, the feed's undo link).
type OrchestratorUndoRequest struct {
	WriteParams
	WorkbenchID int64 `json:"workbench_id"`
	ActionID    int64 `json:"action_id"`
}

// OrchestratorUndoResult has Applied true when the before state was written
// back; Text is the feed's line either way.
type OrchestratorUndoResult struct {
	Applied bool   `json:"applied"`
	Text    string `json:"text"`
}

// OrchestratorClearRequest deletes the messages of the workbench's chat
// (orchestrator.clear); its actions stay.
type OrchestratorClearRequest struct {
	WriteParams
	WorkbenchID int64 `json:"workbench_id"`
}

// OrchestratorConfirmRequest is the phone's answer to a Confirm card of the
// chat (orchestrator.confirm): Decision approve or reject, pinned to the
// args_sha256 the phone showed.
type OrchestratorConfirmRequest struct {
	WriteParams
	ActionID   int64  `json:"action_id"`
	Decision   string `json:"decision"`
	ArgsSHA256 string `json:"args_sha256"`
}

// OrchestratorDone answers a write that has nothing to report.
type OrchestratorDone struct{}
