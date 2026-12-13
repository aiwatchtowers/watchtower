package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// ChatSurface is the tool surface of a Watchman chat (spec §4): narrow, with
// ChatTools and nothing else (AGENT-04).
const ChatSurface = tools.SurfaceWatchman

const (
	goalSetName        = "watchman_goal_set"
	instructionSetName = "watchman_instruction_set"
	agentLineName      = "watchman_agent_line"
)

// maxLineRunes caps a line to a session's agent.
const maxLineRunes = 2000

// LineDelivery types an approved line into a session's agent. A held line
// lives in memory, so only the process that stays and retries it has one: the
// daemon, over its twin's Answerer.
type LineDelivery struct {
	// Ready reports whether lines can be delivered now (the twin runs).
	Ready func() bool
	// Deliver returns how the line ended, however long the session holds it:
	// askanswer.Answerer.DeliverLineSettled. DeliveryHeld means the process
	// stopped first and the line is gone, DeliveryStopped that it stopped
	// during a try and never heard how the try ended.
	Deliver func(ctx context.Context, session int64, line string, still func() bool) (delivery string, unsure bool)
}

// The inputs are also the stored args the card shows: Normalize only trims.
type goalSetInput struct {
	TargetID int64    `json:"target_id" jsonschema:"the target_id of the data"`
	Goal     string   `json:"goal" jsonschema:"the whole goal text, at most 500 characters"`
	Criteria []string `json:"criteria" jsonschema:"the whole list of criteria in order, at most 12 of 300 characters; one left out is removed, an unchanged text keeps its verdict"`
	Revision int      `json:"revision" jsonschema:"the revision of the data; 0 when the target has no goal"`
	Reason   string   `json:"reason" jsonschema:"why, in one line"`
}

type instructionSetInput struct {
	Scope  string `json:"scope" jsonschema:"target or session"`
	RefID  int64  `json:"ref_id" jsonschema:"the target_id of the data, or a session_id of its sessions"`
	Text   string `json:"text" jsonschema:"the whole instruction, at most 2000 characters; it replaces the stored one, empty removes it"`
	Reason string `json:"reason" jsonschema:"why, in one line"`
}

type agentLineInput struct {
	SessionID int64  `json:"session_id" jsonschema:"a session_id of the data's sessions"`
	Text      string `json:"text" jsonschema:"one line of plain words, at most 2000 characters, typed exactly as given"`
	Reason    string `json:"reason" jsonschema:"why, in one line"`
}

// ChatTools are the Watchman chat's tools (D16). Each call files one pending
// agent_actions row; only the owner's Approve runs it. NoRetry: a failed row
// is never run again, so a line is typed once at most and a later attempt is
// a new proposal made from the data as it is then. None hands work over,
// takes it back or writes a project setting.
//
// Other writers, and who wins: the goal is a compare-and-set on the revision
// the model saw, so the first commit wins; an instruction is the last write,
// as with every writer of watchman_instructions. lines nil is a process that
// cannot type: it may propose and reject a line, not approve or run one.
func ChatTools(lines *LineDelivery) []*tools.Tool {
	return []*tools.Tool{goalSetTool(), instructionSetTool(), agentLineTool(lines)}
}

func goalSetTool() *tools.Tool {
	return chatTool(goalSetName, "Propose a new goal text and criteria for this chat's target. "+
		"Nothing changes until the owner approves the card.",
		func(in *goalSetInput) (err error) {
			in.Goal, in.Criteria, err = normalize(in.Goal, in.Criteria)
			return err
		},
		func(in goalSetInput, s chatScope) error {
			if in.TargetID != s.target {
				return fmt.Errorf("this chat is about target %d only", s.target)
			}
			if in.Revision != s.revision {
				return errGoalChanged
			}
			return nil
		},
		func(ctx context.Context, d *db.DB, in goalSetInput, _ tools.Call) (any, error) {
			g, err := Set(ctx, d, SetRequest{TargetID: in.TargetID, Goal: in.Goal, Criteria: in.Criteria, By: "owner_chat", Revision: in.Revision})
			if errors.Is(err, ErrStale) {
				return nil, errGoalChanged
			}
			if err != nil {
				return nil, err
			}
			return map[string]any{"target_id": g.TargetID, "revision": g.Revision}, nil
		})
}

// errGoalChanged is the stale card's text (spec §4).
var errGoalChanged = errors.New("Goal changed — ask again")

