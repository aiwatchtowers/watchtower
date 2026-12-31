package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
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

const (
	defaultBackDays = 7
	maxBackDays     = 365
	// backMark in the folder says that detect --back was run on the copy.
	backMark = "detect-back.done"
)

// noModel is the generator of a pass that must ask no model.
type noModel struct{ asked int }

func (g *noModel) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.asked++
	return "", nil, "", said("no model in a rehearsal")
}

// detect is one pass of the Inbox pipeline over what the copy holds. Every
// detector reads the database alone, so all seven run without a sync. Beside
// the new items of each source stands how many stored rows it had to look at:
// without them "none" would prove nothing. --back widens that window.
func (r *rehearsal) detect(ctx context.Context) error {
	back, err := backDays(r.args)
	if err != nil {
		return err
	}
	cfg, err := r.config()
	if err != nil {
		return err
	}
	return r.writeMigrated(ctx, func(d *db.DB) error {
		since, err := r.openWindow(ctx, d, back)
		if err != nil {
			return err
		}
		owner, err := d.ResolveOwner()
		if err != nil {
			return at("reading the owner", err)
		}
		idle, err := idleSources(d, owner)
		if err != nil {
			return err
		}
		// Before the pass: what already is an item is no candidate.
		stored, reactions, err := rowsInWindow(ctx, d, owner, since)
		if err != nil {
			return err
		}
		lastItem, err := newestItem(ctx, d)
		if err != nil {
			return err
		}
		model, logged := &noModel{}, &daemonLog{}
		p := inbox.New(d, cfg, model, log.New(logged, "", 0))
		p.HoldWatermark() // no sync vouches for the data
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
		total := 0
		for i, source := range passSources {
			total += stored[source]
			r.printSource(source, stored[source], counts[i+1], idle[source])
		}
		var added, fromReactions int
		if err := d.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(trigger_type = 'reaction'), 0) FROM inbox_items WHERE id > ?`, lastItem).
			Scan(&added, &fromReactions); err != nil {
			return at("counting the new items", err)
		}
		if reactions > 0 {
			// The product holds none of these back: a reaction has no storing time.
			r.printf("slack: %d of its rows are reactions, %d new items came of reactions", reactions, fromReactions)
		}
		r.printf("new items: %d, closed by rule: %d", created, resolved)
		switch {
		case troubles > 0:
			return said(fmt.Sprintf("%d lines of the pipeline's log tell of an error", troubles))
		case model.asked > 0:
			return said("a detector asked a model")
		case counts[0] != strconv.Itoa(created) || added != created:
			return said(fmt.Sprintf("the pass says %d new items, and %d are stored", created, added))
		case back > 0 && total == 0:
			return said("no source has a stored row in the window: the pass proves nothing")
		case back > 0 && added > fromReactions: // all of it was stored before the clearing
			return said(fmt.Sprintf("%d new items came of something else than a reaction", added-fromReactions))
		}
		return nil
	})
}

func (r *rehearsal) printSource(source string, rows int, created, idle string) {
	if rows == 0 && created == "0" {
		if idle == "" {
			idle = "no stored row in the window"
		}
		r.printf("%s: nothing to look at (%s)", source, idle)
		return
	}
	note := ""
	if idle != "" {
		note = " (" + idle + ")"
	}
	r.printf("%s: %d stored rows in the window, %s new items%s", source, rows, created, note)
}

// backDays is the N of --back [N]; 0 without the flag.
func backDays(args []string) (int, error) {
	usage := said(fmt.Sprintf("detect takes --back [days], from 1 to %d, %d without a number", maxBackDays, defaultBackDays))
	switch {
	case len(args) == 0:
		return 0, nil
	case args[0] != "--back" || len(args) > 2:
		return 0, usage
	case len(args) == 1:
		return defaultBackDays, nil
	}
	days, err := strconv.Atoi(args[1])
	if err != nil || days < 1 || days > maxBackDays {
		return 0, usage
	}
	return days, nil
}

// openWindow returns the moment the pass looks back to: the watermark, moved
// back by days first. It moves only on a copy whose Inbox is cleared: before
// that, new items for old rows are right and would say nothing.
func (r *rehearsal) openWindow(ctx context.Context, d *db.DB, days int) (time.Time, error) {
	none := time.Time{}
	ts, err := d.GetInboxLastProcessedTS()
	if err != nil {
		return none, at("reading the watermark", err)
	}
	since := time.Unix(int64(ts), 0)
	if ts == 0 { // the pipeline's own default
		r.printf("the copy has no watermark")
		since = time.Now().AddDate(0, 0, -inbox.DefaultLookbackDays)
	}
	if days > 0 {
		state, err := readClearing(ctx, d)
		if err != nil {
			return none, err
		}
		if state.state != "done" {
			return none, said("--back is for a copy whose Inbox is cleared: run clear first")
		}
		// A pass leaves its items, which hide what a second one would find.
		mark, err := os.OpenFile(filepath.Join(r.folder, backMark), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			return none, said("detect --back was already run on this copy: clone a cleared copy again")
		}
		if err == nil {
			err = mark.Close()
		}
		if err != nil {
			return none, at("marking the copy", err)
		}
		since = since.Add(-time.Duration(days) * 24 * time.Hour) // not AddDate: a day has 23 or 25 hours when the clocks change
		if err := d.SetInboxLastProcessedTS(float64(since.Unix())); err != nil {
			return none, at("moving the watermark back", err)
		}
		r.printf("the watermark of the copy is moved back by %d days", days)
	}
	r.printf("the pass looks back: %.1f hours", time.Since(since).Hours())
	return since, nil
}

func newestItem(ctx context.Context, d *db.DB) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM inbox_items`).Scan(&id)
	return id, at("reading the newest item", err)
}

