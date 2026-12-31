package main

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inbox"
)

// passLine is the summary the pipeline logs at the end of a pass: the new
// items of each source, in this order.
var passLine = regexp.MustCompile(`^inbox: \+(\d+) new \(S(\d+) J(\d+) L(\d+) C(\d+) G(\d+) M(\d+) T(\d+)\), \d+ auto-resolved, \d+ auto-archived$`)

var passSources = []string{"slack", "jira", "linear", "calendar", "gmail", "imap", "watchtower"}

// noModel is the generator of a pass that must ask no model.
type noModel struct{ asked int }

func (g *noModel) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.asked++
	return "", nil, "", said("no model in a rehearsal")
}

// detect is one pass of the Inbox pipeline over what the copy holds. Every
// detector reads the database alone, so all seven run without a sync; what
// one has nothing to look at is said. The watermark stays: no sync vouches for
// the data.
func (r *rehearsal) detect(ctx context.Context) error {
	cfg, err := r.config()
	if err != nil {
		return err
	}
	return r.writeMigrated(ctx, func(d *db.DB) error {
		if err := r.printWindow(d); err != nil {
			return err
		}
		idle, err := idleSources(d)
		if err != nil {
			return err
		}
		lastItem, err := newestItem(ctx, d)
		if err != nil {
			return err
		}
		model, logged := &noModel{}, &daemonLog{}
		p := inbox.New(d, cfg, model, log.New(logged, "", 0))
		p.HoldWatermark()
		created, resolved, err := p.Run(ctx)
		if err != nil {
			return at("detecting", err)
		}
		var counts []string
		troubles := 0
		for _, line := range logged.lines {
			if m := passLine.FindStringSubmatch(line.text); m != nil {
				counts = m[1:]
			} else if strings.Contains(line.text, "error") {
				troubles++
			}
		}
		if counts == nil {
			return said("the pass did not run: no owner is known on this copy")
		}
		for i, source := range passSources {
			note := ""
			if why := idle[source]; why != "" {
				note = " (nothing to look at: " + why + ")"
			}
			r.printf("new items, %s: %s%s", source, counts[i+1], note)
		}
		r.printf("new items: %d, closed by rule: %d", created, resolved)
		var stored int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM inbox_items WHERE id > ?`, lastItem).Scan(&stored); err != nil {
			return at("counting the new items", err)
		}
		switch {
		case troubles > 0:
			return said(fmt.Sprintf("%d lines of the pipeline's log tell of an error", troubles))
		case model.asked > 0:
			return said("a detector asked a model")
		case counts[0] != strconv.Itoa(created) || stored != created:
			return said(fmt.Sprintf("the pass says %d new items, and %d are stored", created, stored))
		}
		return nil
	})
}

func newestItem(ctx context.Context, d *db.DB) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM inbox_items`).Scan(&id)
	return id, at("reading the newest item", err)
}

// printWindow says how far back the pass looks: what was stored before that
// is not looked at, whatever is remembered of it.
func (r *rehearsal) printWindow(d *db.DB) error {
	ts, err := d.GetInboxLastProcessedTS()
	if err != nil {
		return at("reading the watermark", err)
	}
	if ts == 0 {
		r.printf("the pass looks back: %d days (no watermark)", inbox.DefaultLookbackDays)
		return nil
	}
	r.printf("the pass looks back: %.1f hours", time.Since(time.Unix(int64(ts), 0)).Hours())
	return nil
}

// idleSources names the sources whose detector has nothing to look at on this
// copy, and why, by the conditions the detectors return on without a word.
func idleSources(d *db.DB) (map[string]string, error) {
	const doing = "reading the accounts"
	idle := map[string]string{}
	owner, err := d.ResolveOwner()
	if err != nil {
		return nil, at(doing, err)
	}
	slack, err := d.ListEnabledSlackAccounts()
	if err != nil {
		return nil, at(doing, err)
	}
	named := 0
	for _, a := range slack {
		if a.CurrentUserID != "" {
			named++
		}
	}
	if named < len(slack) {
		idle["slack"] = fmt.Sprintf("%d of %d accounts name no owner", len(slack)-named, len(slack))
	}
	if len(slack) == 0 {
		idle["slack"] = "no account"
	}
	if owner.JiraAccountID == "" && owner.SlackUserID == "" {
		idle["jira"] = "the owner has no Jira or Slack id"
	}
	linear, err := d.OwnerLinearIDs(owner)
	if err != nil {
		return nil, at(doing, err)
	}
	if len(linear) == 0 && owner.SlackUserID == "" {
		idle["linear"] = "the owner has no Linear or Slack id"
	}
	if owner.Email == "" {
		idle["calendar"] = "the owner has no address"
	}
	google, err := d.ListGoogleAccounts()
	if err != nil {
		return nil, at(doing, err)
	}
	idle["gmail"] = "no account with mail"
	for _, a := range google {
		if a.GmailEnabled {
			delete(idle, "gmail")
		}
	}
	mail, err := d.ListEmailAccounts()
	if err != nil {
		return nil, at(doing, err)
	}
	idle["imap"] = "no account with an address"
	for _, a := range mail {
		if a.EmailAddress != "" {
			delete(idle, "imap")
		}
	}
	return idle, nil
}
