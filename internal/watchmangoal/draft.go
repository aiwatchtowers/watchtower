package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
)

// maxDraftSourceRunes bounds each field of the source the model reads.
const maxDraftSourceRunes = 2000

// ErrNoDraft is a model reply that cannot be used: unreadable, or without a
// goal or a single usable criterion. Nothing half-filled is ever returned.
var ErrNoDraft = errors.New("the draft is unusable")

// DraftSource is what the model drafts from: a target's text and intent, or
// for a session without a target its title (Text) and first owner prompt
// (Intent).
type DraftSource struct{ Text, Intent string }

// SessionOwnerText reads the owner's first prompt of a session from its
// transcript; "" when there is none yet. The transcript lives outside the
// database, so cmd sets this seam (it knows the agents' home folders).
var SessionOwnerText = func(ctx context.Context, d *db.DB, sessionID int64) (string, error) { return "", nil }

// DraftSourceFor reads the source for targetID, or, when it is 0, for
// sessionID: the session's target when it has one, else its title and first
// prompt. It writes nothing.
func DraftSourceFor(ctx context.Context, d *db.DB, targetID, sessionID int64) (DraftSource, error) {
	if targetID == 0 && sessionID == 0 {
		return DraftSource{}, errors.New("a target or a session is required")
	}
	if targetID == 0 {
		var title string
		var target sql.NullInt64
		err := d.QueryRowContext(ctx, `SELECT title, target_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).
			Scan(&title, &target)
		if errors.Is(err, sql.ErrNoRows) {
			return DraftSource{}, fmt.Errorf("session %d: %w", sessionID, sql.ErrNoRows)
		}
		if err != nil {
			return DraftSource{}, fmt.Errorf("reading session %d: %w", sessionID, err)
		}
		if !target.Valid {
			first, err := SessionOwnerText(ctx, d, sessionID)
			if err != nil {
				return DraftSource{}, fmt.Errorf("reading the first prompt of session %d: %w", sessionID, err)
			}
			return DraftSource{Text: strings.TrimSpace(title), Intent: strings.TrimSpace(first)}, nil
		}
		targetID = target.Int64
	}
	return targetDraftSource(ctx, d, targetID)
}

// targetDraftSource is DraftSourceFor for a target, on q.
func targetDraftSource(ctx context.Context, q db.Querier, targetID int64) (DraftSource, error) {
	var src DraftSource
	err := q.QueryRowContext(ctx, `SELECT text, intent FROM targets WHERE id = ?`, targetID).Scan(&src.Text, &src.Intent)
	if errors.Is(err, sql.ErrNoRows) {
		return DraftSource{}, fmt.Errorf("target %d: %w", targetID, sql.ErrNoRows)
	}
	if err != nil {
		return DraftSource{}, fmt.Errorf("reading target %d: %w", targetID, err)
	}
	src.Text, src.Intent = strings.TrimSpace(src.Text), strings.TrimSpace(src.Intent)
	return src, nil
}

// typedDraftSource is the source for a task text the owner typed: Draft reads
// maxDraftSourceRunes of each field, so the text fills both in turn.
func typedDraftSource(text string) DraftSource {
	runes := []rune(strings.TrimSpace(text))
	cut := min(len(runes), maxDraftSourceRunes)
	return DraftSource{Text: string(runes[:cut]), Intent: string(runes[cut:])}
}

// clipped reports whether Draft reads only the first part of s.
func (s DraftSource) clipped() bool {
	return utf8.RuneCountInString(s.Text) > maxDraftSourceRunes || utf8.RuneCountInString(s.Intent) > maxDraftSourceRunes
}

// Draft asks the light tier for a goal and criteria for src. The reply is
// trimmed, blank and repeated criteria are dropped, each is clipped to 300
// runes and at most 12 stay (the owner sees the result before saving). A
// provider error, an unreadable reply, an empty goal or no usable criterion
// is an error. Nothing is written.
func Draft(ctx context.Context, gen digest.Generator, store *prompts.Store, src DraftSource) (goal string, criteria []string, err error) {
	if strings.TrimSpace(src.Text) == "" && strings.TrimSpace(src.Intent) == "" {
		return "", nil, errors.New("nothing to draft from: the source is empty")
	}
	// json.Marshal escapes '<' and '>', so no field can close the fence.
	body, err := json.Marshal(struct {
		Text   string `json:"text"`
		Intent string `json:"intent"`
	}{clipRunes(src.Text, maxDraftSourceRunes), clipRunes(src.Intent, maxDraftSourceRunes)})
	if err != nil {
		return "", nil, fmt.Errorf("watchman draft: encoding the source: %w", err)
	}
	user := "=== DATA ===\n<data>\n" + string(body) + "\n</data>\n"
	// A failed or empty store read still hands back the built-in template.
	tmpl, _, err := prompts.Resolve(store, prompts.WatchmanDraft, "")
	if err != nil {
		log.Printf("watchman draft: prompt: %v (built-in template used)", err)
	}
	raw, _, _, err := gen.Generate(digest.WithSource(ctx, prompts.WatchmanDraft), tmpl, user, "")
	if err != nil {
		return "", nil, fmt.Errorf("watchman draft: generating: %w", err)
	}
	obj, err := prompts.ExtractJSONObject(raw)
	if err != nil {
		return "", nil, fmt.Errorf("watchman draft: %w: %w", ErrNoDraft, err)
	}
	var reply struct {
		Goal     string   `json:"goal"`
		Criteria []string `json:"criteria"`
	}
	if err := json.Unmarshal([]byte(obj), &reply); err != nil {
		return "", nil, fmt.Errorf("watchman draft: %w: %w", ErrNoDraft, err)
	}
	goal = clipRunes(oneLine(reply.Goal), maxGoalRunes)
	if goal == "" {
		return "", nil, fmt.Errorf("watchman draft: %w: no goal", ErrNoDraft)
	}
	seen := map[string]bool{}
	for _, c := range reply.Criteria {
		c = clipRunes(oneLine(c), maxCriterionRunes)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		if criteria = append(criteria, c); len(criteria) == maxCriteria {
			break
		}
	}
	if len(criteria) == 0 {
		return "", nil, fmt.Errorf("watchman draft: %w: no criterion", ErrNoDraft)
	}
	return goal, criteria, nil
}

// oneLine drops NULs and folds every run of whitespace (newlines included)
// into one space, so a goal or criterion is a single line `Set` accepts.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", " ")), " ")
}

// clipRunes cuts s to at most n runes and trims what the cut left at the end.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}