// rowsInWindow counts, by source, the rows stored since then that the
// detector takes for the owner's, by the product's own reads where they are
// exported, before it asks what is remembered. reactions are those of Slack's
// rows that are a reaction.
func rowsInWindow(ctx context.Context, d *db.DB, owner db.Owner, since time.Time) (rows map[string]int, reactions int, err error) {
	rows = map[string]int{}
	if rows["slack"], reactions, err = slackRows(d, float64(since.Unix())); err != nil {
		return nil, 0, at("counting the Slack rows", err)
	}
	iso, trackerISO := since.UTC().Format(time.RFC3339), db.FormatJiraTime(since)
	if rows["jira"], err = jiraRows(ctx, d, owner, trackerISO); err != nil {
		return nil, 0, at("counting the Jira rows", err)
	}
	if rows["linear"], err = linearRows(d, owner, trackerISO); err != nil {
		return nil, 0, at("counting the Linear rows", err)
	}
	if owner.Email != "" {
		var n int
		if err = d.QueryRowContext(ctx, `SELECT count(*) FROM calendar_events WHERE synced_at > ? OR updated_at > ? OR time_changed_at > ?`,
			iso, iso, iso).Scan(&n); err != nil {
			return nil, 0, at("counting the events", err)
		}
		rows["calendar"] = n
	}
	if rows["gmail"], rows["imap"], err = mailRows(d, iso); err != nil {
		return nil, 0, at("counting the mail", err)
	}
	var briefs int
	if err = d.QueryRowContext(ctx, `SELECT count(*) FROM briefings WHERE created_at > ?`, iso).Scan(&briefs); err != nil {
		return nil, 0, at("counting the briefs", err)
	}
	rows["watchtower"] = briefs
	return rows, reactions, nil
}

func slackRows(d *db.DB, since float64) (rows, reactions int, err error) {
	accounts, err := d.ListEnabledSlackAccounts()
	if err != nil {
		return 0, 0, err
	}
	for _, a := range accounts {
		if a.CurrentUserID == "" {
			continue
		}
		for _, find := range []func(int64, string, float64) ([]db.InboxCandidate, error){
			d.FindPendingMentions, d.FindPendingDMs, d.FindThreadRepliesToUser,
		} {
			found, err := find(a.ID, a.CurrentUserID, since)
			if err != nil {
				return 0, 0, err
			}
			rows += len(found)
		}
		found, err := d.FindReactionRequests(a.ID, a.CurrentUserID, since)
		if err != nil {
			return 0, 0, err
		}
		reactions += len(found)
	}
	return rows + reactions, reactions, nil
}

