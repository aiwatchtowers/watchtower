package builtin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/automations"
	"watchtower/internal/automations/blocks"
	"watchtower/internal/db"
)

// SlotWaitingForMe is Waiting for me's slot, right after the attention
// detector (phaseInbox).
const SlotWaitingForMe Slot = "waiting_for_me"

// Waiting for me's read limits.
const (
	// WaitingLimit is how many open items attention.waiting returns, the
	// Desktop's InboxQueries.openMessageLimit.
	WaitingLimit = 200
	// WaitingTextRunes caps an item's text.
	WaitingTextRunes = 300
	// waitingNameRunes caps an item's who and where, so "<who> in <where>"
	// stays within a list row's title.
	waitingNameRunes = 120
	// waitingBudgetBytes bounds the JSON size of every item's shown strings
	// together, below the block document's cap (blocks.MaxBlocksBytes):
	// each row gets an even share, and its text gets what the row's other
	// strings leave of it.
	waitingBudgetBytes = 100 << 10
	// waitingRowOverhead is a row's JSON besides its strings: the keys,
	// badge, tone, ref and the title's joiner.
	waitingRowOverhead = 160
)

// ReadPrimitives are the built-ins' read primitives
// (automations.ReadPrimitiveNames) over d: what every executor and dry run
// carries, since a dry run calls them.
func ReadPrimitives(d *db.DB, now func() time.Time) map[string]automations.PrimitiveFunc {
	out := WaitingPrimitives(d, now)
	maps.Copy(out, ApprovalsPrimitives(d, now))
	return out
}

// WaitingPrimitives returns attention.waiting over d: the open attention
// items (db.OpenInboxItems: none a rule folds, the raised ones first, then
// newest first, at most WaitingLimit) as
// {status: "done", items: [{id, who, where, text, trigger, permalink, at,
// age, age_hours, count, count_label}]}. It reads only and calls no model.
// now is the clock the open check and the ages use.
func WaitingPrimitives(d *db.DB, now func() time.Time) map[string]automations.PrimitiveFunc {
	return map[string]automations.PrimitiveFunc{
		automations.PrimitiveAttentionWaiting: func(ctx context.Context, _ automations.PrimitiveCall) (automations.PrimitiveResult, error) {
			if d == nil {
				return automations.PrimitiveResult{}, errNotWired
			}
			at := now()
			open, err := d.OpenInboxItems(ctx, at, WaitingLimit)
			if err != nil {
				return automations.PrimitiveResult{}, err
			}
			items, err := waitingItems(d.InboxMentionSenderNames, open, at)
			if err != nil {
				return automations.PrimitiveResult{}, err
			}
			return automations.PrimitiveResult{Status: "done", Fields: map[string]any{"items": items}}, nil
		},
	}
}

// WaitingFingerprint hashes what attention.waiting returns at now, as the
// row shows it: every item's fields but its exact stamp and hours, with
// whether its row is past 24 hours instead. Equal fingerprints mean the
// shipped recipe would write the same artifact, so a quiet cycle can skip
// the run.
func WaitingFingerprint(ctx context.Context, d *db.DB, now time.Time) (string, error) {
	open, err := d.OpenInboxItems(ctx, now, WaitingLimit)
	if err != nil {
		return "", err
	}
	items, err := waitingItems(d.InboxMentionSenderNames, open, now)
	if err != nil {
		return "", err
	}
	shown := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m := it.(map[string]any)
		shown = append(shown, map[string]any{"id": m["id"], "who": m["who"], "where": m["where"], "text": m["text"],
			"trigger": m["trigger"], "permalink": m["permalink"], "age": m["age"], "warning": m["age_hours"].(int) >= 24,
			"count": m["count"], "count_label": m["count_label"]})
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// senderNames resolves the senders of mentions values to their names
// (db.InboxMentionSenderNames, or its Tx twin inside a caller's read).
type senderNames func(mentions ...string) (map[string]string, error)

// WaitingDocument is the card the shipped Waiting for me recipe writes for
// open at now: the same rows, words and byte budget, without a run. The
// feed shows it when the stored card lacks an item it should list (quiet
// start C19). TestWaitingDocument_SameAsTheShippedRecipe holds the two
// together.
func WaitingDocument(open []db.OpenInboxItem, now time.Time, names senderNames) (blocks.Document, error) {
	items, err := waitingItems(names, open, now)
	if err != nil {
		return blocks.Document{}, err
	}
	rows := make([]blocks.ListRow, 0, len(items))
	for _, it := range items {
		rows = append(rows, waitingRow(it.(map[string]any)))
	}
	list := &blocks.List{Rows: rows, Empty: waitingEmpty}
	return blocks.Document{V: blocks.Version, Blocks: []blocks.Block{{Type: blocks.TypeList, List: list}}}, nil
}

// waitingEmpty is the recipe's line for a list with no rows.
const waitingEmpty = "Nobody is waiting on you"

// waitingRow is the recipe's row of one attention.waiting item (its
// titleOf and rows).
func waitingRow(item map[string]any) blocks.ListRow {
	str := func(key string) string { s, _ := item[key].(string); return s }
	row := blocks.ListRow{Title: str("who"), Subtitle: str("text"), Link: str("permalink"), Actions: []db.InboxAction{},
		Ref: &blocks.Ref{Kind: blocks.RefInboxItem, ID: item["id"].(int64)}}
	if row.Title == "" {
		row.Title = "Someone"
	}
	if where, trigger := str("where"), str("trigger"); where != "" {
		joiner := " in "
		if strings.HasPrefix(trigger, "jira_") || strings.HasPrefix(trigger, "linear_") || trigger == "email_received" {
			joiner = " — "
		}
		row.Title += joiner + where
	}
	if age := str("age"); age != "" {
		row.Badge = &blocks.Badge{Text: age}
	}
	if item["count"].(int) > 1 {
		label := str("count_label")
		if row.Subtitle != "" {
			label += " · " + row.Subtitle
		}
		row.Subtitle = label
	}
	if item["age_hours"].(int) >= 24 {
		row.Tone = "warning"
	}
	return row
}

// waitingItems is the script's view of open: who and where as the Desktop's
// HomeFeedQueries.who / whereText word them. names reads the senders' names.
func waitingItems(names senderNames, open []db.OpenInboxItem, now time.Time) ([]any, error) {
	var raws []string
	for _, o := range open {
		raws = append(raws, o.Mentions)
	}
	named, err := names(raws...)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(open))
	share := waitingBudgetBytes / max(len(open), 1)
	for _, o := range open {
		mentions, _ := db.ParseInboxMentions(o.Mentions)
		count := len(mentions) + o.MentionsEarlier
		label := ""
		if count > 1 {
			label = db.InboxMentionCountLabel(mentions, o.MentionsEarlier)
		} else {
			count = 1
		}
		who := waitingWho(o, count > 1, mentions, named)
		at := parseStamp(o.At)
		hours := 0
		if !at.IsZero() && now.After(at) {
			hours = int(now.Sub(at) / time.Hour)
		}
		age := ageText(at, now)
		who = clipJSON(clipRunes(who, waitingNameRunes), share/4)
		where := clipJSON(clipRunes(waitingWhere(o), waitingNameRunes), share/4)
		link := webLink(o.Permalink)
		if jsonLen(link) > share/4 {
			link = ""
		}
		left := share - waitingRowOverhead - jsonLen(who) - jsonLen(where) - jsonLen(link) - jsonLen(label) - jsonLen(age)
		text := clipJSON(clipRunes(strings.Join(strings.Fields(o.Snippet), " "), WaitingTextRunes), left)
		items = append(items, map[string]any{
			"id":          int64(o.ID),
			"who":         who,
			"where":       where,
			"text":        text,
			"trigger":     o.TriggerType,
			"permalink":   link,
			"at":          o.At,
			"age":         age,
			"age_hours":   hours,
			"count":       count,
			"count_label": label,
		})
	}
	return items, nil
}

