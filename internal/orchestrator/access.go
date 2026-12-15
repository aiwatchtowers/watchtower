package orchestrator

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// ChatPurpose is the usage-ledger purpose of an orchestrator chat turn (`ai
// query --purpose`).
const ChatPurpose = "orchestrator.chat"

// TurnEnv names the running turn to the MCP child `ai query --compose
// orchestrator` starts (spec §6.2 Binding). The turn's access is never taken
// from the environment: the child reads it from the turn's orchestrator_turns
// row (TurnAccess).
const TurnEnv = "WATCHTOWER_ORCHESTRATOR_TURN"

// The origins of a turn. OriginStale is a phone turn that waited too long to
// run (PhoneTurnMaxAge): it reads, it acts on nothing. OriginWatchman is a
// Watchman check-in (#3048 §6): the daemon's own turn in a goal chat. It
// reads what the Mac reads but only files the goal chat's proposals as
// cards (CheckinTools, AsksOnly; D4), and it is kept apart from the Mac so
// the ledger and the journal tell it from the owner's turn. Only the
// daemon's check-in spawn passes it (`ai query --checkin`); the hub never
// does.
const (
	OriginMac      = "mac"
	OriginPhone    = "phone"
	OriginStale    = "stale"
	OriginWatchman = "watchman"
)

// The grant names of a phone turn (--turn-grants), as the device record
// holds them.
const (
	GrantTyping        = "typing"
	GrantStartSessions = "start_sessions"
	GrantPermissions   = "permissions"
)

// PhoneTurnMaxAge is how old a phone turn may be and still act: an older one
// (a queued send that arrives late) reads only. A Retry is a new send, with
// its own send time, and acts; a resend under the same client_key of a turn
// that already ran answers `already`.
const PhoneTurnMaxAge = 10 * time.Minute

// TurnOrigin is the origin a turn's tools get at now: a phone turn sent more
// than PhoneTurnMaxAge before now, or with no readable send time, is stale.
func TurnOrigin(origin, sentAt string, now time.Time) string {
	if origin != OriginPhone {
		return origin
	}
	sent, err := time.Parse(time.RFC3339, sentAt) // accepts a fraction too (RFC3339Nano)
	if err != nil || now.Sub(sent) > PhoneTurnMaxAge {
		return OriginStale
	}
	return OriginPhone
}

// StaleNote is what the prompt of a stale phone turn (TurnOrigin answers
// OriginStale for its sentAt) adds: the turn's tools only read, so the reply
// gives the current state and tells the owner when the message was sent and
// to say it again (spec §7, "Phone | Mac away"). The time is the Mac's local
// clock time; an unreadable sentAt names no time.
func StaleNote(sentAt string) string {
	line := "this message waited too long to reach the Mac — say it again to act"
	if sent, err := time.Parse(time.RFC3339, sentAt); err == nil {
		line = "this was sent at " + sent.Local().Format("15:04") + " — say it again to act"
	}
	return "Watchtower note: the owner's message above waited over ten minutes before it reached the Mac, " +
		"so this turn only reads: no tool may change anything. Answer with the current state, " +
		"and end your reply with this line as it is: \"" + line + "\""
}

// ErrPhoneNotAllowed is a write the turn's origin does not allow; it changes
// nothing.
var ErrPhoneNotAllowed = errors.New("This phone is not allowed to do that") //nolint:staticcheck // ST1005: the owner reads it as a sentence

// ErrCheckinNotAllowed is a write a check-in turn may not make (#3048 D4):
// it only files CheckinTools' proposals; it changes nothing.
var ErrCheckinNotAllowed = errors.New("a check-in only files proposals for the owner: this tool is the owner's to run")

// Grants are what a turn may do.
type Grants struct {
	Typing, StartSessions, Permissions bool
}

// Grant is the set of grants one write tool requires on a phone turn.
// WatchmanPermissions adds Permissions when the call carries a `watchman`
// argument (start_project_session hands the new session over).
type Grant struct {
	Grants
	WatchmanPermissions bool
}

// ToolGrants is spec §6.6's table: what a phone turn needs for each write
// tool, at least what the same act needs as a direct phone action. A write
// tool without an entry is refused on a phone turn.
var ToolGrants = map[string]Grant{
	"message_session":       {Grants: Grants{Typing: true}},
	"stop_session":          {Grants: Grants{Typing: true}},
	"start_project_session": {Grants: Grants{StartSessions: true, Typing: true}, WatchmanPermissions: true},
	"restart_session":       {Grants: Grants{StartSessions: true, Typing: true}},
	"hand_over":             {Grants: Grants{Permissions: true}},
	"take_back":             {Grants: Grants{Permissions: true}},
	"set_goal":              {Grants: Grants{Permissions: true}},
	"move_target":           {Grants: Grants{Permissions: true}},
	"set_instructions":      {Grants: Grants{Permissions: true}},
	"set_board_columns":     {Grants: Grants{Permissions: true}},
	"set_watchman_setting":  {Grants: Grants{Permissions: true}},
	"add_hard_limit":        {Grants: Grants{Permissions: true}},
	"set_project_goal":      {Grants: Grants{Permissions: true}},
	"answer_ask":            {Grants: Grants{Permissions: true}},
	"undo":                  {Grants: Grants{Permissions: true}},
}

