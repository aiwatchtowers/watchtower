package api

// The owner's Inbox setup (internal/inboxsetup): one read for the setup
// screens and the save behind Looks Right and Just show what waits for me.

// InboxRule is one of the owner's Inbox rules. An empty list means "any".
type InboxRule struct {
	// Key is "" for a rule not saved yet; the save gives it one.
	Key string `json:"key"`
	// Action is "top" or "fold"; Origin is "words" or "guess".
	Action string `json:"action"`
	Label  string `json:"label"`
	Origin string `json:"origin"`
	// Senders are namespaced Slack user ids and mail addresses, Channels
	// namespaced Slack channel ids, Projects "jira:KEY" or "linear:KEY".
	Senders  []string `json:"senders"`
	Channels []string `json:"channels"`
	Projects []string `json:"projects"`
	Kinds    []string `json:"kinds"`
	// Unreadable marks a saved rule one of whose lists cannot be read: it
	// comes with no list and does nothing. Sent back with its key it stays
	// as it is stored; left out of the list it is removed.
	Unreadable bool `json:"unreadable,omitempty" swift:"zero"`
}

// InboxGuess is one "is this important?" of the setup screen.
type InboxGuess struct {
	// Kind is "person", "channel" or "project".
	Kind string `json:"kind"`
	// ID is what goes into the rule's list.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Count is what the guess rests on in the last 14 days: the owner's
	// answers to a person, mentions of the owner in a channel, or open
	// tickets assigned to the owner in a project.
	Count int `json:"count"`
	// Rule is what Important saves without AI.
	Rule InboxRule `json:"rule"`
}

// InboxSetupGetRequest reads the setup (inbox.setup.get).
type InboxSetupGetRequest struct{}

// InboxSetupGetResponse is what the setup screens show.
type InboxSetupGetResponse struct {
	// State is "new", "rules" or "skipped"; Words is what the owner wrote.
	State string `json:"state"`
	Words string `json:"words"`
	// Revision goes back with the save.
	Revision int64 `json:"revision"`
	// FreshStart is "none", "pending" or "done"; FreshStartAt is the moment
	// of the clearing in Unix seconds, 0 for never.
	FreshStart   string `json:"fresh_start"`
	FreshStartAt int64  `json:"fresh_start_at"`
	// Waiting is how many items wait for the owner now, folded ones left out.
	Waiting int `json:"waiting"`
	// HasData is false before anything is synced: only the field is shown.
	HasData bool         `json:"has_data"`
	Rules   []InboxRule  `json:"rules"`
	Guesses []InboxGuess `json:"guesses"`
}

// InboxSetupSaveRequest saves the setup (inbox.setup.save). State "rules"
// replaces the whole list with Rules, which may be empty; "skipped" keeps
// the saved rules and ignores Rules.
type InboxSetupSaveRequest struct {
	WriteParams
	State    string      `json:"state"`
	Words    string      `json:"words"`
	Revision int64       `json:"revision"`
	Rules    []InboxRule `json:"rules"`
}

// InboxSetupSaveResponse carries the new revision. A save made from an older
// revision is refused with CodeChanged and writes nothing.
type InboxSetupSaveResponse struct {
	Revision int64 `json:"revision"`
}
