package agentbrowser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// A chat has no ask list: its grant and its sign-in are agent_actions cards
// (tools db.BrowserGrantCardTool and db.BrowserSigninCardTool) that only
// this package files. Approving one stores the owner's answer, shaped as an
// ask's, in the card's args together with who gave it; rejecting it refuses.
// A verb reads the answer from there (readGrantCard, signinCard).

// cardArgs are a card's args_json: Hosts, Reason and InstanceKey as filed,
// Answer and AnsweredBy once approved.
type cardArgs struct {
	Hosts       []string        `json:"hosts"`
	Reason      string          `json:"reason"`
	InstanceKey string          `json:"instance_key"`
	Answer      json.RawMessage `json:"answer,omitempty"`
	AnsweredBy  string          `json:"answered_by,omitempty"`
}

// Who answered a card. Only the owner's answer counts (BROWSER-04).
const (
	answeredByOwner    = "owner"
	answeredByWatchman = "watchman"
)

// AnswerCard is the stored args of a card of tool with the answer of patch
// ({"answer": <asks.Answer>, "answered_by": "owner"}) in them. The mark is
// set by the owner's entry points (tools.Registry.OwnerPatch), and an answer
// without one is refused. The hosts and the reason cannot be
// edited; an answer that allows nothing is refused, since rejecting the card
// is how the owner says no.
func AnswerCard(tool string, stored, patch json.RawMessage) (json.RawMessage, error) {
	var a cardArgs
	if err := json.Unmarshal(stored, &a); err != nil {
		return nil, fmt.Errorf("the card's args do not parse: %w", err)
	}
	var p struct {
		Answer     json.RawMessage `json:"answer"`
		AnsweredBy string          `json:"answered_by"`
	}
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("a browser card takes only an answer: %w", err)
	}
	if marks, err := countKeys(patch, "answered_by"); err != nil || marks > 1 {
		return nil, errors.New("the answer says more than once who gave it")
	}
	switch p.AnsweredBy {
	case "": // never taken for the owner's (BROWSER-04)
		return nil, errors.New("the answer does not say who gave it")
	case answeredByOwner, answeredByWatchman:
	default:
		return nil, fmt.Errorf("answered_by %q is unknown", p.AnsweredBy)
	}
	a.Answer, a.AnsweredBy = p.Answer, p.AnsweredBy
	if err := a.check(tool); err != nil {
		return nil, err
	}
	return json.Marshal(a)
}

// countKeys is how many keys of the JSON object raw encoding/json reads as
// name: it ignores their case and takes the last one.
func countKeys(raw json.RawMessage, name string) (n int, err error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // {
		return 0, err
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, err
		}
		if k, ok := key.(string); ok && strings.EqualFold(k, name) {
			n++
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// CardAnswered reports whether a card of tool holds an answer to act on: a
// bare approve, which names no option, grants nothing.
func CardAnswered(tool string, args json.RawMessage) error {
	var a cardArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return fmt.Errorf("the card's args do not parse: %w", err)
	}
	return a.check(tool)
}

func (a cardArgs) check(tool string) error {
	if len(a.Answer) == 0 {
		return errors.New("pick one of the card's options in Watchtower on the Mac, or reject the card")
	}
	if tool == db.BrowserSigninCardTool {
		if !answeredDone(string(a.Answer)) {
			return errors.New("answer the sign-in Done, or reject the card to cancel it")
		}
		return nil
	}
	d, err := parseGrantAnswer(string(a.Answer), a.Hosts)
	switch {
	case err != nil:
		return err
	case d.refused:
		return errors.New("reject the card to refuse")
	}
	return nil
}

// readGrantCard is readGrant for a chat's card.
func readGrantCard(d *db.DB, logf func(string, ...any), g db.BrowserGrant, again string) (decision, string, answerState) {
	card, err := d.GetAgentAction(g.ActionID)
	if err != nil {
		logf("reading grant card #%d: %v", g.ActionID, err)
		return decision{}, fmt.Sprintf("the answer to card #%d could not be read; try again", g.ActionID), answerUnknown
	}
	if card == nil || card.Tool != db.BrowserGrantCardTool {
		return decision{}, fmt.Sprintf("card #%d is gone; call %s again to ask the owner anew", g.ActionID, again), answerDead
	}
	var a cardArgs
	perr := json.Unmarshal([]byte(card.ArgsJSON), &a)
	switch {
	case card.Status == "pending":
		return decision{}, fmt.Sprintf("still waits for the owner, card #%d in the chat", g.ActionID), answerWaits
	case card.Status == "rejected":
		return decision{refused: true}, fmt.Sprintf("the owner refused card #%d; nothing runs", g.ActionID), answerDead
	case perr != nil:
		logf("grant card #%d does not parse (%d bytes)", g.ActionID, len(card.ArgsJSON))
		return decision{}, fmt.Sprintf("card #%d does not read as a grant; nothing runs", g.ActionID), answerDead
	case card.Status == "failed" && len(a.Answer) == 0: // closed before an answer
		return decision{}, card.Error, answerDead
	case a.AnsweredBy != answeredByOwner:
		logf("grant card #%d was answered by %q: refused", g.ActionID, a.AnsweredBy)
		return decision{}, fmt.Sprintf("card #%d was not answered by the owner; a browser grant is the owner's alone. "+
			"Call %s again to ask the owner", g.ActionID, again), answerDead
	}
	dec, err := parseGrantAnswer(string(a.Answer), g.Domains)
	if err != nil || dec.refused {
		logf("grant card #%d: the answer is not a grant (%d bytes)", g.ActionID, len(a.Answer))
		return decision{}, fmt.Sprintf("the owner's answer to card #%d is not a grant; nothing runs", g.ActionID), answerDead
	}
	return dec, "", answerGrants
}

