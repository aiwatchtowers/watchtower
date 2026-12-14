package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

// briefMax is the brief's byte budget (spec §6.2).
const briefMax = 12 * 1024

// twinItemsInBrief is how many of the newest twin items the brief lists.
const twinItemsInBrief = 20

// Rune caps of one value on a brief line.
const (
	titleRunes   = 200
	summaryRunes = 300
	goalRunes    = 2000
)

// Live reads which sessions run now: the session host's view, by session id.
type Live func(ctx context.Context) (map[int64]bool, error)

// briefSection is one section of the brief. Its lines are untrusted and go
// inside a fence (defused by newSections, so the fence keeps them as they
// are); notes are the brief's own words, above the fence; dropped counts the
// lines clipping took off its end; body is the lines' bytes, each with its
// line break.
type briefSection struct {
	title, label string
	notes        []string
	lines        []string
	trusted      bool // the settings: never fenced, never clipped
	fenceID      string
	dropped      int
	body         int
}

func (s *briefSection) render() string {
	var b strings.Builder
	b.WriteString("## " + s.title + "\n")
	for _, n := range s.notes {
		b.WriteString(n + "\n")
	}
	switch {
	case len(s.lines) == 0:
		b.WriteString("(none)")
	case s.trusted:
		b.WriteString(strings.Join(s.lines, "\n"))
	default:
		b.WriteString(fenceWith(s.fenceID, s.label, strings.Join(s.lines, "\n")))
	}
	if s.dropped > 0 {
		fmt.Fprintf(&b, "\n… %d more", s.dropped)
	}
	return b.String()
}

// size is len(s.render()), counted without rendering.
func (s *briefSection) size() int {
	n := len("## ") + len(s.title) + 1
	for _, note := range s.notes {
		n += len(note) + 1
	}
	switch {
	case len(s.lines) == 0:
		n += len("(none)")
	case s.trusted:
		n += s.body - 1
	default:
		n += len(fenceOpen(s.fenceID, s.label)) + 1 + s.body + len(fenceClose(s.fenceID))
	}
	if s.dropped > 0 {
		n += len(fmt.Sprintf("\n… %d more", s.dropped))
	}
	return n
}

// prepare gives s its fence id, defuses its lines and counts their bytes.
func (s *briefSection) prepare() {
	s.fenceID = newFenceID()
	if !s.trusted && len(s.lines) > 0 {
		s.lines = fenceLines(strings.Join(s.lines, "\n"))
	}
	s.body = 0
	for _, l := range s.lines {
		s.body += len(l) + 1
	}
}

// Brief renders workbench wb's state brief for the orchestrator chat: the
// project goal, the Watchman settings, the sessions, the open asks, the last
// twin items and the board columns, every untrusted text fenced. Over
// briefMax it drops whole lines from the end of the longest section and says
// how many; the settings are never clipped. A failed live read shows as
// "session states unknown", not an error.
func Brief(ctx context.Context, d *db.DB, live Live, wb int64) (string, error) {
	brief, _, err := buildBrief(ctx, d, live, wb)
	return brief, err
}

// sessionMarks is what the brief's own session rows say of the sessions:
// the ids it renders as finished, and the ids whose last state is a failure
// (agent_failed_at set; a 'working' write clears it).
type sessionMarks struct{ finished, failed []int64 }

// buildBrief is Brief plus the session marks read from the same rows.
func buildBrief(ctx context.Context, d *db.DB, live Live, wb int64) (string, sessionMarks, error) {
	settings, err := db.WatchmanEffectiveSettings(d, wb)
	if err != nil {
		return "", sessionMarks{}, err
	}
	goal, err := db.WatchmanInstructionText(d, "workbench", wb)
	if err != nil {
		return "", sessionMarks{}, err
	}
	sessions, marks, err := briefSessions(ctx, d, live, wb)
	if err != nil {
		return "", sessionMarks{}, err
	}
	asks, err := briefAsks(ctx, d, wb)
	if err != nil {
		return "", sessionMarks{}, err
	}
	items, err := briefTwinItems(ctx, d, wb)
	if err != nil {
		return "", sessionMarks{}, err
	}
	columns, err := briefColumns(d, wb)
	if err != nil {
		return "", sessionMarks{}, err
	}

	var settingLines []string
	for key, v := range settings.Values {
		settingLines = append(settingLines, fmt.Sprintf("%s: %s (%s)", key, v.Value, v.Source))
	}
	sort.Strings(settingLines)
	var goalLines []string // prepare splits it into lines
	if goal = strings.TrimSpace(clip(goal, goalRunes)); goal != "" {
		goalLines = []string{goal}
	}
	sections := []*briefSection{
		{title: "Project goal", label: "project goal", lines: goalLines},
		{title: "Watchman settings", lines: settingLines, trusted: true},
		sessions,
		{title: "Open asks", label: "open asks", lines: asks},
		{title: "Last twin items", label: "twin items", lines: items},
		{title: "Board columns", label: "board columns", lines: columns},
	}
	for _, s := range sections {
		s.prepare()
	}
	return clipBrief(sections), marks, nil
}

