package inboxsetup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// setupTables hold the setup; a save also rewrites the rules' results on the
// open items.
var setupTables = []string{"inbox_setup", "inbox_rules"}

const (
	sentenceGetOnMac    = "Couldn't read the Inbox setup: this is done on the Mac."
	sentenceOnMac       = "Couldn't save the Inbox setup: this is done on the Mac."
	sentenceNotDesktop  = "Couldn't save the Inbox setup: the owner changes it in Watchtower Desktop."
	sentenceState       = "Couldn't save the Inbox setup: Watchtower doesn't know this state."
	sentenceEmptyRule   = "Couldn't save the Inbox setup: a rule names no person, channel, project or kind."
	sentenceBadRule     = "Couldn't save the Inbox setup: a rule holds something Watchtower doesn't know."
	sentenceStale       = "The rules changed meanwhile. Look again."
	sentenceTooManyRule = "Up to 20 rules. Remove %d to go on"
)

// Register registers inbox.setup.get and inbox.setup.save. The save is the
// owner's own change (spec C24): it runs only for the signed Watchtower
// Desktop on the socket, so an agent cannot fold people's messages away.
//
// The get declares the setup's own tables only: how many items wait and the
// guesses move with every sync, and a screen that needs a live count has the
// feed.
func Register(r *tower.Registry) {
	tower.Register(r, "inbox.setup.get", get, tower.Spec{Read: true, ChangeTables: setupTables})
	tower.Register(r, "inbox.setup.save", save, tower.Spec{Idempotent: true, ChangeTables: append(slices.Clone(setupTables), "inbox_items")})
}

func get(ctx context.Context, c *tower.Ctx, _ api.InboxSetupGetRequest) (api.InboxSetupGetResponse, error) {
	if c.Origin.Transport == "hub" {
		return api.InboxSetupGetResponse{}, tower.Refuse(api.CodeUnsupported, sentenceGetOnMac)
	}
	now := c.Now()
	setup, rules, err := c.DB.InboxSetup(ctx)
	if err != nil {
		return api.InboxSetupGetResponse{}, err
	}
	out := api.InboxSetupGetResponse{
		State: setup.State, Words: setup.Words, Revision: setup.Revision,
		FreshStart: setup.FreshStart, FreshStartAt: setup.FreshStartAt,
		Rules: make([]api.InboxRule, 0, len(rules)), Guesses: []api.InboxGuess{},
	}
	for _, r := range rules {
		out.Rules = append(out.Rules, wireRule(r))
	}
	if out.Waiting, err = waiting(ctx, c.DB, now); err != nil {
		return api.InboxSetupGetResponse{}, err
	}
	if out.HasData, err = hasData(ctx, c.DB); err != nil || !out.HasData {
		return out, err
	}
	found, err := guesses(ctx, c.DB, rules, now)
	if err != nil {
		return api.InboxSetupGetResponse{}, fmt.Errorf("counting the guesses of the inbox setup: %w", err)
	}
	out.Guesses = append(out.Guesses, found...)
	return out, nil
}

func wireRule(r inboxrules.Rule) api.InboxRule {
	list := func(l []string) []string { return append([]string{}, l...) }
	return api.InboxRule{
		Key: r.Key, Action: r.Action, Label: r.Label, Origin: r.Origin,
		Senders: list(r.Senders), Channels: list(r.Channels), Projects: list(r.Projects), Kinds: list(r.Kinds),
		Unreadable: r.NamesNothing(),
	}
}

// waiting counts the open messages the owner sees as waiting: those of
// db.OpenInboxItems, folded ones left out.
func waiting(ctx context.Context, d *db.DB, now time.Time) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_items WHERE `+db.OpenInboxClause()+` AND rule_action != 'fold'`,
		now.UTC().Format(time.RFC3339)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting what waits in the inbox: %w", err)
	}
	return n, nil
}

// hasData: something is synced that a rule could be about.
func hasData(ctx context.Context, d *db.DB) (bool, error) {
	var has bool
	err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM messages) OR EXISTS (SELECT 1 FROM gmail_messages)
		OR EXISTS (SELECT 1 FROM imap_messages) OR EXISTS (SELECT 1 FROM jira_issues) OR EXISTS (SELECT 1 FROM linear_issues)`).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("looking for synced data: %w", err)
	}
	return has, nil
}