func instructionSetTool() *tools.Tool {
	return chatTool(instructionSetName, "Propose the owner's instruction to Watchman for this chat's target or one of its sessions. "+
		"Nothing changes until the owner approves the card.",
		func(in *instructionSetInput) error {
			in.Text = strings.TrimSpace(in.Text)
			if in.Scope != "target" && in.Scope != "session" {
				return errors.New("scope is target or session")
			}
			// The store clips silently; the card must show what is kept.
			if n := utf8.RuneCountInString(in.Text); n > db.WatchmanInstructionMaxRunes {
				return fmt.Errorf("the instruction has %d characters, at most %d are kept", n, db.WatchmanInstructionMaxRunes)
			}
			if strings.ContainsRune(in.Text, 0) {
				return errors.New("the instruction contains a NUL character")
			}
			return nil
		},
		instructionWithin,
		func(ctx context.Context, d *db.DB, in instructionSetInput, call tools.Call) (any, error) {
			err := d.WithTx(func(tx *sql.Tx) error {
				// Checked again under the write lock: a take-back, a re-bind or
				// a delete since Apply's check fails the card.
				s, err := readScopeTx(ctx, tx, call.Binding)
				if err != nil {
					return err
				}
				if err := instructionWithin(in, s); err != nil {
					return err
				}
				return db.SetWatchmanInstructionTx(tx, in.Scope, in.RefID, in.Text)
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"scope": in.Scope, "ref_id": in.RefID}, nil
		})
}

func instructionWithin(in instructionSetInput, s chatScope) error {
	if in.Scope == "session" {
		return s.hasSession(in.RefID)
	}
	if in.RefID != s.target {
		return fmt.Errorf("this chat is about target %d only", s.target)
	}
	return nil
}

func agentLineTool(lines *LineDelivery) *tools.Tool {
	t := chatTool(agentLineName, "Propose one line to type to the agent of one of this chat's sessions, as the owner's words. "+
		"Nothing is typed until the owner approves the card. Only a session in session_tree; the other watchman_* tools act at once, "+
		"and close_session removes a worktree only when nothing unmerged is lost, keeping what it would lose.",
		checkLine,
		func(in agentLineInput, s chatScope) error { return s.hasSession(in.SessionID) },
		func(ctx context.Context, d *db.DB, in agentLineInput, call tools.Call) (any, error) {
			// Asked right before each try to type, so also hours later.
			var refused error
			still := func() bool {
				refused = lineStillWanted(ctx, d, in, call)
				return refused == nil
			}
			delivery, unsure := lines.Deliver(ctx, in.SessionID, in.Text, still)
			switch {
			case delivery == askanswer.DeliverySubmitted, delivery == askanswer.DeliveryTyped:
				return map[string]any{"session_id": in.SessionID, "delivery": delivery}, nil
			case delivery == askanswer.DeliveryStopped:
				return nil, fmt.Errorf("Watchtower stopped while the line was typed to session %d: it may have been typed, look before you ask again", in.SessionID) //nolint:staticcheck // the card shows it, and it starts with the product's name
			case unsure:
				return nil, fmt.Errorf("session %d stopped while the line was typed: it may have been typed, look before you ask again", in.SessionID)
			case delivery == askanswer.DeliveryDropped && refused != nil:
				return nil, fmt.Errorf("%w: nothing was typed", refused)
			case delivery == askanswer.DeliveryHeld:
				return nil, fmt.Errorf("the line still waited for session %d when Watchtower stopped: nothing was typed", in.SessionID)
			}
			return nil, fmt.Errorf("session %d cannot take a line now (%s): nothing was typed", in.SessionID, delivery)
		})
	t.DeliversHere = func() bool { return lines != nil && lines.Ready() }
	return t
}

// lineStillWanted is the check before the line is typed: the session is
// still one of the chat's (there, an agent, not finished or being deleted,
// handed over, on the chat's target or under it), and the card is still this
// run's (`actions apply --force` may have failed it meanwhile). A failed read
// refuses.
func lineStillWanted(ctx context.Context, d *db.DB, in agentLineInput, call tools.Call) error {
	s, err := readScope(ctx, d, call.Binding)
	if err != nil {
		return err
	}
	if err := s.hasSession(in.SessionID); err != nil {
		return err
	}
	row, err := d.GetAgentAction(call.ActionID)
	if err != nil {
		return err
	}
	if row == nil || row.Status != "executing" {
		return errors.New("the card was closed while the line waited")
	}
	return nil
}

// checkLine lets through only a line that is typed exactly as the card
// shows it: no line break, control or invisible format character (the paste
// drops them), and no leading ! or /, which an agent reads as a command.
func checkLine(in *agentLineInput) error {
	in.Text = strings.TrimSpace(in.Text)
	switch n := utf8.RuneCountInString(in.Text); {
	case n == 0:
		return errors.New("the line is empty")
	case n > maxLineRunes:
		return fmt.Errorf("the line has %d characters, at most %d are typed", n, maxLineRunes)
	}
	if strings.ContainsFunc(in.Text, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) }) {
		return errors.New("the line must be one line without control or invisible characters")
	}
	if in.Text[0] == '!' || in.Text[0] == '/' {
		return errors.New("the line must be plain words, not a command: it cannot start with ! or /")
	}
	return nil
}

