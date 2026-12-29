package inboxsetup

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
	"watchtower/internal/tower/api"
)

// The kinds of a guess and of a candidate.
const (
	KindPerson  = "person"
	KindChannel = "channel"
	KindProject = "project"
)

// When a guess is shown (spec §1.5, D25). A wrong guess is worse than none,
// so one burst, one thread or one incident must not be enough.
const (
	minAnswers  = 5
	minMentions = 3
	minDays     = 2 // for people and channels
	minTickets  = 2
)

// Guesses counts what looks important to the owner in the 14 days before
// now: at most one person, one channel and one project, the largest of each,
// a tie going to the most recent. One that a saved rule already names is
// left out (C26). Weak data gives no guess. Days are days in now's location.
func Guesses(ctx context.Context, d *db.DB, now time.Time) ([]api.InboxGuess, error) {
	_, rules, err := d.InboxSetup(ctx)
	if err != nil {
		return nil, err
	}
	return guesses(ctx, d, rules, now)
}

func guesses(ctx context.Context, d *db.DB, rules []inboxrules.Rule, now time.Time) ([]api.InboxGuess, error) {
	owners, err := slackOwners(d)
	if err != nil {
		return nil, err
	}
	act, err := readSlack(ctx, d, owners, now)
	if err != nil {
		return nil, err
	}
	people, err := readPeople(ctx, d, owners)
	if err != nil {
		return nil, err
	}
	channels, err := readChannels(ctx, d)
	if err != nil {
		return nil, err
	}
	owner, err := d.ResolveOwner()
	if err != nil {
		return nil, err
	}
	projects, err := readProjects(ctx, d, owner, now)
	if err != nil {
		return nil, err
	}

	named := namedByRules(rules)
	var out []api.InboxGuess
	if g, ok := largest(act.answers, func(id string, t *tally) bool {
		return t.count >= minAnswers && len(t.days) >= minDays && people[id] != "" && !named[id]
	}); ok {
		out = append(out, personGuess(g, act.answers[g].count, people[g]))
	}
	if g, ok := largest(act.mentions, func(id string, t *tally) bool {
		return t.count >= minMentions && len(t.days) >= minDays && channels[id].name != "" && !named[id]
	}); ok {
		out = append(out, channelGuess(g, act.mentions[g].count, channels[g].name))
	}
	assigned := tallies{}
	for id, p := range projects {
		assigned[id] = &p.assigned
	}
	if g, ok := largest(assigned, func(id string, t *tally) bool { return t.count >= minTickets && !named[id] }); ok {
		out = append(out, projectGuess(g, assigned[g].count))
	}
	return out, nil
}

// largest is the id with the most events among those ok lets through; a tie
// goes to the most recent, then to the lower id, so the answer is stable.
func largest(ts tallies, ok func(id string, t *tally) bool) (string, bool) {
	best := ""
	for id, t := range ts {
		if !ok(id, t) {
			continue
		}
		if best == "" || cmp.Or(cmp.Compare(ts[best].count, t.count), ts[best].last.Compare(t.last), cmp.Compare(id, best)) < 0 {
			best = id
		}
	}
	return best, best != ""
}

// namedByRules is every person, channel and project the rules name.
func namedByRules(rules []inboxrules.Rule) map[string]bool {
	named := map[string]bool{}
	for _, r := range rules {
		for _, id := range slices.Concat(r.Senders, r.Channels, r.Projects) {
			named[id] = true
		}
	}
	return named
}

func personGuess(id string, count int, name string) api.InboxGuess {
	r := guessRule("Messages to you from " + name)
	r.Senders = []string{id}
	return api.InboxGuess{Kind: KindPerson, ID: id, Name: name, Count: count, Rule: r}
}

func channelGuess(id string, count int, name string) api.InboxGuess {
	r := guessRule("Messages to you in #" + name)
	r.Channels = []string{id}
	return api.InboxGuess{Kind: KindChannel, ID: id, Name: name, Count: count, Rule: r}
}

func projectGuess(id string, count int) api.InboxGuess {
	name := projectName(id)
	r := guessRule("Tickets assigned to you in " + name)
	r.Projects, r.Kinds = []string{id}, []string{inboxrules.KindOf("jira_assigned")}
	return api.InboxGuess{Kind: KindProject, ID: id, Name: name, Count: count, Rule: r}
}