// CardChat is where a chat's card shows: the agent_actions columns that tie
// it to the conversation's turn.
type CardChat struct {
	Surface, TurnID string
	// ToolUseID is the id of the call the card is for, as the chat's stream
	// names it; "" when the caller does not know it, and then the card names
	// nobody.
	ToolUseID string
	// WithAsker is a card's reason with the helper that asked, given by its
	// description, as the gate of the chat words it (this package does not
	// import chat). nil names nobody.
	WithAsker func(reason, description string) string
}

// card is the row of a card; asker's helper is named in its Reason only: the
// args keep the agent's own words.
func (c CardChat) card(conversationID int64, key string, hosts []string, reason string, asker db.ChatCaller) (db.AgentAction, error) {
	args, err := json.Marshal(cardArgs{Hosts: hosts, Reason: reason, InstanceKey: key})
	if err != nil {
		return db.AgentAction{}, err
	}
	shown := reason
	if asker.HelperStepID != 0 && c.WithAsker != nil {
		shown = c.WithAsker(reason, asker.HelperDescription)
	}
	return db.AgentAction{ArgsJSON: string(args), Reason: shown, Surface: c.Surface, ConversationID: conversationID,
		TurnID: c.TurnID}, nil
}

// ChatSigninCard files a chat's sign-in card in d. A card of the same chat
// and host that still waits is taken over: the one left by a Desktop that
// restarted under it, or of another call at this moment.
func ChatSigninCard(d *db.DB) SigninFiler {
	return func(_ context.Context, key, host string) (string, bool, error) {
		_, id, connectRun, err := parseKey(key)
		if err != nil {
			return "", false, err
		}
		if connectRun > 0 { // no chat to put a card in
			return "", false, &browserwire.Error{Code: browserwire.CodeUnknownKey, Message: MsgNoIdentity}
		}
		chat, err := d.GetChatConversation(id)
		if err != nil {
			return "", false, err
		}
		if chat == nil {
			return "", false, fmt.Errorf("chat #%d: %w", id, db.ErrChatNotFound)
		}
		// The big chat (ChatKey). The verb runs in a shell, which knows no turn:
		// the card hangs on the one the chat runs now, since the phone's feed
		// shows no card without.
		at := CardChat{Surface: "main"}
		lease, err := d.GetChatLease(id)
		if err != nil {
			return "", false, err
		}
		if lease != nil {
			at.TurnID = lease.TurnID
		}
		card, err := at.card(id, key, []string{host}, "The agent's browser is open on "+host+
			" for you to sign in. Done saves the login; Cancel saves nothing.", db.ChatCaller{}) // a shell's verb knows no caller
		if err != nil {
			return "", false, err
		}
		action, filed, err := d.FileBrowserSigninCard(card)
		if err != nil {
			return "", false, err
		}
		return fmt.Sprintf("action:%d", action), filed, nil
	}
}

const signinCardWithdrawn = "withdrawn: the sign-in closed before it was answered"

// signinCard is signinOutcome for a chat's card.
func (c *call) signinCard(ctx context.Context, s signin, id int64) (string, error) {
	card, err := c.deps.DB.GetAgentAction(id)
	if err != nil {
		c.deps.Logf("agentbrowser: reading sign-in card #%d failed (%s)", id, errKind(err))
		return "", failed("the answer to card #%d could not be read; try again", id)
	}
	if card == nil { // deleted with its chat's history: the panel decides
		return s.State, nil
	}
	if card.Status == "pending" {
		if s.State != panelOpen {
			c.withdrawCard(id)
		}
		return s.State, nil
	}
	if s.State == panelCancelled || card.Status == "rejected" {
		return panelCancelled, nil
	}
	var a cardArgs
	if err := json.Unmarshal([]byte(card.ArgsJSON), &a); err != nil || len(a.Answer) == 0 { // withdrawn
		if s.State == panelDone {
			return panelDone, nil
		}
		return panelCancelled, nil
	}
	if a.AnsweredBy != answeredByOwner {
		c.deps.Logf("agentbrowser: sign-in card #%d was answered by %q: nothing saved", id, a.AnsweredBy)
		c.forgetSignin(ctx, s)
		return "", failed("nothing saved: card #%d was not answered by the owner; run login %s again to ask the owner", id, s.Host)
	}
	if answeredDone(string(a.Answer)) {
		return panelDone, nil
	}
	return panelCancelled, nil
}

// withdrawCard closes a sign-in card nobody answered; a failure leaves a
// stale card, logged.
func (c *call) withdrawCard(id int64) {
	if err := c.deps.DB.CloseBrowserSigninCard(id, signinCardWithdrawn); err != nil {
		c.deps.Logf("agentbrowser: withdrawing sign-in card #%d failed (%s)", id, errKind(err))
	}
}