// clipBrief renders prepared sections, dropping the last line of the section
// with the most body bytes until the brief fits briefMax. Sizes are counted,
// so the brief renders once.
const sectionGap = "\n\n"

func clipBrief(sections []*briefSection) string {
	total := len(sectionGap) * (len(sections) - 1)
	for _, s := range sections {
		total += s.size()
	}
	for total > briefMax {
		var longest *briefSection
		for _, s := range sections {
			if !s.trusted && len(s.lines) > 0 && (longest == nil || s.body > longest.body) {
				longest = s
			}
		}
		if longest == nil {
			break
		}
		before := longest.size()
		last := longest.lines[len(longest.lines)-1]
		longest.lines = longest.lines[:len(longest.lines)-1]
		longest.body -= len(last) + 1
		longest.dropped++
		total += longest.size() - before
	}
	parts := make([]string, len(sections))
	for i, s := range sections {
		parts[i] = s.render()
	}
	return strings.Join(parts, sectionGap)
}

// clip cuts s to maxRunes, an ellipsis marking the cut.
func clip(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

// flat is s on one line, whitespace collapsed, cut to maxRunes.
func flat(s string, maxRunes int) string {
	return clip(strings.Join(strings.Fields(s), " "), maxRunes)
}

// briefSessions lists the workbench's agent sessions not being deleted, live
// ones first, then the most recently active, and their marks.
func briefSessions(ctx context.Context, d *db.DB, live Live, wb int64) (*briefSection, sessionMarks, error) {
	var marks sessionMarks
	sec := &briefSection{title: "Sessions", label: "sessions"}
	var running map[int64]bool
	var liveErr error
	if live == nil {
		liveErr = fmt.Errorf("no session host")
	} else {
		running, liveErr = live(ctx)
	}
	if liveErr != nil {
		sec.notes = append(sec.notes, "session states unknown")
	}
	goals, err := watchmangoal.GoalBoard(ctx, d, wb)
	if err != nil {
		return nil, marks, err
	}
	rows, err := d.QueryContext(ctx, `WITH RECURSIVE armed_t(id) AS (
			SELECT ref_id FROM watchman_arming WHERE scope = 'target'
			UNION
			SELECT t.id FROM targets t JOIN armed_t a ON t.parent_id = a.id
		)
		SELECT s.id, s.title, COALESCE(s.target_id, 0), COALESCE(t.text, ''), COALESCE(s.agent_state, ''),
			s.finished_at IS NOT NULL, s.agent_failed_at IS NOT NULL,
			EXISTS (SELECT 1 FROM watchman_arming w WHERE w.scope = 'session' AND w.ref_id = s.id)
				OR COALESCE(s.target_id IN (SELECT id FROM armed_t), 0),
			COALESCE((SELECT a.id FROM owner_asks a WHERE a.session_id = s.id AND a.status = 'open'
				ORDER BY a.id DESC LIMIT 1), 0)
		FROM terminal_sessions s LEFT JOIN targets t ON t.id = s.target_id
		WHERE s.project_id = ? AND s.kind IN `+agentkind.SQLKinds()+` AND s.`+db.NotDeletingSQL+`
		ORDER BY s.last_active_at DESC, s.id DESC`, wb)
	if err != nil {
		return nil, marks, fmt.Errorf("listing sessions of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	type sessionLine struct {
		parts  []string
		target int64
		live   bool
	}
	var lines []sessionLine
	for rows.Next() {
		var id, target, ask int64
		var title, targetText, agentState string
		var finished, failed, armed bool
		if err := rows.Scan(&id, &title, &target, &targetText, &agentState, &finished, &failed, &armed, &ask); err != nil {
			return nil, marks, fmt.Errorf("reading a session of workbench %d: %w", wb, err)
		}
		if finished {
			marks.finished = append(marks.finished, id)
		}
		if failed {
			marks.failed = append(marks.failed, id)
		}
		parts := []string{fmt.Sprintf("- #%d %q", id, flat(title, titleRunes))}
		if target > 0 {
			parts = append(parts, fmt.Sprintf("target #%d %q", target, flat(targetText, titleRunes)))
		}
		isLive := running[id]
		if liveErr == nil {
			// finished first: finish_session leaves the terminal open with
			// a stale live state. finished_at is authoritative: only a
			// relaunch's 'working' write clears it; focusing the terminal
			// (last_active_at) does not.
			switch {
			case finished:
				parts = append(parts, "finished")
			case failed: // the last state is a failure: a launch that never ran, or a turn that ended on an error
				parts = append(parts, "failed")
			case isLive && agentState != "":
				parts = append(parts, agentState)
			case isLive:
				parts = append(parts, "starting")
			default:
				parts = append(parts, "stopped")
			}
		}
		if ask > 0 {
			parts = append(parts, fmt.Sprintf("waiting ask #%d", ask))
		}
		if armed {
			parts = append(parts, "armed")
		}
		lines = append(lines, sessionLine{parts: parts, target: target, live: isLive})
	}
	if err := rows.Err(); err != nil {
		return nil, marks, fmt.Errorf("listing sessions of workbench %d: %w", wb, err)
	}
	rows.Close()
	var liveLines, otherLines []string
	shownFor := map[int64]int64{} // a target's shown goal, read once per brief
	for _, l := range lines {
		// The goal the Mac and the phone show for the session.
		if l.target > 0 {
			shown, ok := shownFor[l.target]
			if !ok {
				var err error
				if shown, err = watchmangoal.ShownGoalTarget(ctx, d, l.target); err != nil {
					return nil, marks, err //nolint:wrapcheck // names the target
				}
				shownFor[l.target] = shown
			}
			if i := slices.IndexFunc(goals, func(g watchmangoal.GoalRow) bool { return g.TargetID == shown }); i >= 0 {
				l.parts = append(l.parts, fmt.Sprintf("goal %d/%d", goals[i].Met, goals[i].Total))
			}
		}
		line := strings.Join(l.parts, " · ")
		if l.live {
			liveLines = append(liveLines, line)
		} else {
			otherLines = append(otherLines, line)
		}
	}
	sec.lines = append(liveLines, otherLines...)
	return sec, marks, nil
}

// briefAsks lists the workbench's open asks, newest first.
func briefAsks(ctx context.Context, d *db.DB, wb int64) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(session_id, 0), title, summary FROM owner_asks
		WHERE project_id = ? AND status = 'open' ORDER BY id DESC`, wb)
	if err != nil {
		return nil, fmt.Errorf("listing open asks of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, session int64
		var title, summary string
		if err := rows.Scan(&id, &session, &title, &summary); err != nil {
			return nil, fmt.Errorf("reading an open ask of workbench %d: %w", wb, err)
		}
		parts := []string{fmt.Sprintf("- ask #%d", id)}
		if session > 0 {
			parts = append(parts, fmt.Sprintf("session #%d", session))
		}
		parts = append(parts, fmt.Sprintf("%q", flat(title, titleRunes)))
		if s := flat(summary, summaryRunes); s != "" {
			parts = append(parts, s)
		}
		out = append(out, strings.Join(parts, " · "))
	}
	return out, rows.Err()
}

// briefTwinItems lists the workbench's newest twin items, newest first.
func briefTwinItems(ctx context.Context, d *db.DB, wb int64) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, COALESCE(session_id, 0), kind, state, outcome, question, choice
		FROM watchman_items WHERE workbench_id = ?
		ORDER BY COALESCE(decided_at, created_at) DESC, id DESC LIMIT ?`, wb, twinItemsInBrief)
	if err != nil {
		return nil, fmt.Errorf("listing twin items of workbench %d: %w", wb, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, session int64
		var kind, state, outcome, question, choice string
		if err := rows.Scan(&id, &session, &kind, &state, &outcome, &question, &choice); err != nil {
			return nil, fmt.Errorf("reading a twin item of workbench %d: %w", wb, err)
		}
		parts := []string{fmt.Sprintf("- item #%d", id)}
		if session > 0 {
			parts = append(parts, fmt.Sprintf("session #%d", session))
		}
		st := state
		if outcome != "" {
			st += "/" + outcome
		}
		parts = append(parts, kind, st)
		if q := flat(question, titleRunes); q != "" {
			qa := fmt.Sprintf("%q", q)
			if c := flat(choice, titleRunes); c != "" {
				qa += fmt.Sprintf(" → %q", c)
			}
			parts = append(parts, qa)
		}
		out = append(out, strings.Join(parts, " · "))
	}
	return out, rows.Err()
}

// briefColumns counts the board's open (not archived) targets by column, in
// board order; a hidden status shows only when it holds targets.
func briefColumns(d *db.DB, wb int64) ([]string, error) {
	cols, err := d.GetBoardColumns(wb)
	if err != nil {
		return nil, err
	}
	board, err := d.GetWorkbenchBoard(wb)
	if err != nil {
		return nil, err
	}
	firstTitle := map[string]string{}
	for _, c := range cols.Columns {
		if _, ok := firstTitle[c.Status]; !ok {
			firstTitle[c.Status] = c.Title
		}
	}
	counts := map[string]int{}
	var walk func([]db.BoardNode)
	walk = func(nodes []db.BoardNode) {
		for _, n := range nodes {
			key := n.Column
			if key == "" {
				key = firstTitle[n.Target.Status]
			}
			if key == "" {
				key = db.BoardStatusLabels[n.Target.Status]
			}
			counts[key]++
			walk(n.Children)
		}
	}
	walk(db.WithoutArchived(board))
	var out []string
	for _, status := range db.BoardStatusOrder {
		titles := []string{}
		for _, c := range cols.Columns {
			if c.Status == status {
				titles = append(titles, c.Title)
			}
		}
		if len(titles) == 0 {
			titles = append(titles, db.BoardStatusLabels[status])
		}
		if slices.Contains(cols.Hidden, status) && !slices.ContainsFunc(titles, func(t string) bool { return counts[t] > 0 }) {
			continue
		}
		for _, title := range titles {
			out = append(out, fmt.Sprintf("- %s: %d", flat(title, titleRunes), counts[title]))
		}
	}
	return out, nil
}