func guessRule(label string) api.InboxRule {
	return api.InboxRule{
		Action: inboxrules.ActionTop, Origin: "guess", Label: label,
		Senders: []string{}, Channels: []string{}, Projects: []string{}, Kinds: []string{},
	}
}

// Candidate is one person, channel or project a rule can name.
type Candidate struct {
	Kind, ID, Name string
	// Count is the messages a person wrote to the owner, a channel's
	// messages, or a project's updated tickets.
	Count  int
	LastAt time.Time
}

// How many names of each kind the model is given.
const (
	maxPeople    = 50
	maxAddresses = 15
	maxChannels  = 50
	maxProjects  = 30
)

// Candidates are the names the setup draft may use (spec §1.5, C27), of the
// 14 days before now: the people who wrote to the owner in Slack, answered
// or not, the mail addresses that did, the channels the owner is in, and the
// tracker projects. The most active come first in each kind: people and
// addresses by the days they wrote on, then by messages; channels that
// mention the owner before the others; projects with tickets assigned to the
// owner before the others.
func Candidates(ctx context.Context, d *db.DB, now time.Time) ([]Candidate, error) {
	owners, err := slackOwners(d)
	if err != nil {
		return nil, err
	}
	act, err := readSlack(ctx, d, owners, now)
	if err != nil {
		return nil, err
	}
	people, err := readPeople(ctx, d, owners)
	if err != nil {
		return nil, err
	}
	var persons []ranked
	for id, t := range act.wrote {
		if name := people[id]; name != "" {
			persons = append(persons, ranked{Candidate{KindPerson, id, name, t.count, t.last}, len(t.days)})
		}
	}
	mail, err := readMail(ctx, d, now)
	if err != nil {
		return nil, err
	}
	var addresses []ranked
	for addr, s := range mail {
		addresses = append(addresses, ranked{Candidate{KindPerson, addr, cmp.Or(s.name, addr), s.count, s.last}, len(s.days)})
	}
	channels, err := channelCandidates(ctx, d, owners, act.mentions, now)
	if err != nil {
		return nil, err
	}
	owner, err := d.ResolveOwner()
	if err != nil {
		return nil, err
	}
	tickets, err := readProjects(ctx, d, owner, now)
	if err != nil {
		return nil, err
	}
	var projects []ranked
	for id, p := range tickets {
		projects = append(projects, ranked{Candidate{KindProject, id, projectName(id), p.all.count, p.all.last}, p.assigned.count})
	}
	return slices.Concat(top(persons, maxPeople), top(addresses, maxAddresses), top(channels, maxChannels), top(projects, maxProjects)), nil
}

// ranked is a candidate and what it is ordered by before its Count.
type ranked struct {
	Candidate
	first int
}

func top(list []ranked, limit int) []Candidate {
	slices.SortFunc(list, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.first, a.first), cmp.Compare(b.Count, a.Count), b.LastAt.Compare(a.LastAt), cmp.Compare(a.ID, b.ID))
	})
	out := make([]Candidate, 0, min(len(list), limit))
	for _, r := range list[:min(len(list), limit)] {
		out = append(out, r.Candidate)
	}
	return out
}

func channelCandidates(ctx context.Context, d *db.DB, owners []slackOwner, mentions tallies, now time.Time) ([]ranked, error) {
	channels, err := readChannels(ctx, d)
	if err != nil {
		return nil, err
	}
	live := map[int64]bool{}
	for _, o := range owners {
		live[o.account] = true
	}
	rows, err := d.QueryContext(ctx, `SELECT channel_id, COUNT(*), MAX(ts_unix) FROM messages INDEXED BY idx_messages_ts_unix
		WHERE ts_unix >= ? AND ts_unix <= ? AND is_deleted = 0 GROUP BY +channel_id`, now.Add(-window).Unix(), now.Unix())
	if err != nil {
		return nil, fmt.Errorf("counting the channels: %w", err)
	}
	defer rows.Close()
	var out []ranked
	for rows.Next() {
		var id string
		var n int
		var last float64
		if err := rows.Scan(&id, &n, &last); err != nil {
			return nil, fmt.Errorf("counting the channels: %w", err)
		}
		c := channels[id]
		named := 0
		if t := mentions[id]; t != nil {
			named = t.count
		}
		if c.name == "" || !live[accountOf(id)] || (!c.member && named == 0) {
			continue
		}
		out = append(out, ranked{Candidate{KindChannel, id, c.name, n, time.Unix(int64(last), 0).In(now.Location())}, named})
	}
	return out, rows.Err()
}
