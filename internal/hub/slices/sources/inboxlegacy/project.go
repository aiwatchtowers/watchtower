// Package inboxlegacy turns the Inbox's legacy root entries (inbox.feed's
// typed legacy sections, mobile Inbox spec §4.4) into block documents the
// phone draws with its artifact renderer: Morning brief, Track my threads and
// Idea finder as mockup §5, Thread briefs as a list of rows, and Messages as
// a notice with its Mac text and "On your Mac". The Mac draws the sections
// with its own views; sub-project C deletes each section and its projection.
package inboxlegacy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"watchtower/internal/automations/blocks"
	"watchtower/internal/tower/api"
)

// The words the documents carry (the phone shows them as written).
const (
	attentionHeading = "Attention"
	recentTitle      = "Recent"
	onYourMac        = "On your Mac"
	noPlan           = "No plan for this day yet."
	untitled         = "Untitled"
	doneMark         = "✓ "
)

// validateOptions admit the action refs of Thread briefs (as a built-in's)
// and the plan_item refs of a Morning brief (the hub only).
var validateOptions = blocks.Options{BuiltIn: true, PlanItemRefs: true}

// Project is s as a canonical block document. It carries no clock time: the
// phone draws a plan item's time from the card's typed items in its own
// zone. A list longer than the document caps keeps its first rows and says
// how many more are on the Mac.
func Project(s api.LegacySection) (string, error) {
	var err error
	// A document over the caps (rows, bytes) is built again with half the
	// rows per list, down to one.
	for limit := blocks.MaxListRows; limit >= 1; limit /= 2 {
		var raw []any
		if raw, err = document(s, limit); err != nil {
			return "", err
		}
		var doc blocks.Document
		if doc, err = blocks.Validate("inboxlegacy", raw, validateOptions); err != nil {
			continue
		}
		b, err := doc.Canonical()
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return "", err
}

// document is s as the validator's input (goja's shapes: []any, map[string]any,
// int64), each list cut to limit rows.
func document(s api.LegacySection, limit int) ([]any, error) {
	switch s.Kind {
	case api.LegacyMorningBrief:
		return morningBrief(s, limit), nil
	case api.LegacyTracks:
		var active, stopped, older []api.LegacyItem
		for _, it := range s.Items {
			switch {
			case it.Stopped:
				stopped = append(stopped, it)
			case it.Older:
				older = append(older, it)
			default:
				active = append(active, it)
			}
		}
		var out []any
		if len(active) > 0 {
			out = append(out, list("", active, limit, trackRow)...)
		}
		if len(stopped) > 0 {
			out = append(out, list(StoppedTitle(len(stopped)), stopped, limit, trackRow)...)
		}
		if len(older) > 0 {
			out = append(out, list(OlderTitle(len(older)), older, limit, trackRow)...)
		}
		return out, nil
	case api.LegacyIdeas:
		var judge, rest, older []api.LegacyItem
		for _, it := range s.Items {
			switch {
			case it.Older:
				older = append(older, it)
			case it.Unread:
				judge = append(judge, it)
			default:
				rest = append(rest, it)
			}
		}
		var out []any
		if len(judge) > 0 {
			out = append(out, list(ToJudgeTitle(len(judge)), judge, limit, ideaRow)...)
		}
		if len(rest) > 0 {
			out = append(out, list(recentTitle, rest, limit, ideaRow)...)
		}
		if len(older) > 0 {
			out = append(out, list(OlderTitle(len(older)), older, limit, ideaRow)...)
		}
		return out, nil
	case api.LegacyThreadBriefs:
		return list("", s.Items, limit, briefRow), nil
	case api.LegacyMessages:
		return []any{
			text(strconv.Itoa(len(s.Items)) + " waiting · Mentions, DMs and replies"),
			text(onYourMac),
		}, nil
	default:
		return nil, errors.New("inboxlegacy: unknown legacy kind " + strconv.Quote(string(s.Kind)))
	}
}

// PlanHeading is a Morning brief's plan heading: "Plan · 2 of 6" (done of
// all).
func PlanHeading(done, all int) string { return fmt.Sprintf("Plan · %d of %d", done, all) }

// ToJudgeTitle is Idea finder's first list: "To judge · N".
func ToJudgeTitle(n int) string { return "To judge · " + strconv.Itoa(n) }

// StoppedTitle is Track my threads' stopped list: "Stopped · N".
func StoppedTitle(n int) string { return "Stopped · " + strconv.Itoa(n) }

// OlderTitle is the last list of Track my threads and Idea finder, the rows
// with nothing new since the fresh start: "Older · N".
func OlderTitle(n int) string { return "Older · " + strconv.Itoa(n) }

// MoreOnYourMac is the line under a list cut by the caps.
func MoreOnYourMac(n int) string { return strconv.Itoa(n) + " more on your Mac" }

// morningBrief is a day's plan (a heading "Plan · done of all" and its
// items) and its attention lines.
func morningBrief(s api.LegacySection, limit int) []any {
	var out []any
	if len(s.Items) > 0 {
		done := 0
		for _, it := range s.Items {
			if it.Done {
				done++
			}
		}
		out = append(out, heading(PlanHeading(done, len(s.Items))))
		out = append(out, list("", s.Items, limit, planRow)...)
	}
	if len(s.Attention) > 0 {
		out = append(out, heading(attentionHeading))
		rows := make([]api.LegacyItem, 0, len(s.Attention))
		for _, a := range s.Attention {
			// An attention line is no record: no ref; High carries its priority.
			rows = append(rows, api.LegacyItem{Title: a.Text, Subtitle: a.Reason, High: a.Priority == "high"})
		}
		out = append(out, list("", rows, limit, attentionRow)...)
	}
	if len(out) == 0 {
		out = append(out, text(noPlan))
	}
	return out
}

// list is a list block of items' rows (at most limit) and, when some were
// cut, the line saying how many more are on the Mac.
func list(title string, items []api.LegacyItem, limit int, row func(api.LegacyItem) map[string]any) []any {
	kept := items[:min(len(items), limit)]
	rows := make([]any, 0, len(kept))
	for _, it := range kept {
		rows = append(rows, row(it))
	}
	l := map[string]any{"type": blocks.TypeList, "rows": rows}
	if title != "" {
		l["title"] = clip(title, blocks.MaxListTitleChars)
	}
	out := []any{l}
	if more := len(items) - len(kept); more > 0 {
		out = append(out, text(MoreOnYourMac(more)))
	}
	return out
}

// planRow is a plan item: "✓ " before a done one's title, its source as the
// subtitle, its plan_item ref. Its time is not written here (it would be the
// hub's zone): the phone draws it from the typed item's UTC start and end.
func planRow(it api.LegacyItem) map[string]any {
	title := titleOf(it)
	if it.Done {
		title = doneMark + title
	}
	return row(title, it.Subtitle, it)
}

// trackRow is a track: "Track", its "N new" as an accent badge.
func trackRow(it api.LegacyItem) map[string]any {
	r := row(titleOf(it), it.Subtitle, it)
	if it.Preview != "" {
		r["badge"] = map[string]any{"text": clip(it.Preview, blocks.MaxBadgeChars), "tone": "accent"}
	}
	return r
}

// ideaRow is an idea or a decision: its source line and its essence.
func ideaRow(it api.LegacyItem) map[string]any {
	return row(titleOf(it), joinNonEmpty(" — ", it.Subtitle, it.Preview), it)
}

// briefRow is a thread brief: its reason and its summary.
func briefRow(it api.LegacyItem) map[string]any {
	return row(titleOf(it), it.Preview, it)
}

// attentionRow is an attention line: its reason below, danger when high.
func attentionRow(it api.LegacyItem) map[string]any {
	r := row(titleOf(it), it.Subtitle, it)
	if it.High {
		r["tone"] = "danger"
	}
	return r
}

// row is a list row with title, subtitle (when any) and it's ref (when it
// names a record).
func row(title, subtitle string, it api.LegacyItem) map[string]any {
	r := map[string]any{"title": clip(title, blocks.MaxRowTitleChars)}
	if s := strings.TrimSpace(subtitle); s != "" {
		r["subtitle"] = clip(s, blocks.MaxRowSubtitleChars)
	}
	if it.RefKind != "" && it.ID > 0 {
		r["ref"] = map[string]any{"kind": string(it.RefKind), "id": it.ID}
	}
	return r
}

func titleOf(it api.LegacyItem) string {
	if t := strings.TrimSpace(it.Title); t != "" {
		return t
	}
	return untitled
}

func heading(t string) map[string]any {
	return map[string]any{"type": blocks.TypeHeading, "text": clip(t, blocks.MaxHeadingChars), "level": int64(2)}
}

func text(markdown string) map[string]any {
	return map[string]any{"type": blocks.TypeText, "markdown": markdown}
}

func joinNonEmpty(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

// BoundFacts are facts as far as doc (Project's document) draws them: a
// plan_item fact only for a row the document lists — Project cuts each list
// to its caps —, its title and subtitle clipped as the row's are; any other
// fact as it was. The phone acts only on drawn rows, so a record never
// carries facts past the caps (an oversized plan would push it over the
// record budget). A document that does not read keeps no plan_item fact.
func BoundFacts(doc string, facts []api.RefFacts) []api.RefFacts {
	var read struct {
		Blocks []struct {
			Rows []struct {
				Ref *struct {
					Kind string `json:"kind"`
					ID   int64  `json:"id"`
				} `json:"ref"`
			} `json:"rows"`
		} `json:"blocks"`
	}
	drawn := map[int64]bool{}
	if json.Unmarshal([]byte(doc), &read) == nil {
		for _, b := range read.Blocks {
			for _, r := range b.Rows {
				if r.Ref != nil && r.Ref.Kind == string(api.RefPlanItem) {
					drawn[r.Ref.ID] = true
				}
			}
		}
	}
	out := make([]api.RefFacts, 0, len(facts))
	for _, f := range facts {
		if f.Kind != api.RefPlanItem {
			out = append(out, f)
			continue
		}
		if !drawn[f.ID] {
			continue
		}
		f.Title = clip(f.Title, blocks.MaxRowTitleChars)
		f.Subtitle = clip(f.Subtitle, blocks.MaxRowSubtitleChars)
		out = append(out, f)
	}
	return out
}

// clip is s trimmed and cut to at most n characters, the last one an
// ellipsis when cut (the validator refuses a longer string).
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// unprojectedLine is the one line of a section that does not project.
const unprojectedLine = "Open it on your Mac."

// Unprojected is the document a card carries when its section does not
// project: one line sending the owner to the Mac.
func Unprojected() string { return note(unprojectedLine) }

// Folded is the document of the folded card (inboxfeed.FoldedCardID):
// preview, which counts the items past the card's rows too. An app that
// knows the card draws its typed items; an older one shows this.
func Folded(preview string) string {
	return note(preview+" · Mentions, DMs and replies", onYourMac)
}

// note is a document of lines; "" when it does not validate.
func note(lines ...string) string {
	raw := make([]any, 0, len(lines))
	for _, l := range lines {
		raw = append(raw, text(l))
	}
	doc, err := blocks.Validate("inboxlegacy", raw, validateOptions)
	if err != nil {
		return ""
	}
	b, err := doc.Canonical()
	if err != nil {
		return ""
	}
	return string(b)
}
