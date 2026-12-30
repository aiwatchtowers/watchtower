package inboxsetup

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"watchtower/internal/db"
	watchtowerslack "watchtower/internal/slack"
)

// slackbot is Slack's own bot; its user row does not say it is one.
const slackbot = "USLACKBOT"

// profile is what Slack says about one person.
type profile struct{ display, real, username, email string }

// fullName is the name that tells namesakes apart: the display name may be
// only "Boris".
func (p profile) fullName() string { return cmp.Or(p.real, p.display, p.username) }

// readPeople is the name of every Slack person a rule may name, as Slack
// shows it.
func readPeople(ctx context.Context, d *db.DB) (map[string]string, error) {
	profiles, err := readProfiles(ctx, d)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(profiles))
	for id, p := range profiles {
		names[id] = cmp.Or(p.display, p.real, p.username)
	}
	return names, nil
}

// readProfiles is every Slack person a rule may name: bots, deactivated
// people and the owner, under the id of any account ever connected, are left
// out, and so is a person whose profile is not synced yet: the name is then
// only an id, and nothing says it is not a bot.
func readProfiles(ctx context.Context, d *db.DB) (map[string]profile, error) {
	accounts, err := d.ListSlackAccounts()
	if err != nil {
		return nil, err
	}
	self := map[string]bool{slackbot: true}
	for _, a := range accounts {
		if a.CurrentUserID != "" {
			self[watchtowerslack.RawID(a.CurrentUserID)] = true
		}
	}
	rows, err := d.QueryContext(ctx, `SELECT id, display_name, real_name, name, email
		FROM users WHERE COALESCE(is_bot_override, is_bot) = 0 AND is_deleted = 0 AND is_stub = 0`)
	if err != nil {
		return nil, fmt.Errorf("reading the names of people: %w", err)
	}
	defer rows.Close()
	out := map[string]profile{}
	for rows.Next() {
		var id string
		var p profile
		if err := rows.Scan(&id, &p.display, &p.real, &p.username, &p.email); err != nil {
			return nil, fmt.Errorf("reading the names of people: %w", err)
		}
		if !self[watchtowerslack.RawID(id)] {
			out[id] = p
		}
	}
	return out, rows.Err()
}

type channel struct {
	name   string
	member bool
}

// readChannels is every public and private channel that is not archived. A
// direct message is not a channel a rule names.
func readChannels(ctx context.Context, d *db.DB) (map[string]channel, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, name, is_member FROM channels
		WHERE type IN ('public', 'private') AND is_archived = 0`)
	if err != nil {
		return nil, fmt.Errorf("reading the channels: %w", err)
	}
	defer rows.Close()
	out := map[string]channel{}
	for rows.Next() {
		var id string
		var c channel
		if err := rows.Scan(&id, &c.name, &c.member); err != nil {
			return nil, fmt.Errorf("reading the channels: %w", err)
		}
		out[id] = c
	}
	return out, rows.Err()
}

// projectName is the key of "jira:KEY" or "linear:KEY".
func projectName(id string) string {
	_, key, _ := strings.Cut(id, ":")
	return key
}

func accountOf(id string) int64 {
	account, _, _ := watchtowerslack.SplitAccountID(id)
	return account
}
