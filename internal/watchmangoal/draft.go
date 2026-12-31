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
	"watchtower/internal/logredact"
	"watchtower/internal/plantask"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
)

// maxDraftSourceRunes bounds each field of the source the model reads.
const maxDraftSourceRunes = 2000

const (
	// draftPrompts is how many of the owner's newest prompts the draft reads.
	draftPrompts = 5
	// maxDraftPromptRunes cuts one prompt, so that all of them fit the block
	// with their bullets and line breaks.
	maxDraftPromptRunes = maxDraftSourceRunes/draftPrompts - 3
)

// ErrNoDraft is a model reply that cannot be used: unreadable, or without a
// goal or a single usable criterion. Nothing half-filled is ever returned.
var ErrNoDraft = errors.New("the draft is unusable")

// DraftSource is what the model drafts from: a target's text and intent, or
// for a session without a target its title (Text) and first owner prompt
// (Intent). The rest is what the session already has, each "" when there is
// none: the targets its agent works on ("- [status] title" lines), the tasks
// of the plan one of them names ("Task N: title" lines), the owner's newest
// prompts (oldest first) and the agent's last report.
type DraftSource struct {
	Text, Intent                        string
	Targets, PlanTasks, Prompts, Report string
}

// empty reports whether there is nothing to draft from.
func (s DraftSource) empty() bool {
	return strings.TrimSpace(s.Text+s.Intent+s.Targets+s.PlanTasks+s.Prompts+s.Report) == ""
}

// SessionOwnerText reads the owner's first prompt of a session from its
// transcript; "" when there is none yet. The transcript lives outside the
// database, so cmd sets this seam (it knows the agents' home folders).
var SessionOwnerText = func(ctx context.Context, d *db.DB, sessionID int64) (string, error) { return "", nil }

// SessionOwnerPrompts reads the newest n prompts the owner gave session
// sessionID, oldest first; set by cmd, which finds the session's database and
// transcripts through ctx (its reader reads each transcript once per draft).
var SessionOwnerPrompts = func(ctx context.Context, sessionID int64, n int) ([]string, error) { return nil, nil }

// SessionLastReport reads the last message session sessionID's agent wrote
// to the owner; "" when there is none. Set by cmd like SessionOwnerPrompts.
var SessionLastReport = func(ctx context.Context, sessionID int64) (string, error) { return "", nil }

// DraftSourceFor reads the source for targetID, or, when it is 0, for
// sessionID: the session's target when it has one, else its title and first
// prompt. A sessionID that names no session is an error, with a targetID too.
// With a sessionID it adds what that session has; a part that is missing or
// cannot be read is left out; an unreadable first prompt is an error only when
// nothing else is there to draft from. It writes nothing.
func DraftSourceFor(ctx context.Context, d *db.DB, targetID, sessionID int64) (DraftSource, error) {
	if targetID == 0 && sessionID == 0 {
		return DraftSource{}, errors.New("a target or a session is required")
	}
	src, err := baseDraftSource(ctx, d, targetID, sessionID)
	var unread *firstPromptError
	if err != nil && !errors.As(err, &unread) {
		return DraftSource{}, err
	}
	if sessionID != 0 {
		addSessionSource(ctx, d, sessionID, &src)
	}
	if unread != nil {
		if src.empty() {
			return DraftSource{}, err
		}
		LogSkipped(sessionID, "the first prompt", err)
	}
	return src, nil
}

// firstPromptError is a session's first prompt that could not be read.
type firstPromptError struct {
	session int64
	err     error
}

func (e *firstPromptError) Error() string {
	return fmt.Sprintf("reading the first prompt of session %d: %v", e.session, e.err)
}
func (e *firstPromptError) Unwrap() error { return e.err }

// LogSkipped logs a part of session sessionID the draft goes on without: the
// class of the error only, as its text may hold a path or content (FILES-01).
func LogSkipped(sessionID int64, part string, err error) {
	log.Printf("watchman draft: session %d: %s left out (%s)", sessionID, part, logredact.Class(err))
}

// baseDraftSource is DraftSourceFor's Text and Intent. With a
// *firstPromptError the Text is still the session's title.
func baseDraftSource(ctx context.Context, d *db.DB, targetID, sessionID int64) (DraftSource, error) {
	if sessionID != 0 {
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
		if targetID == 0 && !target.Valid {
			first, err := SessionOwnerText(ctx, d, sessionID)
			if err != nil {
				return DraftSource{Text: strings.TrimSpace(title)}, &firstPromptError{sessionID, err}
			}
			return DraftSource{Text: strings.TrimSpace(title), Intent: strings.TrimSpace(first)}, nil
		}
		if targetID == 0 {
			targetID = target.Int64
		}
	}
	return targetDraftSource(ctx, d, targetID)
}