// jiraRows are the issues assigned to the owner and the comments that name
// them, by the rules of detectJira.
func jiraRows(ctx context.Context, d *db.DB, owner db.Owner, since string) (int, error) {
	assignee := owner.JiraAccountID
	if assignee == "" {
		assignee = owner.SlackUserID
	}
	if assignee == "" {
		return 0, nil
	}
	var issues, comments int
	if err := d.QueryRowContext(ctx, `SELECT count(*) FROM jira_issues WHERE assignee_account_id = ? AND updated_at > ?`,
		assignee, since).Scan(&issues); err != nil {
		return 0, err
	}
	_, rawSlackID, namespaced := strings.Cut(owner.SlackUserID, ":")
	if !namespaced {
		rawSlackID = owner.SlackUserID
	}
	err := d.QueryRowContext(ctx, `
		WITH me(id) AS (
			SELECT ? UNION
			SELECT jira_account_id FROM jira_user_map WHERE slack_user_id IN (?, ?) AND slack_user_id != '')
		SELECT count(*) FROM jira_comments c WHERE c.created_at > ?
			AND EXISTS (SELECT 1 FROM me WHERE me.id != '' AND instr(c.body_text, '[~' || me.id || ']') > 0)`,
		owner.JiraAccountID, owner.SlackUserID, rawSlackID, since).Scan(&comments)
	return issues + comments, err
}

func linearRows(d *db.DB, owner db.Owner, since string) (int, error) {
	ids, err := d.OwnerLinearIDs(owner)
	if err != nil {
		return 0, err
	}
	f := db.TrackerIssueFilter{Tracker: db.TrackerLinear, UpdatedAfter: since, AssigneeIDs: ids}
	if len(ids) == 0 {
		if owner.SlackUserID == "" {
			return 0, nil
		}
		f.AssigneeSlackID = owner.SlackUserID
	}
	issues, err := d.ListTrackerIssues(f)
	if err != nil {
		return 0, err
	}
	comments, err := d.LinearCommentsMentioning(ids, since)
	return len(issues) + len(comments), err
}

// mailRows are the mails to an account's own address.
func mailRows(d *db.DB, since string) (gmail, imap int, err error) {
	names := func(address string, lists ...string) bool {
		return address != "" && strings.Contains(strings.ToLower(strings.Join(lists, " ")), strings.ToLower(address))
	}
	google, err := d.ListGoogleAccounts()
	if err != nil {
		return 0, 0, err
	}
	for _, a := range google {
		if !a.GmailEnabled {
			continue
		}
		mails, err := d.GmailMessagesSyncedAfter(a.ID, since)
		if err != nil {
			return 0, 0, err
		}
		for _, m := range mails {
			if !strings.EqualFold(m.FromEmail, a.Email) && names(a.Email, m.ToJSON, m.CcJSON) {
				gmail++
			}
		}
	}
	others, err := d.ListEmailAccounts()
	if err != nil {
		return 0, 0, err
	}
	for _, a := range others {
		mails, err := d.ImapMessagesSyncedAfter(a.ID, since)
		if err != nil {
			return 0, 0, err
		}
		for _, m := range mails {
			if names(a.EmailAddress, m.ToJSON, m.CcJSON) {
				imap++
			}
		}
	}
	return gmail, imap, nil
}

// idleSources names the sources whose detector returns without a word on this
// copy, and why.
func idleSources(d *db.DB, owner db.Owner) (map[string]string, error) {
	const doing = "reading the accounts"
	idle := map[string]string{}
	slack, err := d.ListEnabledSlackAccounts()
	if err != nil {
		return nil, at(doing, err)
	}
	unnamed := 0
	for _, a := range slack {
		if a.CurrentUserID == "" {
			unnamed++
		}
	}
	if unnamed > 0 {
		idle["slack"] = fmt.Sprintf("%d of %d accounts name no owner", unnamed, len(slack))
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
