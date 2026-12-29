package inboxsetup

import (
	"context"
	"fmt"
	"strings"

	"watchtower/internal/db"
	watchtowerslack "watchtower/internal/slack"
)

// slackbot is Slack's own bot; its user row does not say it is one.
const slackbot = "USLACKBOT"

// readPeople is the name of every Slack person a rule may name: bots,
// deactivated people and the owner, under the id of any connected account,
// are left out.
func readPeople(ctx context.Context, d *db.DB, owners []slackOwner) (map[string]string, error) {
	self := map[string]bool{slackbot: true}
	for _, o := range owners {
		self[rawID(o.user)] = true
	}
	rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(NULLIF(display_name, ''), NULLIF(real_name, ''), name)
		FROM users WHERE COALESCE(is_bot_override, is_bot) = 0 AND is_deleted = 0`)
	if err != nil {
		return nil, fmt.Errorf("reading the names of people: %w", err)
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("reading the names of people: %w", err)
		}
		if !self[rawID(id)] {
			names[id] = name
		}
	}
	return names, rows.Err()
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

func rawID(id string) string {
	_, raw, _ := watchtowerslack.SplitAccountID(id)
	return raw
}

func accountOf(id string) int64 {
	account, _, _ := watchtowerslack.SplitAccountID(id)
	return account
}