// waitingWho is the item's sender, in HomeFeedQueries.who's order: the
// issue key for Jira and Linear, the address for mail, a folded item's
// senders, else the Slack user's name.
func waitingWho(o db.OpenInboxItem, folded bool, mentions []db.InboxMention, names map[string]string) string {
	switch t := o.TriggerType; {
	case strings.HasPrefix(t, "jira_"), strings.HasPrefix(t, "linear_"):
		return o.ChannelID
	case t == "email_received":
		return o.SenderUserID
	case folded:
		return db.InboxMentionSenders(mentions, names)
	}
	return o.SenderName
}

// waitingWhere is where the item happened: "assigned to you" or "mentioned
// you" for a tracker, the subject for mail, "a DM" or "#channel" for Slack
// ("" for an unknown channel).
func waitingWhere(o db.OpenInboxItem) string {
	switch o.TriggerType {
	case "jira_assigned", "linear_assigned":
		return "assigned to you"
	case "jira_comment_mention", "linear_comment_mention":
		return "mentioned you"
	case "email_received":
		subject, _, _ := strings.Cut(o.Snippet, " — ")
		return subject
	case "dm":
		return "a DM"
	}
	if o.ChannelName == "" {
		return ""
	}
	return "#" + o.ChannelName
}

// webLink is raw when the blocks admit it as a row's link (blocks.CheckURL:
// a link with a host, at most MaxLinkBytes) and it is a web link (http or
// https, any case), else "": a row with a link the blocks would refuse would
// fail the whole run, and a source permalink is never an in-app
// watchtower-nav:// jump.
func webLink(raw string) string {
	link, err := blocks.CheckURL("waiting", "link", raw)
	if err != nil {
		return ""
	}
	lower := strings.ToLower(link)
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return ""
	}
	return link
}

// ageText is how long ago at was, coarse so the artifact changes at most
// once an hour (a living rewrite with a new content hash clears the card's
// read state): "< 1 h", "3 h", "26 h", "2 days" (from 48 hours); "" for an
// unknown at (no badge).
func ageText(at, now time.Time) string {
	switch d := now.Sub(at); {
	case at.IsZero():
		return ""
	case d < time.Hour:
		return "< 1 h"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
}

// parseStamp reads an RFC 3339 stamp (zero when it is not one).
func parseStamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// clipRunes is s cut to at most n runes, an ellipsis marking the cut.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// jsonLen is s's length as a JSON string (quotes and escapes included).
func jsonLen(s string) int {
	data, _ := json.Marshal(s) // a string always marshals
	return len(data)
}

// clipJSON is s cut on a rune boundary, an ellipsis marking the cut, so its
// JSON length is at most maxBytes ("" when nothing fits).
func clipJSON(s string, maxBytes int) string {
	if jsonLen(s) <= maxBytes {
		return s
	}
	r := []rune(s)
	lo, hi := 0, len(r) // the longest prefix that fits lies in [lo, hi)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if jsonLen(string(r[:mid])+"…") <= maxBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return ""
	}
	return string(r[:lo]) + "…"
}