// GoalToolGrants is what a phone turn needs for each write tool of the goal
// chat only (GoalTools and watchmangoal.ChatTools, spec
// 2026-12-13-watchman-chat-session-control §3):
// kept apart from ToolGrants, whose set is the console's write tools.
var GoalToolGrants = map[string]Grant{
	"close_session": {Grants: Grants{Typing: true}},
	// The goal chat's own tools (ask #2543), as the console's
	// message_session, set_instructions and set_goal.
	"watchman_agent_line":      {Grants: Grants{Typing: true}},
	"watchman_instruction_set": {Grants: Grants{Permissions: true}},
	"watchman_goal_set":        {Grants: Grants{Permissions: true}},
}

// toolGrant is the grant write tool `tool` needs: ToolGrants, then
// GoalToolGrants.
func toolGrant(tool string) (Grant, bool) {
	if g, ok := ToolGrants[tool]; ok {
		return g, true
	}
	g, ok := GoalToolGrants[tool]
	return g, ok
}

// Access is what one turn may do: its origin and, for a phone, its grants.
type Access struct {
	Origin string
	Grants Grants
}

// ParseAccess reads a turn's origin and grants (the env of the MCP child).
// `mac` may do everything, `watchman` (a check-in) only file CheckinTools'
// proposals, each as a card (AsksOnly); `phone` what its comma list of grant names allows
// (`none` = nothing); anything else — missing, unknown, `stale`, a phone with
// missing or unreadable grants (one unknown name spoils the list) — is
// read-only: absence never means the Mac.
func ParseAccess(origin, grants string) Access {
	switch origin {
	case OriginMac, OriginWatchman:
		return Access{Origin: origin, Grants: Grants{Typing: true, StartSessions: true, Permissions: true}}
	case OriginPhone:
		g, ok := parseGrants(grants)
		if !ok {
			return Access{Origin: OriginPhone}
		}
		return Access{Origin: OriginPhone, Grants: g}
	case OriginStale:
		return Access{Origin: OriginStale}
	}
	return Access{}
}

// parseGrants reads a comma list of grant names, or `none`; false when the
// list is empty or names anything else.
func parseGrants(list string) (Grants, bool) {
	list = strings.TrimSpace(list)
	if list == "none" {
		return Grants{}, true
	}
	if list == "" {
		return Grants{}, false
	}
	var g Grants
	for name := range strings.SplitSeq(list, ",") {
		switch strings.TrimSpace(name) {
		case GrantTyping:
			g.Typing = true
		case GrantStartSessions:
			g.StartSessions = true
		case GrantPermissions:
			g.Permissions = true
		default:
			return Grants{}, false
		}
	}
	return g, true
}

// Allows says whether this turn may run write tool `tool` with args: nil, or
// the refusal the tool returns before it changes anything.
func (a Access) Allows(tool string, args json.RawMessage) error {
	switch a.Origin {
	case OriginMac:
		return nil
	case OriginWatchman:
		if slices.Contains(CheckinTools, tool) {
			return nil
		}
		return ErrCheckinNotAllowed
	case OriginPhone:
	case OriginStale:
		return errors.New("this message waited too long to be sent, so this turn only reads: say it again to act")
	default:
		return errors.New("this turn's origin is unknown, so it only reads")
	}
	need, ok := toolGrant(tool)
	if !ok {
		return ErrPhoneNotAllowed
	}
	want := need.Grants
	if need.WatchmanPermissions && hasArg(args, "watchman") {
		want.Permissions = true
	}
	if (want.Typing && !a.Grants.Typing) || (want.StartSessions && !a.Grants.StartSessions) ||
		(want.Permissions && !a.Grants.Permissions) {
		return ErrPhoneNotAllowed
	}
	return nil
}

// CheckinTools are the only writes a check-in turn may make (#3048 D4, ask
// #2597): the goal chat's three proposals. They never run at once on that
// turn, whatever the owner's trust: AsksOnly files each as a card.
var CheckinTools = []string{"watchman_goal_set", "watchman_instruction_set", "watchman_agent_line"}

// AsksOnly reports whether every write this turn makes waits for the
// owner's Approve (tools.Binding.AskOnly): a check-in's.
func (a Access) AsksOnly() bool { return a.Origin == OriginWatchman }

// WatchmanTurnGate is the goal chat's Binding.TurnGate (spec
// 2026-12-13-watchman-chat-session-control §4): every write, the three
// watchman_* tools included since ask #2543, passes a.Allows, so a stale or
// unknown-origin turn only reads and a phone turn needs the tool's grant
// (ToolGrants, then GoalToolGrants); a write with no grant entry is refused
// off the Mac.
func WatchmanTurnGate(a Access) func(tool string, args json.RawMessage) error {
	return a.Allows
}

// hasArg reports whether args is an object with a non-null key; anything
// unreadable counts as having it, so the stricter grant applies.
func hasArg(args json.RawMessage, key string) bool {
	if len(args) == 0 {
		return false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return true
	}
	v, ok := m[key]
	return ok && string(v) != "null"
}
