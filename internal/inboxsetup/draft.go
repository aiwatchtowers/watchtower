package inboxsetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inboxrules"
	"watchtower/internal/prompts"
	"watchtower/internal/replyschema"
	"watchtower/internal/tower/api"
)

// MaxWords is how many characters the owner's words may have (C55).
const MaxWords = 4000

var (
	// ErrWordsTooLong: the words are refused, never cut.
	ErrWordsTooLong = errors.New("Your words are too long: 4,000 characters at most") //nolint:staticcheck // the line the screen shows
	// ErrNothingToDraft: no words and no guess marked Important.
	ErrNothingToDraft = errors.New("there are no words and no guess marked Important")
	// ErrNoDraft: the model's answer cannot be used at all.
	ErrNoDraft = errors.New("the AI's answer could not be read")
)

// DraftInput is what the setup screen sends.
type DraftInput struct {
	Words     string      `json:"words"`
	Important []Important `json:"important"`
}

// Important is a guess the owner marked Important.
type Important struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// Draft is the check screen before anything is saved.
type Draft struct {
	Rules []api.InboxRule `json:"rules"`
	// Wishes are finished lines: what did not become a rule, and why (C51).
	Wishes []string `json:"wishes"`
}

// MakeDraft turns the owner's words and the guesses marked Important into
// rules to check, with one light-tier model call; without words there is no
// call (C53). Everything is read before the call and nothing is written.
func MakeDraft(ctx context.Context, d *db.DB, gen digest.Generator, store *prompts.Store, in DraftInput, now time.Time) (Draft, error) {
	words := strings.TrimSpace(in.Words)
	if utf8.RuneCountInString(words) > MaxWords {
		return Draft{}, ErrWordsTooLong
	}
	if words == "" && len(in.Important) == 0 {
		return Draft{}, ErrNothingToDraft
	}
	dir, err := LoadDirectory(ctx, d, now)
	if err != nil {
		return Draft{}, fmt.Errorf("inbox setup draft: %w", err)
	}
	draft := Draft{Rules: []api.InboxRule{}, Wishes: []string{}}
	if words != "" {
		data, err := draftData(words, in.Important, dir)
		if err != nil {
			return Draft{}, fmt.Errorf("inbox setup draft: %w", err)
		}
		// A failed or empty store read still hands back the built-in template.
		tmpl, _, err := prompts.Resolve(store, prompts.InboxSetup, "")
		if err != nil {
			log.Printf("inbox setup draft: prompt: %v (built-in template used)", err)
		}
		reply, _, _, err := gen.Generate(digest.WithSource(ctx, prompts.InboxSetup), tmpl, data, "")
		if err != nil {
			return Draft{}, fmt.Errorf("inbox setup draft: %w", err)
		}
		if draft, err = ParseDraft(reply, words, dir); err != nil {
			return Draft{}, err
		}
	}
	draft.addImportant(in.Important, dir)
	return draft, nil
}

// draftData is the user message: one JSON object. json.Marshal escapes '<'
// and '>', so no name or word can close the fence.
func draftData(words string, important []Important, dir Directory) (string, error) {
	type entry struct {
		N       int    `json:"n"`
		Person  string `json:"person,omitempty"`
		Also    string `json:"also,omitempty"`
		Mail    string `json:"mail,omitempty"`
		Channel string `json:"channel,omitempty"`
		Project string `json:"project,omitempty"`
	}
	data := struct {
		Words     string   `json:"words"`
		Important []string `json:"important"`
		Names     []entry  `json:"names"`
	}{Words: words, Important: []string{}, Names: []entry{}}
	for i, c := range dir.Listed {
		e := entry{N: i + 1}
		t := dir.things[thingKey(c.Kind, c.ID)]
		switch c.Kind {
		case KindPerson:
			e.Person = c.Name
			if strings.Contains(c.ID, "@") {
				e.Mail = c.ID
			} else if t != nil {
				e.Person, e.Also = t.name, t.also
			}
		case KindChannel:
			e.Channel = c.Name
		case KindProject:
			e.Project = c.Name
		}
		data.Names = append(data.Names, e)
	}
	for _, g := range important {
		if t := dir.things[thingKey(g.Kind, g.ID)]; t != nil {
			data.Important = append(data.Important, t.shown())
		}
	}
	body, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("encoding the words: %w", err)
	}
	return "=== DATA ===\n<data>\n" + string(body) + "\n</data>\n", nil
}

// draftReply is the model's answer.
type draftReply struct {
	Rules  []draftRule `json:"rules"`
	Wishes []string    `json:"wishes"`
}

type draftRule struct {
	Words    string    `json:"words"`
	Action   string    `json:"action"`
	People   []nameRef `json:"people"`
	Channels []nameRef `json:"channels"`
	Projects []nameRef `json:"projects"`
	Kinds    []string  `json:"kinds"`
}

