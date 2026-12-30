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
// acts with CheckinActs, on sessions handed to Watchman only, and files
// CheckinCards as cards (CheckinGate, Access.CardOnly), and it is kept apart
// from the Mac so the ledger and the journal tell it from the owner's turn.
// Only the daemon's check-in spawn passes it (`ai query --checkin`); the hub
// never does.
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

// ErrPhoneNotAllowed is a write the turn's origin does not allow; it changes
// nothing.
var ErrPhoneNotAllowed = errors.New("This phone is not allowed to do that") //nolint:staticcheck // ST1005: the owner reads it as a sentence

// ErrCheckinNotAllowed is a write outside a check-in's list (CheckinActs,
// CheckinCards); it changes nothing.
var ErrCheckinNotAllowed = errors.New("a check-in does not run this tool: it is the owner's to run")

// Grants are what a turn may do.
type Grants struct {
	Typing, StartSessions, Permissions bool
}

// Grant is the set of grants one write tool requires on a phone turn.
type Grant struct {
	Grants
}

// ToolGrants is spec §6.6's table: what a phone turn needs for each write
// tool, at least what the same act needs as a direct phone action. A write
// tool without an entry is refused on a phone turn.
var ToolGrants = map[string]Grant{
	"message_session":       {Grants: Grants{Typing: true}},
	"stop_session":          {Grants: Grants{Typing: true}},
	"start_project_session": {Grants: Grants{StartSessions: true, Typing: true}},
	"restart_session":       {Grants: Grants{StartSessions: true, Typing: true}},
	"answer_ask":            {Grants: Grants{Permissions: true}},
}

// GoalToolGrants is what a phone turn needs for each write tool of the goal
// chat only (GoalTools, watchmangoal.ChatTools and BoardTools, spec
// 2026-12-13-watchman-chat-session-control §3):
// kept apart from ToolGrants, whose set is WriteTools.
var GoalToolGrants = map[string]Grant{
	"close_session": {Grants: Grants{Typing: true}},
	// A note the sessions under the goal read: typing, as message_session.
	"watchman_channel_post": {Grants: Grants{Typing: true}},
	// The board writes, under the goal only (tools.checkGoalCreate,
	// checkGoalUpdate).
	createTargetsTool: {Grants: Grants{Typing: true}},
	updateTargetTool:  {Grants: Grants{Typing: true}},
	// The goal chat's own tools (ask #2543): a line into a session needs
	// typing, as message_session does; an instruction or a goal needs
	// permissions.
	"watchman_agent_line":      {Grants: Grants{Typing: true}},
	"watchman_instruction_set": {Grants: Grants{Permissions: true}},
	"watchman_goal_set":        {Grants: Grants{Permissions: true}},
	// One journal row of what the owner just wrote: any fresh phone turn. A
	// check-in never records one (CheckinActs, CheckinCards).
	"watchman_decision_record": {},
	// Which tasks deliver a criterion: the plan, as the board writes.
	criterionTasksTool: {Grants: Grants{Typing: true}},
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
	// StartTurn marks a check-in's start turn, the one that writes the goal
	// of a target just handed over: its watchman_goal_set acts at once
	// (CardOnly).
	StartTurn bool
}

// ParseAccess reads a turn's origin and grants (the env of the MCP child).
// `mac` may do everything, `watchman` (a check-in) only CheckinActs and, as
// cards, CheckinCards; `phone` what its comma list of grant names allows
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

// Allows says whether this turn may run write tool `tool`: nil, or the
// refusal the tool returns before it changes anything. The grant depends on
// the tool alone; args is kept for the TurnGate signature.
func (a Access) Allows(tool string, _ json.RawMessage) error {
	switch a.Origin {
	case OriginMac:
		return nil
	case OriginWatchman:
		if slices.Contains(CheckinActs, tool) || slices.Contains(CheckinCards, tool) {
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
	if (want.Typing && !a.Grants.Typing) || (want.StartSessions && !a.Grants.StartSessions) ||
		(want.Permissions && !a.Grants.Permissions) {
		return ErrPhoneNotAllowed
	}
	return nil
}

// WatchmanTurnGate is the goal chat's Binding.TurnGate (spec
// 2026-12-13-watchman-chat-session-control §4): every write, the three
// watchman_* tools included since ask #2543, passes a.Allows, so a stale or
// unknown-origin turn only reads and a phone turn needs the tool's grant
// (ToolGrants, then GoalToolGrants); a write with no grant entry is refused
// off the Mac.
func WatchmanTurnGate(a Access) func(tool string, args json.RawMessage) error {
	return a.Allows
}