// chatScope is what a chat's proposals may touch: its target and the live
// sessions armed on it, with the goal's revision (0 = no goal).
type chatScope struct {
	target   int64
	revision int
	sessions []int64
}

func (s chatScope) hasSession(id int64) error {
	if !slices.Contains(s.sessions, id) {
		return fmt.Errorf("session %d is closed, or Watchman does not act for it on this goal", id)
	}
	return nil
}

func readScope(ctx context.Context, d *db.DB, b tools.Binding) (chatScope, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return chatScope{}, fmt.Errorf("reading the Watchman chat's scope: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return readScopeTx(ctx, tx, b)
}

func readScopeTx(ctx context.Context, tx *sql.Tx, b tools.Binding) (chatScope, error) {
	target, err := strconv.ParseInt(b.ContextID, 10, 64)
	if b.ContextType != db.WatchmanGoalContextType || err != nil {
		return chatScope{}, &tools.ValidationError{Msg: ErrNotAGoalChat.Error()}
	}
	// The card acts for its chat: a deleted chat's card changes nothing.
	ref, err := ContextID(ctx, tx, b.ConversationID)
	if errors.Is(err, ErrNotAGoalChat) || (err == nil && ref != b.ContextID) {
		return chatScope{}, &tools.ValidationError{Msg: fmt.Sprintf("the Watchman chat of target %d was deleted", target)}
	}
	if err != nil {
		return chatScope{}, err
	}
	s := chatScope{target: target}
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(g.revision, 0) FROM targets t LEFT JOIN watchman_goals g ON g.target_id = t.id WHERE t.id = ?`,
		target).Scan(&s.revision)
	if errors.Is(err, sql.ErrNoRows) {
		return chatScope{}, &tools.ValidationError{Msg: fmt.Sprintf("target %d was deleted", target)}
	}
	if err != nil {
		return chatScope{}, fmt.Errorf("reading target %d: %w", target, err)
	}
	sessions, err := db.WatchmanGoalSessionsTx(tx, target)
	for _, one := range sessions {
		s.sessions = append(s.sessions, one.ID)
	}
	return s, err
}

// chatTool builds one proposal-only tool: clean trims and checks the
// arguments alone, within checks them against the chat's scope (when
// proposed and again before run), run is the approved write.
func chatTool[T any](name, description string, clean func(*T) error, within func(T, chatScope) error,
	run func(context.Context, *db.DB, T, tools.Call) (any, error)) *tools.Tool {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(name + " schema: " + err.Error())
	}
	decode := func(raw json.RawMessage) (in T, err error) {
		if err = json.Unmarshal(raw, &in); err == nil {
			err = clean(&in)
		}
		if err != nil {
			return in, &tools.ValidationError{Msg: err.Error()}
		}
		return in, nil
	}
	return &tools.Tool{
		Name: name, Description: description, InputSchema: schema,
		Access: tools.AccessWrite, AlwaysAsk: true, NoRetry: true, Surfaces: []string{ChatSurface},
		Validate: func(_ context.Context, _ *db.DB, raw json.RawMessage) error {
			_, err := decode(raw)
			return err
		},
		Normalize: func(_ context.Context, _ *db.DB, raw json.RawMessage) (json.RawMessage, error) {
			in, err := decode(raw)
			if err != nil {
				return nil, err
			}
			return json.Marshal(in)
		},
		Scope: func(ctx context.Context, d *db.DB, raw json.RawMessage, b tools.Binding) error {
			in, err := decode(raw)
			if err != nil {
				return err
			}
			s, err := readScope(ctx, d, b)
			if err != nil {
				return err
			}
			if err := within(in, s); err != nil {
				return &tools.ValidationError{Msg: err.Error()}
			}
			return nil
		},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			in, err := decode(call.Args)
			if err != nil {
				return nil, err
			}
			return run(ctx, d, in, call)
		},
	}
}