// addSessionSource fills the parts of src that come from session sessionID.
// What fails is left out.
func addSessionSource(ctx context.Context, d *db.DB, sessionID int64, src *DraftSource) {
	targets, intents, err := linkedTargets(ctx, d, sessionID)
	if err != nil {
		LogSkipped(sessionID, "its targets", err)
	}
	src.Targets = clipLines(targets)

	tasks, err := planTasks(ctx, d, sessionID, append([]string{src.Intent}, intents...))
	if err != nil {
		LogSkipped(sessionID, "the plan", err)
	}
	src.PlanTasks = clipLines(tasks)

	given, err := SessionOwnerPrompts(ctx, sessionID, draftPrompts)
	if err != nil {
		LogSkipped(sessionID, "the owner's prompts", err)
		given = nil
	}
	var lines []string
	for _, p := range given {
		if p = watchman.Clip(oneLine(watchman.Redact(p)), maxDraftPromptRunes); p != "" {
			lines = append(lines, "- "+p)
		}
	}
	src.Prompts = clipLines(lines)

	report, err := SessionLastReport(ctx, sessionID)
	if err != nil {
		LogSkipped(sessionID, "the last report", err)
		report = ""
	}
	src.Report = watchman.Clip(strings.TrimSpace(watchman.Redact(report)), maxDraftSourceRunes)
}

// linkedTargets is a line per target session sessionID's agent works on, and
// their intents.
func linkedTargets(ctx context.Context, d *db.DB, sessionID int64) (lines, intents []string, err error) {
	ids, err := d.SessionLinkedTargetsContext(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT text, status, intent FROM targets
		WHERE id IN (SELECT value FROM json_each(?)) ORDER BY id`, string(list))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the linked targets: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var text, status, intent string
		if err := rows.Scan(&text, &status, &intent); err != nil {
			return nil, nil, fmt.Errorf("reading the linked targets: %w", err)
		}
		lines = append(lines, "- ["+status+"] "+oneLine(watchman.Redact(text)))
		intents = append(intents, intent)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("reading the linked targets: %w", err)
	}
	return lines, intents, nil
}

// planTasks is a line per task of the first plan the intents name that can
// be read in the session's folder. The error is of a plan that cannot, when
// no other one is there.
func planTasks(ctx context.Context, d *db.DB, sessionID int64, intents []string) ([]string, error) {
	var folder string
	tried := map[string]bool{}
	var failed error
	for _, intent := range intents {
		path, _, ok := plantask.Ref(intent)
		if !ok || tried[path] {
			continue
		}
		tried[path] = true
		if folder == "" {
			err := d.QueryRowContext(ctx, `SELECT folder_path FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, sessionID).Scan(&folder)
			if err != nil {
				return nil, fmt.Errorf("reading the session's folder: %w", err)
			}
		}
		text, err := plantask.Read(folder, path)
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		var lines []string
		for _, t := range plantask.Tasks(text) {
			lines = append(lines, fmt.Sprintf("Task %d: %s", t.N, oneLine(watchman.Redact(t.Title))))
		}
		if len(lines) > 0 {
			return lines, nil
		}
	}
	return nil, failed
}

// clipLines joins lines within maxDraftSourceRunes, cut between lines, with
// the number left out said on a last line.
func clipLines(lines []string) string {
	all := strings.Join(lines, "\n")
	if utf8.RuneCountInString(all) <= maxDraftSourceRunes {
		return all
	}
	const tail = 32 // room for the last line
	var kept []string
	size := 0
	for _, l := range lines {
		l = watchman.Clip(l, maxDraftSourceRunes-tail-1)
		if size += utf8.RuneCountInString(l) + 1; size > maxDraftSourceRunes-tail {
			break
		}
		kept = append(kept, l)
	}
	if left := len(lines) - len(kept); left > 0 {
		kept = append(kept, fmt.Sprintf("… and %d more", left))
	}
	return strings.Join(kept, "\n")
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
	if src.empty() {
		return "", nil, errors.New("nothing to draft from: the source is empty")
	}
	// json.Marshal escapes '<' and '>', so no field can close the fence.
	body, err := json.Marshal(struct {
		Text      string `json:"text"`
		Intent    string `json:"intent"`
		Targets   string `json:"targets,omitempty"`
		PlanTasks string `json:"plan_tasks,omitempty"`
		Prompts   string `json:"owner_prompts,omitempty"`
		Report    string `json:"last_report,omitempty"`
	}{clipRunes(src.Text, maxDraftSourceRunes), clipRunes(src.Intent, maxDraftSourceRunes),
		clipRunes(src.Targets, maxDraftSourceRunes), clipRunes(src.PlanTasks, maxDraftSourceRunes),
		clipRunes(src.Prompts, maxDraftSourceRunes), clipRunes(src.Report, maxDraftSourceRunes)})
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