// ReplySchemas is the shape a local model must answer the draft with.
func ReplySchemas() map[string]*jsonschema.Schema {
	s := replyschema.For[draftReply]()
	replyschema.Enum(s, "rules.action", inboxrules.ActionTop, inboxrules.ActionFold)
	replyschema.Enum(s, "rules.kinds", allKinds...)
	return map[string]*jsonschema.Schema{prompts.InboxSetup: s}
}

// ParseDraft turns the model's answer into the draft. A line that cannot be
// used becomes a wish; an error only when nothing can be read or nothing is
// in it. words are the owner's: an address counts only when it stands in
// them (C54).
func ParseDraft(reply, words string, dir Directory) (Draft, error) {
	obj, err := prompts.ExtractJSONObject(reply)
	if err != nil {
		return Draft{}, fmt.Errorf("%w: %w", ErrNoDraft, err)
	}
	var parts struct {
		Rules  []json.RawMessage `json:"rules"`
		Wishes []json.RawMessage `json:"wishes"`
	}
	if err := json.Unmarshal([]byte(obj), &parts); err != nil {
		return Draft{}, fmt.Errorf("%w: %w", ErrNoDraft, err)
	}
	draft := Draft{Rules: []api.InboxRule{}, Wishes: []string{}}
	for _, raw := range parts.Rules {
		draft.addRule(raw, words, dir)
	}
	for _, raw := range parts.Wishes {
		var wish string
		if json.Unmarshal(raw, &wish) != nil {
			wish = words
		}
		if clip(wish) != "" {
			draft.wish(cannotBeARule(wish))
		}
	}
	if len(draft.Rules) == 0 && len(draft.Wishes) == 0 {
		return Draft{}, fmt.Errorf("%w: it has no rule and no wish", ErrNoDraft)
	}
	return draft, nil
}

func (d *Draft) addRule(raw json.RawMessage, words string, dir Directory) {
	var r draftRule
	err := json.Unmarshal(raw, &r)
	if clip(r.Words) == "" {
		r.Words = words
	}
	lost := func() { d.wish(cannotBeARule(r.Words)) }
	if err != nil || (r.Action != inboxrules.ActionTop && r.Action != inboxrules.ActionFold) ||
		slices.ContainsFunc(r.Kinds, func(k string) bool { return !inboxrules.IsKind(k) }) ||
		len(r.People)+len(r.Channels)+len(r.Projects)+len(r.Kinds) == 0 {
		lost()
		return
	}
	names := map[string]string{}
	var lines []string
	ids := func(kind string, refs []nameRef) ([]string, bool) {
		out := []string{}
		var all []*thing
		for _, ref := range refs {
			found, line, err := dir.resolve(kind, ref, words)
			if err != nil {
				return nil, false
			}
			if line != "" {
				lines = append(lines, line)
			}
			for _, t := range found {
				if !slices.Contains(all, t) {
					all = append(all, t)
				}
			}
		}
		for _, t := range all {
			label := t.label(all)
			for _, id := range t.ids {
				if !slices.Contains(out, id) {
					out = append(out, id)
				}
				names[id] = label
			}
		}
		return out, true
	}
	people, ok1 := ids(KindPerson, r.People)
	channels, ok2 := ids(KindChannel, r.Channels)
	projects, ok3 := ids(KindProject, r.Projects)
	if !ok1 || !ok2 || !ok3 {
		lost()
		return
	}
	for _, l := range lines {
		d.wish(l)
	}
	// Names that were asked for and not found leave no rule: an empty list
	// would mean "any".
	if (len(r.People) > 0 && len(people) == 0) || (len(r.Channels) > 0 && len(channels) == 0) || (len(r.Projects) > 0 && len(projects) == 0) {
		return
	}
	rule := inboxrules.Rule{Action: r.Action, Senders: people, Channels: channels, Projects: projects, Kinds: []string{}}
	possible, never := []string{}, []string{}
	for _, k := range allKinds {
		if canMatch(rule, k) {
			possible = append(possible, k)
		} else if slices.Contains(r.Kinds, k) {
			never = append(never, kindName[k])
		}
	}
	for _, k := range r.Kinds {
		if slices.Contains(possible, k) && !slices.Contains(rule.Kinds, k) {
			rule.Kinds = append(rule.Kinds, k)
		}
	}
	if len(possible) == 0 || (len(r.Kinds) > 0 && len(rule.Kinds) == 0) {
		lost()
		return
	}
	if len(never) > 0 {
		d.wish(fmt.Sprintf("“%s”: the part about %s can't be a rule yet. You can ask for it later in Tune.", clip(r.Words), strings.Join(never, " and ")))
	}
	d.add(rule, "words", names)
}

