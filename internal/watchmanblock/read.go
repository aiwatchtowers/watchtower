package watchmanblock

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// task is a held task and what is stored about its block.
type task struct {
	id, workbench int64
	branch, repo  string
	who, step     string
	why           string
	since         *time.Time // when it was blocked
	storedAt      *time.Time // when the step was stored
	until         *time.Time
	askedAt       *time.Time
	onHold        bool // the owner's own move to blocked

	on               int64
	onText, onStatus string     // the awaited task; no status = it is gone
	onEnded          *time.Time // when it was done or dismissed

	// wanted: the caller asked for it. The other held tasks of a wanted one's
	// branch are read too: a stop may be theirs.
	wanted bool

	above []int64 // the targets above it, the nearest first

	own         map[int64]bool // the sessions on it and those that wrote its status, with their sub-sessions
	lead        map[int64]bool // the same of the targets above it
	live, armed bool           // of the session that works on it
	readers     []int64        // the sessions that work on it and are handed over, the newest first
	stamped     bool           // needs_owner_at is set

	stop         *stop
	askID        int64
	askTitle     string
	answeredAt   *time.Time // when the newest answered ask on it was
	itemID       int64
	itemQuestion string
	comment      string // the agent's newest
}

// stop is a stopped command of the owner's that is still open.
type stop struct {
	id, session int64
	counts      time.Time // since when it is open: made, or its unused pass ran out
	made        time.Time
	expired     bool // the owner's pass ran out unused
	live        bool // its session can still use a pass
	branch      string
	shown       string // the command as the owner sees it
	asked       asked
}

type session struct {
	id, target, parent int64
	live, armed        bool
	folder, workbench  string
}

type reader struct {
	tx       *sql.Tx
	now      time.Time
	held     map[int64]*task
	sessions map[int64]*session
	// noComments leaves the agents' comments unread.
	noComments bool

	// picked are the stops readStops was asked for, by item, in the
	// workbenches benches; nil until its stop is read.
	picked  map[int64]*pickedStop
	benches []int64
}

// pickedStop is an open stop read by its item; owner is the held task its yes
// sets free, nil = none.
type pickedStop struct {
	stop  *stop
	owner *task
}

func (r *reader) run(ctx context.Context, targets []int64) error {
	if len(targets) == 0 && len(r.picked) == 0 {
		return nil
	}
	if err := r.tasks(ctx, targets); err != nil || len(r.held) == 0 && len(r.picked) == 0 {
		return err
	}
	for _, read := range []func(context.Context) error{r.history, r.ancestors, r.readSessions, r.items, r.asks, r.comments} {
		if err := read(ctx); err != nil {
			return err
		}
	}
	return r.stopPlaces(ctx)
}

// ids is a JSON array for json_each.
func ids(list []int64) string {
	raw, _ := json.Marshal(list)
	return string(raw)
}

func (r *reader) heldIDs() string {
	list := make([]int64, 0, len(r.held))
	for id := range r.held {
		list = append(list, id)
	}
	slices.Sort(list)
	return ids(list)
}

func (r *reader) workbenches() string {
	list := append([]int64{}, r.benches...)
	for _, t := range r.held {
		if !slices.Contains(list, t.workbench) {
			list = append(list, t.workbench)
		}
	}
	return ids(list)
}

