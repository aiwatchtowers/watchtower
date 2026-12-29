// Package inboxrules decides what the owner's Inbox rules do with an item:
// put it on top, fold it away, or nothing (spec
// 2026-12-27-quiet-start-design.md §1.2). It is pure: no database, no clock.
// internal/db reads the rules and the items and writes the result, so this
// package imports no internal/db.
package inboxrules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The two actions of a rule, as inbox_rules.action and
// inbox_items.rule_action hold them.
const (
	ActionTop  = "top"
	ActionFold = "fold"
)

// MaxRules is how many rules the owner can keep.
const MaxRules = 20

var (
	// ErrTooManyRules: the list is longer than MaxRules. Nothing is dropped
	// to make it fit; the owner removes some.
	ErrTooManyRules = errors.New("too many inbox rules")
	// ErrEmptyRule: a rule names no sender, channel, project or kind. Empty
	// lists mean "any", so it would match every item.
	ErrEmptyRule = errors.New("inbox rule names nothing")
)

// Rule is one row of inbox_rules. An empty list means "any"; a rule matches
// when every list that is not empty matches, any value of a list being
// enough.
type Rule struct {
	Key, Action, Label, Origin string
	// Senders are inbox_items.sender_user_id values: namespaced Slack user
	// ids and mail addresses. Channels are inbox_items.channel_id values.
	// Projects are "jira:KEY" or "linear:KEY". Kinds are the values KindOf
	// gives.
	Senders, Channels, Projects, Kinds []string
	Position                           int
}

// Item is what matching reads of one inbox item.
type Item struct {
	// Trigger is inbox_items.trigger_type, Channel its channel_id.
	Trigger, Channel string
	// Direct: the item is of a Slack direct message channel. A direct message
	// that also @mentions the owner has the kind "mention", so the kinds alone
	// do not say it.
	Direct bool
	// Project is "jira:<issue key>" or "linear:<issue key>" for a ticket,
	// "" for anything else.
	Project string
	// Messages has one entry per message the item holds, at least one.
	Messages []Message
}

// Message is the sender and the kind of one message of an item. Sender is ""
// for Jira and Linear. Both "" stands for messages nobody knows any more: a
// rule that names senders or kinds does not match it, one that names only
// channels does.
type Message struct {
	Sender string `json:"sender"`
	Kind   string `json:"kind"`
}

// triggerKinds maps the triggers of the Inbox feed (db.InboxFeedTriggers) to
// the kinds a rule names. A trigger that is not here is never matched.
var triggerKinds = map[string]string{
	"mention":                "mention",
	"dm":                     "dm",
	"thread_reply":           "thread_reply",
	"reaction":               "reaction",
	"jira_assigned":          "assigned",
	"linear_assigned":        "assigned",
	"jira_comment_mention":   "comment",
	"linear_comment_mention": "comment",
	"email_received":         "email",
}

const kindDM = "dm"

// KindOf is the kind of a trigger, "" when rules do not match that trigger.
func KindOf(trigger string) string { return triggerKinds[trigger] }

// IsKind says whether kind is one a rule can name.
func IsKind(kind string) bool {
	for _, k := range triggerKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Triggers lists the triggers rules match, sorted.
func Triggers() []string {
	out := make([]string, 0, len(triggerKinds))
	for t := range triggerKinds {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// Validate refuses a list the owner cannot save: more than MaxRules rules
// (ErrTooManyRules), or a rule with all four lists empty (ErrEmptyRule).
func Validate(rules []Rule) error {
	if len(rules) > MaxRules {
		return fmt.Errorf("%w: %d, at most %d", ErrTooManyRules, len(rules), MaxRules)
	}
	for i, r := range rules {
		if r.NamesNothing() {
			return fmt.Errorf("%w: rule %d (%q)", ErrEmptyRule, i+1, r.Label)
		}
	}
	return nil
}

// Match returns what rules decide for item: ActionTop, ActionFold or "" with
// the key of the rule that decided it.
//
// A top rule matches when any message of the item matches it. A fold rule
// matches only when every message does, so nobody's message is folded
// because of a neighbour's, and it folds a direct message only when it names
// the sender. Top beats fold; among equals the lower Position wins, then the
// earlier rule of the list.
//
// Nothing is matched for a trigger outside the Inbox feed (KindOf gives ""),
// for an item with no message, by a rule with all four lists empty, or by a
// rule whose action is neither top nor fold.
func Match(rules []Rule, item Item) (action, ruleKey string) {
	if KindOf(item.Trigger) == "" || len(item.Messages) == 0 {
		return "", ""
	}
	var best *Rule
	for i := range rules {
		r := &rules[i]
		if r.matches(item) && (best == nil || r.beats(*best)) {
			best = r
		}
	}
	if best == nil {
		return "", ""
	}
	return best.Action, best.Key
}

// NamesNothing says that all four lists are empty. No save stores such a
// rule, so one read from the database has a list that cannot be read.
func (r Rule) NamesNothing() bool {
	return len(r.Senders) == 0 && len(r.Channels) == 0 && len(r.Projects) == 0 && len(r.Kinds) == 0
}

// beats says whether r decides instead of other, which was found earlier.
func (r Rule) beats(other Rule) bool {
	if r.Action != other.Action {
		return r.Action == ActionTop
	}
	return r.Position < other.Position
}

func (r Rule) matches(item Item) bool {
	if r.NamesNothing() || !r.matchesPlace(item) {
		return false
	}
	switch r.Action {
	case ActionTop:
		return slices.ContainsFunc(item.Messages, r.matchesMessage)
	case ActionFold:
		for _, m := range item.Messages {
			direct := item.Direct || m.Kind == kindDM || item.Trigger == kindDM
			if (direct && len(r.Senders) == 0) || !r.matchesMessage(m) {
				return false
			}
		}
		return true
	}
	return false
}

// matchesPlace checks the lists that describe the item as a whole.
func (r Rule) matchesPlace(item Item) bool {
	if len(r.Channels) > 0 && (item.Channel == "" || !slices.Contains(r.Channels, item.Channel)) {
		return false
	}
	if len(r.Projects) > 0 && !slices.ContainsFunc(r.Projects, func(p string) bool { return sameProject(p, item.Project) }) {
		return false
	}
	return true
}

// matchesMessage checks the lists that describe one message.
func (r Rule) matchesMessage(m Message) bool {
	if len(r.Senders) > 0 && !slices.ContainsFunc(r.Senders, func(s string) bool { return sameSender(s, m.Sender) }) {
		return false
	}
	if len(r.Kinds) > 0 && (m.Kind == "" || !slices.Contains(r.Kinds, m.Kind)) {
		return false
	}
	return true
}

// sameProject: a rule's "jira:DEMO" is the item's "jira:DEMO-12", and not
// "linear:DEMO-12" or "jira:DEMO2-1".
func sameProject(rule, item string) bool {
	if rule == "" || item == "" {
		return false
	}
	return item == rule || strings.HasPrefix(item, rule+"-")
}

// sameSender compares a mail address in any letter case and everything else
// (a Slack id) exactly. An empty value names nobody.
func sameSender(rule, sender string) bool {
	if rule == "" || sender == "" {
		return false
	}
	if rule == sender {
		return true
	}
	return strings.Contains(rule, "@") && strings.Contains(sender, "@") && strings.EqualFold(rule, sender)
}