// add puts a rule on the list with the label Go makes for it (C50), once.
func (d *Draft) add(r inboxrules.Rule, origin string, names map[string]string) {
	rule := api.InboxRule{
		Action: r.Action, Origin: origin, Label: db.InboxRuleLabel(r, names),
		Senders: r.Senders, Channels: r.Channels, Projects: r.Projects, Kinds: r.Kinds,
	}
	if !slices.ContainsFunc(d.Rules, func(o api.InboxRule) bool {
		return o.Action == rule.Action && sameSet(o.Senders, rule.Senders) && sameSet(o.Channels, rule.Channels) &&
			sameSet(o.Projects, rule.Projects) && sameSet(o.Kinds, rule.Kinds)
	}) {
		d.Rules = append(d.Rules, rule)
	}
}

func (d *Draft) wish(line string) {
	if !slices.Contains(d.Wishes, line) {
		d.Wishes = append(d.Wishes, line)
	}
}

// addImportant adds the guess's own rule for every mark that no top rule of
// the draft covers whole (C53).
func (d *Draft) addImportant(important []Important, dir Directory) {
	for _, g := range important {
		t := dir.things[thingKey(g.Kind, g.ID)]
		if t == nil && g.Kind == KindProject && projectName(g.ID) != "" {
			t = &thing{kind: KindProject, name: projectName(g.ID)}
		}
		if t == nil {
			d.wish("A guess you marked Important is no longer in your data.")
			continue
		}
		var guess api.InboxGuess
		switch g.Kind {
		case KindPerson:
			guess = personGuess(g.ID, 0, t.name)
		case KindChannel:
			guess = channelGuess(g.ID, 0, t.name)
		case KindProject:
			guess = projectGuess(g.ID, 0)
		}
		if !slices.ContainsFunc(d.Rules, func(r api.InboxRule) bool { return covers(r, guess.Rule) }) {
			d.Rules = append(d.Rules, guess.Rule)
		}
	}
}

// covers: r lifts everything guess would.
func covers(r, guess api.InboxRule) bool {
	wider := func(list, of []string) bool {
		return len(list) == 0 || (len(of) > 0 && !slices.ContainsFunc(of, func(v string) bool { return !slices.Contains(list, v) }))
	}
	return r.Action == inboxrules.ActionTop && wider(r.Senders, guess.Senders) && wider(r.Channels, guess.Channels) &&
		wider(r.Projects, guess.Projects) && wider(r.Kinds, guess.Kinds)
}

// allKinds are the kinds a rule can name, as the owner reads them in lines.
var allKinds = []string{"mention", "dm", "thread_reply", "reaction", "assigned", "comment", "email"}

var kindName = map[string]string{
	"mention": "mentions", "dm": "direct messages", "thread_reply": "thread replies", "reaction": "reactions",
	"assigned": "assigned tickets", "comment": "ticket comments", "email": "mail",
}

// canMatch: some item of this kind could match r (§1.2, C52). Tickets carry
// no sender and no Slack channel, mail no channel and an address, Slack no
// project; a direct message is in no channel a rule names and is folded only
// by its sender.
func canMatch(r inboxrules.Rule, kind string) bool {
	switch kind {
	case "assigned", "comment":
		return len(r.Senders) == 0 && len(r.Channels) == 0
	case "email":
		return len(r.Channels) == 0 && len(r.Projects) == 0 && (len(r.Senders) == 0 || slices.ContainsFunc(r.Senders, isAddress))
	}
	if len(r.Projects) > 0 || (len(r.Senders) > 0 && !slices.ContainsFunc(r.Senders, func(s string) bool { return !isAddress(s) })) {
		return false
	}
	return kind != "dm" || (len(r.Channels) == 0 && (r.Action == inboxrules.ActionTop || len(r.Senders) > 0))
}

func isAddress(id string) bool { return strings.Contains(id, "@") }

// label is the thing in a rule's label: how many accounts a person has
// there, and what tells it from another of the same name in the rule.
func (t *thing) label(among []*thing) string {
	label := t.shown()
	if t.where != "" && slices.ContainsFunc(among, func(o *thing) bool { return o != t && plain(o.name) == plain(t.name) }) {
		label += " (" + t.where + ")"
	}
	if len(t.ids) > 1 {
		label += fmt.Sprintf(" (%d accounts)", len(t.ids))
	}
	return label
}

func cannotBeARule(words string) string {
	return fmt.Sprintf("“%s” can't be a rule yet. You can ask for it later in Tune.", clip(words))
}

// clip is s on one line, cut to what a line of the screen can quote.
func clip(s string) string {
	const most = 160
	s = strings.Trim(strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", " ")), " "), `"“”«».,; `)
	if r := []rune(s); len(r) > most {
		return strings.TrimSpace(string(r[:most])) + "…"
	}
	return s
}

func sameSet(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(v string) bool { return !slices.Contains(b, v) })
}