func save(ctx context.Context, c *tower.Ctx, req api.InboxSetupSaveRequest) (api.InboxSetupSaveResponse, error) {
	// Before the transaction: the check runs codesign.
	if err := ownerOnly(ctx, c.Origin); err != nil {
		return api.InboxSetupSaveResponse{}, err
	}
	if req.State != "rules" && req.State != "skipped" {
		return api.InboxSetupSaveResponse{}, tower.Refuse(api.CodeUnsupported, sentenceState)
	}
	rules := make([]inboxrules.Rule, 0, len(req.Rules))
	for _, r := range req.Rules {
		rules = append(rules, inboxrules.Rule{
			Key: r.Key, Action: r.Action, Label: r.Label, Origin: r.Origin,
			Senders: r.Senders, Channels: r.Channels, Projects: r.Projects, Kinds: r.Kinds,
		})
	}
	if req.State == "rules" && !wellFormed(rules) {
		return api.InboxSetupSaveResponse{}, tower.Refuse(api.CodeUnsupported, sentenceBadRule)
	}
	res, err := c.Write(ctx, func(tx *sql.Tx) (any, error) {
		var next int64
		var err error
		if req.State == "skipped" {
			next, err = db.SkipInboxSetupTx(ctx, tx, req.Words, req.Revision)
		} else {
			next, err = db.SaveInboxSetupTx(ctx, tx, req.State, req.Words, req.Revision, rules)
		}
		return api.InboxSetupSaveResponse{Revision: next}, err
	})
	if err != nil {
		return api.InboxSetupSaveResponse{}, refusal(err, len(rules))
	}
	return res.(api.InboxSetupSaveResponse), nil
}

// wellFormed refuses what would be saved and never work: an unknown kind, an
// empty value, an unknown action or origin, one key twice. A rule with no
// list is left to the save, which knows what is stored.
func wellFormed(rules []inboxrules.Rule) bool {
	keys := map[string]bool{}
	for _, r := range rules {
		if r.Key != "" && keys[r.Key] {
			return false
		}
		keys[r.Key] = true
		if r.NamesNothing() {
			continue
		}
		if r.Action != inboxrules.ActionTop && r.Action != inboxrules.ActionFold || r.Origin != "words" && r.Origin != "guess" ||
			slices.Contains(slices.Concat(r.Senders, r.Channels, r.Projects), "") ||
			slices.ContainsFunc(r.Kinds, func(k string) bool { return !inboxrules.IsKind(k) }) {
			return false
		}
	}
	return true
}

func ownerOnly(ctx context.Context, o tower.Origin) error {
	switch {
	case o.Transport == "hub":
		return tower.Refuse(api.CodeUnsupported, sentenceOnMac)
	case o.Desktop == nil || o.Desktop(ctx) != nil:
		return tower.Refuse(api.CodeNotPermitted, sentenceNotDesktop)
	}
	return nil
}

// refusal words the save's own refusals; any other error stays a fault.
func refusal(err error, rules int) error {
	var stale *db.ErrInboxRevisionConflict
	switch {
	case errors.As(err, &stale):
		return tower.Refuse(api.CodeChanged, sentenceStale)
	case errors.Is(err, inboxrules.ErrTooManyRules):
		return tower.Refuse(api.CodeUnsupported, fmt.Sprintf(sentenceTooManyRule, rules-inboxrules.MaxRules))
	case errors.Is(err, inboxrules.ErrEmptyRule):
		return tower.Refuse(api.CodeUnsupported, sentenceEmptyRule)
	}
	return err
}