// each runs query and calls scan for each of its rows.
func (r *reader) each(ctx context.Context, what, query string, scan func(*sql.Rows) error, args ...any) error {
	rows, err := r.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// moment parses a stored time; nil for none.
func moment(s sql.NullString) (*time.Time, error) {
	if !s.Valid || s.String == "" {
		return nil, nil
	}
	at, err := time.Parse(time.RFC3339, s.String)
	if err != nil {
		return nil, err
	}
	return &at, nil
}

func (r *reader) tasks(ctx context.Context, targets []int64) error {
	return r.each(ctx, "targets", `SELECT t.id, COALESCE(t.project_id, 0), t.branch, t.pr, t.blocked_who, t.blocked_step, t.blocked_why,
			t.blocked_until, t.blocked_at, t.blocked_asked_at, COALESCE(t.blocked_on, 0), COALESCE(a.text, ''), COALESCE(a.status, ''),
			t.id IN (SELECT value FROM json_each(?1)), t.needs_owner_at IS NOT NULL
		FROM targets t LEFT JOIN targets a ON a.id = t.blocked_on
		WHERE (t.id IN (SELECT value FROM json_each(?1)) OR (t.project_id, TRIM(t.branch)) IN (
			SELECT w.project_id, TRIM(w.branch) FROM targets w WHERE w.id IN (SELECT value FROM json_each(?1)) AND TRIM(w.branch) != ''))
		  AND `+db.TargetHeldSQL("t")+`
		  AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed')`,
		func(rows *sql.Rows) error {
			t := &task{own: map[int64]bool{}, lead: map[int64]bool{}}
			var pr string
			var until, stored, askedAt sql.NullString
			err := rows.Scan(&t.id, &t.workbench, &t.branch, &pr, &t.who, &t.step, &t.why, &until, &stored, &askedAt, &t.on, &t.onText, &t.onStatus, &t.wanted, &t.stamped)
			if err != nil {
				return err
			}
			for _, f := range []struct {
				in  sql.NullString
				out **time.Time
			}{{until, &t.until}, {stored, &t.storedAt}, {askedAt, &t.askedAt}} {
				if *f.out, err = moment(f.in); err != nil {
					return err
				}
			}
			t.branch = strings.TrimSpace(t.branch)
			if m := prAddress.FindStringSubmatch(pr); m != nil {
				t.repo = m[1]
			}
			t.since = t.storedAt
			r.held[t.id] = t
			return nil
		}, ids(targets))
}

// prAddress is a pull request's address in targets.pr.
var prAddress = regexp.MustCompile(`^https://[^/]+/([\w.-]+/[\w.-]+)/pull/\d+`)

// history reads the newest move to blocked: since when, and whether the owner
// made it. A task whose status is another one is held by its step alone. It
// also reads when the awaited tasks were done or dismissed.
func (r *reader) history(ctx context.Context) error {
	waiting := map[int64][]*task{}
	var awaited []int64
	for _, t := range r.held {
		if t.on != 0 && (t.onStatus == "done" || t.onStatus == "dismissed") {
			waiting[t.on] = append(waiting[t.on], t)
			awaited = append(awaited, t.on)
		}
	}
	return r.each(ctx, "status history", `SELECT h.target_id, h.to_status, h.changed_at, h.actor, MAX(h.id)
		FROM target_status_history h JOIN targets t ON t.id = h.target_id
		WHERE h.to_status = t.status AND (h.target_id IN (SELECT value FROM json_each(?1)) AND h.to_status = 'blocked'
			OR h.target_id IN (SELECT value FROM json_each(?2)) AND h.to_status IN ('done', 'dismissed')) GROUP BY h.target_id`,
		func(rows *sql.Rows) error {
			var target, id int64
			var changed sql.NullString
			var status, actor string
			if err := rows.Scan(&target, &status, &changed, &actor, &id); err != nil {
				return err
			}
			at, err := moment(changed)
			if err != nil {
				return err
			}
			if status != "blocked" {
				for _, t := range waiting[target] {
					t.onEnded = at
				}
				return nil
			}
			t := r.held[target]
			t.since, t.onHold = at, actor == "owner"
			return nil
		}, r.heldIDs(), ids(awaited))
}

// maxAbove bounds the walk up from a task, which a loop would not end.
const maxAbove = 32

func (r *reader) ancestors(ctx context.Context) error {
	return r.each(ctx, "targets above", `WITH RECURSIVE up(task, id, depth) AS (
			SELECT id, parent_id, 1 FROM targets WHERE id IN (SELECT value FROM json_each(?1)) AND parent_id IS NOT NULL
			UNION ALL
			SELECT up.task, t.parent_id, up.depth + 1 FROM up JOIN targets t ON t.id = up.id WHERE t.parent_id IS NOT NULL AND up.depth < ?2
		) SELECT task, id FROM up ORDER BY task, depth`,
		func(rows *sql.Rows) error {
			var target, above int64
			err := rows.Scan(&target, &above)
			if err == nil {
				r.held[target].above = append(r.held[target].above, above)
			}
			return err
		}, r.heldIDs(), maxAbove)
}

// readSessions finds the sessions of each task: those on it, those that wrote
// its status, and those on the targets above it, each with its sub-sessions.
func (r *reader) readSessions(ctx context.Context) error {
	r.sessions = map[int64]*session{}
	armed, err := db.WatchmanArmedSessionIDsTx(r.tx)
	if err != nil {
		return err
	}
	on, under := map[int64][]*session{}, map[int64][]int64{}
	err = r.each(ctx, "sessions", `SELECT s.id, COALESCE(s.target_id, 0), COALESCE(s.parent_session_id, 0), s.finished_at IS NULL, s.folder_path, p.folder_path
		FROM terminal_sessions s JOIN projects p ON p.id = s.project_id
		WHERE s.project_id IN (SELECT value FROM json_each(?)) AND s.`+db.NotDeletingSQL+` AND s.kind IN `+agentkind.SQLKinds()+` ORDER BY s.id`,
		func(rows *sql.Rows) error {
			s := &session{}
			if err := rows.Scan(&s.id, &s.target, &s.parent, &s.live, &s.folder, &s.workbench); err != nil {
				return err
			}
			s.armed = armed[s.id]
			r.sessions[s.id] = s
			on[s.target] = append(on[s.target], s)
			under[s.parent] = append(under[s.parent], s.id)
			return nil
		}, r.workbenches())
	if err != nil {
		return err
	}
	links := map[int64][]*session{}
	err = r.each(ctx, "session links", `SELECT target_id, session_id FROM terminal_session_targets
		WHERE target_id IN (SELECT value FROM json_each(?)) AND status_at IS NOT NULL`,
		func(rows *sql.Rows) error {
			var target, id int64
			err := rows.Scan(&target, &id)
			if s := r.sessions[id]; err == nil && s != nil {
				links[target] = append(links[target], s)
			}
			return err
		}, r.heldIDs())
	if err != nil {
		return err
	}
	for id, t := range r.held {
		// The session that works on the task is the nearest one that runs.
		tiers := [][]*session{on[id], links[id]}
		for _, up := range t.above {
			tiers = append(tiers, on[up])
		}
		for i, tier := range tiers {
			set := t.own
			if i > 1 {
				set = t.lead
			}
			works := !t.live
			for _, s := range tier {
				withSubs(set, s.id, under)
				if works && s.live {
					t.live, t.armed = true, t.armed || s.armed
					if s.armed {
						t.readers = append(t.readers, s.id)
					}
				}
			}
		}
		slices.SortFunc(t.readers, func(a, b int64) int { return cmp.Compare(b, a) })
		if t.onHold { // the owner's own hold: Watchman neither asks about it nor ends it
			t.armed, t.readers = false, nil
		}
	}
	return nil
}

// withSubs adds a session and the sub-sessions below it to set.
func withSubs(set map[int64]bool, id int64, under map[int64][]int64) {
	if set[id] {
		return
	}
	set[id] = true
	for _, sub := range under[id] {
		withSubs(set, sub, under)
	}
}

// openStopSQL is an owner's stop he has still to answer; ?2 is now.
var openStopSQL = db.GuardStopOpenSQL("?2")

// items reads the stopped commands and the other items that wait for the
// owner; the newest one of a task wins.
func (r *reader) items(ctx context.Context) error {
	return r.each(ctx, "Watchman items", `SELECT id, COALESCE(session_id, 0), COALESCE(target_id, 0), kind = 'guard', COALESCE(NULLIF(question, ''), kind), park_reason,
			guard_text, guard_branch, merge_pr, push_refs, created_at, pass_until, COALESCE(guard_task, 0)
		FROM watchman_items WHERE workbench_id IN (SELECT value FROM json_each(?1)) AND ((`+openStopSQL+`)
			OR (kind != 'guard' AND target_id IN (SELECT value FROM json_each(?3)) AND ((`+db.WatchmanWaitingClause+`) OR (`+db.WatchmanWaitsForOwnerMergeSQL+`))))
		ORDER BY id`,
		func(rows *sql.Rows) error {
			s := &stop{}
			var target, guardTask int64
			var guard bool
			var question, limit, mergePR, pushRefs, created string
			var passUntil sql.NullString
			err := rows.Scan(&s.id, &s.session, &target, &guard, &question, &limit, &s.asked.command, &s.branch, &mergePR, &pushRefs, &created, &passUntil, &guardTask)
			if err != nil {
				return err
			}
			if !guard {
				r.held[target].itemID, r.held[target].itemQuestion = s.id, question
				return nil
			}
			if s.made, err = time.Parse(time.RFC3339, created); err != nil {
				return err
			}
			until, err := moment(passUntil)
			if err != nil {
				return err
			}
			if s.counts = s.made; until != nil {
				s.counts, s.expired = *until, true
			}
			if mergePR != "" { // a garbled one reads as none: there is no Allow then
				var pr db.GuardPR
				if json.Unmarshal([]byte(mergePR), &pr) == nil {
					s.asked.pr = &pr
				}
			}
			if pushRefs != "" { // a garbled one: the command is shown instead
				var push db.GuardPush
				if json.Unmarshal([]byte(pushRefs), &push) == nil {
					s.asked.push = &push
				}
			}
			s.asked.limit, s.asked.ask.Tool, s.shown = watchman.HardLimit(limit), stoppedTool(question), s.asked.command
			if c, ok := readTool(s.asked.command); ok {
				s.asked.command, s.asked.ask.Tool, s.asked.ask.Cwd, s.shown = c.summary, c.tool, c.cwd, c.shown
			} else if s.asked.ask.Tool != "Bash" {
				s.asked.unread = true
			}
			owners := r.ownersOf(s, target, guardTask)
			if _, ok := r.picked[s.id]; ok {
				mine := *s
				p := &pickedStop{stop: &mine}
				if len(owners) > 0 {
					p.owner = owners[0]
					mine.asked.ownRepo = p.owner.repo
				}
				r.picked[s.id] = p
			}
			for _, t := range owners {
				if t.stop == nil || !s.counts.Before(t.stop.counts) {
					mine := *s
					mine.asked.ownRepo = t.repo
					t.stop = &mine
				}
			}
			return nil
		}, r.workbenches(), r.now.UTC().Format(time.RFC3339), r.heldIDs())
}

// ownersOf are the held tasks whose block the stop is: at most one. guardTask
// is the task the owner's yes to the stop set free, target the one its
// session was on. Where that is a target above the task, or none, the branch
// says it, for a session that worked on the task or leads it: the first held
// task blocked after the stop. One blocked before it waits for something else,
// unless it is the only one and the agent named no step.
func (r *reader) ownersOf(s *stop, target, guardTask int64) []*task {
	var byBranch []*task
	for _, t := range r.held {
		if t.since == nil || s.counts.Before(t.since.Add(-stopBefore)) && !(guardTask == t.id && t.heldAgain()) {
			continue
		}
		switch {
		case guardTask != 0:
			if guardTask == t.id {
				return []*task{t}
			}
		case target == t.id:
			if s.branch == "" || t.branch == "" || s.branch == t.branch {
				return []*task{t}
			}
		case target != 0 && !slices.Contains(t.above, target), t.onHold && t.who == "": // on hold: no agent blocked it
		case (t.own[s.session] || t.lead[s.session]) && t.branch != "" && s.branch == t.branch:
			byBranch = append(byBranch, t)
		}
	}
	if len(byBranch) == 1 && byBranch[0].who == "" {
		return byBranch
	}
	byBranch = slices.DeleteFunc(byBranch, func(t *task) bool { return t.since.Before(s.made) })
	slices.SortFunc(byBranch, func(a, b *task) int { return cmp.Or(a.since.Compare(*b.since), cmp.Compare(a.id, b.id)) })
	return byBranch[:min(1, len(byBranch))]
}

// heldAgain reports that t is held because an owner's yes ran out unused
// (db.ReturnGuardStopTx), however late that was seen: only such a step has no
// why, an agent must give one.
func (t *task) heldAgain() bool { return t.who == "owner" && t.why == "" }

// stoppedTool is the tool of a stop's journal line, "<limit> — <tool>: <call>".
func stoppedTool(question string) string {
	_, call, _ := strings.Cut(question, " — ")
	tool, _, _ := strings.Cut(call, ":")
	return tool
}

func (r *reader) asks(ctx context.Context) error {
	err := r.each(ctx, "asks", `SELECT target_id, id, title FROM owner_asks WHERE target_id IN (SELECT value FROM json_each(?)) AND status = 'open' ORDER BY id`,
		func(rows *sql.Rows) error {
			var target, id int64
			var title string
			err := rows.Scan(&target, &id, &title)
			if err == nil {
				r.held[target].askID, r.held[target].askTitle = id, title
			}
			return err
		}, r.heldIDs())
	if err != nil {
		return err
	}
	return r.each(ctx, "answered asks", `SELECT target_id, MAX(answered_at) FROM owner_asks
		WHERE target_id IN (SELECT value FROM json_each(?)) AND status IN ('answered', 'delivered') GROUP BY target_id`,
		func(rows *sql.Rows) error {
			var target int64
			var answered sql.NullString
			err := rows.Scan(&target, &answered)
			if err == nil {
				r.held[target].answeredAt, err = moment(answered)
			}
			return err
		}, r.heldIDs())
}

func (r *reader) comments(ctx context.Context) error {
	if r.noComments {
		return nil
	}
	return r.each(ctx, "comments", `SELECT COALESCE(c.target_id, p.target_id), c.body, MAX(c.id)
		FROM project_comments c LEFT JOIN project_comments p ON p.id = c.parent_id
		WHERE c.project_id IN (SELECT value FROM json_each(?1)) AND c.author = 'agent'
		  AND COALESCE(c.target_id, p.target_id) IN (SELECT value FROM json_each(?2)) GROUP BY 1`,
		func(rows *sql.Rows) error {
			var target, id int64
			var body string
			err := rows.Scan(&target, &body, &id)
			if err == nil {
				r.held[target].comment = body
			}
			return err
		}, r.workbenches(), r.heldIDs())
}

// stopPlaces adds to the stops that won what their questions read: where the
// session works, and the owner's own limits.
func (r *reader) stopPlaces(ctx context.Context) error {
	stops := map[int64][]*stop{}
	var sessions []int64
	for _, t := range r.held {
		if t.stop != nil {
			stops[t.stop.session] = append(stops[t.stop.session], t.stop)
			sessions = append(sessions, t.stop.session)
		}
	}
	for _, p := range r.picked {
		if p != nil {
			stops[p.stop.session] = append(stops[p.stop.session], p.stop)
			sessions = append(sessions, p.stop.session)
		}
	}
	if len(stops) == 0 {
		return nil
	}
	var extra []db.WatchmanExtraLimit
	err := r.each(ctx, "the owner's limits", `SELECT kind, pattern FROM watchman_extra_limits ORDER BY id`, func(rows *sql.Rows) error {
		var e db.WatchmanExtraLimit
		err := rows.Scan(&e.Kind, &e.Pattern)
		extra = append(extra, e)
		return err
	})
	if err != nil {
		return err
	}
	worktrees := map[int64][]string{}
	err = r.each(ctx, "worktrees", `SELECT session_id, root FROM terminal_session_worktrees WHERE session_id IN (SELECT value FROM json_each(?)) ORDER BY first_at, root`,
		func(rows *sql.Rows) error {
			var id int64
			var root string
			err := rows.Scan(&id, &root)
			worktrees[id] = append(worktrees[id], root)
			return err
		}, ids(sessions))
	if err != nil {
		return err
	}
	uid, temp := watchman.UserPlaces()
	for id, list := range stops {
		for _, s := range list {
			ask := &s.asked.ask
			s.asked.extra = extra
			// The guard's own reading (cmd/workbench_watchman_guard.go).
			ask.Lenient, ask.UID, ask.TempDir = true, uid, temp
			ask.Branch = &watchman.BranchInfo{Current: s.branch}
			if from := r.sessions[id]; from != nil {
				s.live = from.live
				ask.WorkbenchFolder, ask.Worktrees = from.workbench, append([]string{from.folder}, worktrees[id]...)
			}
		}
	}
	return nil
}
