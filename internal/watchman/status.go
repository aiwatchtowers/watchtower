package watchman

import (
	"context"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/db"
)

// statusSources are the sources a status lists, in learning order.
var statusSources = []string{SourceAsk, SourceReview, SourceSpec, SourcePermission, SourceJournal, "turn", "git"}

// BacktestInterrupted is the status a running backtest row is reported with
// when no process holds the lock: its run died; the next run closes the row.
const BacktestInterrupted = "interrupted"

// StatusReport is `watchman status --json` (keys pinned by
// TestWatchmanStatus_JSONKeysPinned and testdata/status.json, which the
// Desktop's test reads).
type StatusReport struct {
	OK          bool              `json:"ok"`
	Workbenches []WorkbenchStatus `json:"workbenches"`
	// Mode is Mode over the arming (phase 2, D47): sleep while anything is
	// armed, since the oldest arming (ModeSince, RFC 3339; null when off).
	Mode      TwinMode `json:"mode"`
	ModeSince *string  `json:"mode_since"`
	// Armed is every arming row, oldest first.
	Armed []ArmedEntry `json:"armed"`
	// ArmedSessions is the live sessions the twin decides for, armed
	// directly, under an armed target or through a parent session
	// (db.WatchmanArmedSessions), so the Desktop's session strip need not
	// resolve the target subtree itself.
	ArmedSessions []ArmedSession `json:"armed_sessions"`
	// DaemonRunning: the daemon that runs the twin is up; when it is not,
	// nothing decides ("Watchman is not running — the daemon is stopped").
	DaemonRunning bool `json:"daemon_running"`
}

// ArmedEntry is one arming row in JSON (`watchman status`, `watchman
// arm|disarm`).
type ArmedEntry struct {
	Scope   string `json:"scope"` // session | target
	ID      int64  `json:"id"`
	ArmedAt string `json:"armed_at"` // RFC 3339 UTC
}

// ArmedSession is one session the twin decides for: Target is the armed
// target whose subtree holds it (0 = armed only by its own row; a session
// under an armed target is returned only by taking the target back), and
// ArmedAt is that target's arming time, else the session row's. Session is
// the covering session of one covered only through its parent (0 = covered in
// its own right): it is returned by taking that session back, or Target when
// a target covers that session.
type ArmedSession struct {
	ID      int64  `json:"id"`
	Target  int64  `json:"target"`
	Session int64  `json:"session"`
	ArmedAt string `json:"armed_at"` // RFC 3339 UTC
	// Instructions is the session row's own instruction ("" = none); the
	// sheet pre-fills it (a target's text is read on the target panel).
	Instructions string `json:"instructions"`
}

// ArmedEntries converts arming rows, never nil.
func ArmedEntries(rows []db.WatchmanArming) []ArmedEntry {
	out := make([]ArmedEntry, 0, len(rows))
	for _, a := range rows {
		out = append(out, ArmedEntry{Scope: a.Scope, ID: a.RefID, ArmedAt: a.ArmedAt.UTC().Format(time.RFC3339)})
	}
	return out
}

// armedSessions lists the armed live sessions with the target that covers
// each, or the session it is covered through, and the arming time; never nil.
func armedSessions(ctx context.Context, d *db.DB, arming []db.WatchmanArming) ([]ArmedSession, error) {
	sessions, err := d.WatchmanArmedSessions()
	if err != nil {
		return nil, err
	}
	under, err := d.WatchmanSessionsUnderArmedTargets()
	if err != nil {
		return nil, err
	}
	why, err := db.WatchmanSessionArmings(ctx, d)
	if err != nil {
		return nil, err
	}
	texts, err := d.WatchmanSessionInstructionTexts()
	if err != nil {
		return nil, err
	}
	at := map[string]time.Time{}
	for _, a := range arming {
		at[fmt.Sprintf("%s/%d", a.Scope, a.RefID)] = a.ArmedAt
	}
	out := make([]ArmedSession, 0, len(sessions))
	for _, s := range sessions {
		e := ArmedSession{ID: s.SessionID, Target: under[s.SessionID]}
		key := fmt.Sprintf("session/%d", s.SessionID)
		if e.Target != 0 {
			key = fmt.Sprintf("target/%d", e.Target)
		}
		if t, ok := at[key]; ok {
			e.ArmedAt = t.UTC().Format(time.RFC3339)
		}
		if w := why[s.SessionID]; w.SessionID != 0 {
			e.Target, e.Session, e.ArmedAt = w.TargetID, w.SessionID, w.ArmedAt.UTC().Format(time.RFC3339)
		}
		e.Instructions = texts[s.SessionID]
		out = append(out, e)
	}
	return out, nil
}

// armingMode is Mode over the arming rows: armed when there is any, since
// the oldest one's armed_at.
func armingMode(now time.Time, rows []db.WatchmanArming) (TwinMode, time.Time) {
	in := ModeInputs{Armed: len(rows) > 0}
	for _, a := range rows {
		if in.ArmedAt.IsZero() || a.ArmedAt.Before(in.ArmedAt) {
			in.ArmedAt = a.ArmedAt
		}
	}
	return Mode(now, in)
}

// WorkbenchStatus is one workbench's Watchman state. A workbench Watchman is
// not on for has EnabledAt nil, Estimate set (nil when counting its commits
// timed out) and Learning nil; an enabled one the reverse.
type WorkbenchStatus struct {
	Workbench         int64                   `json:"workbench"`
	Name              string                  `json:"name"`
	EnabledAt         *string                 `json:"enabled_at"`
	AnalyticsOn       bool                    `json:"analytics_on"`
	Precedents        map[string]int          `json:"precedents"`
	Sources           map[string]SourceStatus `json:"sources"`
	SleepWindow       string                  `json:"sleep_window"` // "" when not learned or set
	SleepWindowPinned bool                    `json:"sleep_window_pinned"`
	Estimate          *EstimateStatus         `json:"estimate"`
	Learning          *LearningStatus         `json:"learning"`
	Backtest          *BacktestStatus         `json:"backtest"`
	LastDone          *BacktestStatus         `json:"last_done"`
	Running           bool                    `json:"running"`
	// Instruction is the workbench's project goal (`watchman instruct
	// --workbench`); "" = none.
	Instruction string `json:"instruction"`
}

// SourceStatus is one source's precedents written and whether its backfill
// is done. Done is the workbench's learned_through: the sources' cursors do
// not record a per-source end, so every source is done once all are.
type SourceStatus struct {
	Written int  `json:"written"`
	Done    bool `json:"done"`
}

// EstimateStatus is the counts-only learning estimate of a workbench
// Watchman is not on for.
type EstimateStatus struct {
	Decisions  int `json:"decisions"`
	NeedLabels int `json:"need_labels"`
	Tokens     int `json:"tokens"`
}

// LearningStatus is the learning progress: Written = precedents + the
// decisions that got no category, Estimated = the estimate taken at start,
// Done = every source finished its backfill, RelabelPending = the earlier
// precedents the relabel pass has not flagged yet (the backtest waits for 0).
type LearningStatus struct {
	Written        int  `json:"written"`
	Estimated      int  `json:"estimated"`
	Done           bool `json:"done"`
	RelabelPending int  `json:"relabel_pending"`
}

// BacktestStatus is one backtest run.
type BacktestStatus struct {
	ID         int64            `json:"id"`
	Status     string           `json:"status"` // running, done, failed, interrupted
	StartedAt  string           `json:"started_at"`
	FinishedAt *string          `json:"finished_at"`
	Error      string           `json:"error"`
	Verdict    string           `json:"verdict"` // "", go, stop
	CostUSD    float64          `json:"cost_usd"`
	Progress   string           `json:"progress"`
	Categories []CategoryResult `json:"categories"`
}

// CategoryResult is one category's backtest row: Total scored decisions
// graded same (Agree), Acceptable or Bad by the judge; Handed the hidden
// items the twin justly handed to the owner (at most 30; their questions are
// not scored).
type CategoryResult struct {
	Category    string  `json:"category"`
	Total       int     `json:"total"`
	Agree       int     `json:"agree"`
	Acceptable  int     `json:"acceptable"`
	Bad         int     `json:"bad"`
	WrongHigh   int     `json:"wrong_high"` // bad while the twin's confidence was high
	Status      string  `json:"status"`     // strong, weak, not_measured
	CostUSD     float64 `json:"cost_usd"`
	Baseline    float64 `json:"baseline"`     // share of the owner's most common choice among the hidden items
	RecBaseline float64 `json:"rec_baseline"` // share of the decisions where the owner picked the recommended option
	Handed      int     `json:"handed"`
}

// StatusOptions are what Status cannot read from the database: Running is
// whether the workspace's Watchman lock is held (Locked), DaemonRunning
// whether the daemon's pid file names a live daemon, Git sizes the
// estimate of a workbench Watchman is not on for (ExecGit when nil).
type StatusOptions struct {
	Running       bool
	DaemonRunning bool
	Git           GitRunner
}

// Status reports workbenchID, or every workbench when it is 0 (those
// Watchman is not on for too, with their estimate).
func Status(ctx context.Context, d *db.DB, workbenchID int64, o StatusOptions) (StatusReport, error) {
	if o.Git == nil {
		o.Git = ExecGit
	}
	var wbs []db.Workbench
	if workbenchID != 0 {
		wb, err := d.GetWorkbench(workbenchID)
		if err != nil {
			return StatusReport{}, fmt.Errorf("watchman status: %w", err)
		}
		wbs = []db.Workbench{*wb}
	} else {
		var err error
		if wbs, err = d.ListWorkbenches(); err != nil {
			return StatusReport{}, fmt.Errorf("watchman status: %w", err)
		}
	}
	arming, err := d.ListWatchmanArming()
	if err != nil {
		return StatusReport{}, fmt.Errorf("watchman status: %w", err)
	}
	armedSessions, err := armedSessions(ctx, d, arming)
	if err != nil {
		return StatusReport{}, fmt.Errorf("watchman status: %w", err)
	}
	rep := StatusReport{OK: true, Workbenches: []WorkbenchStatus{}, Armed: ArmedEntries(arming),
		ArmedSessions: armedSessions, DaemonRunning: o.DaemonRunning}
	var since time.Time
	rep.Mode, since = armingMode(time.Now(), arming)
	if !since.IsZero() {
		at := since.UTC().Format(time.RFC3339)
		rep.ModeSince = &at
	}
	for _, wb := range wbs {
		s, err := workbenchStatus(ctx, d, wb, o)
		if err != nil {
			return StatusReport{}, err
		}
		rep.Workbenches = append(rep.Workbenches, s)
	}
	return rep, nil
}

func workbenchStatus(ctx context.Context, d *db.DB, wb db.Workbench, o StatusOptions) (WorkbenchStatus, error) {
	s := WorkbenchStatus{Workbench: wb.ID, Name: wb.Name, Running: o.Running,
		Precedents: map[string]int{}, Sources: map[string]SourceStatus{}}
	state, err := d.WatchmanWorkbench(wb.ID)
	if err != nil {
		return s, err
	}
	if s.AnalyticsOn, err = d.WorkbenchAgentAnalytics(wb.ID); err != nil {
		return s, err
	}
	if s.Instruction, err = d.WatchmanInstruction("workbench", wb.ID); err != nil {
		return s, err
	}
	byCat, bySrc, err := d.WatchmanPrecedentCounts(wb.ID)
	if err != nil {
		return s, err
	}
	written := 0
	for _, c := range Categories {
		s.Precedents[c] = byCat[c]
	}
	for _, n := range byCat {
		written += n
	}
	done := state != nil && state.LearnedThrough != nil
	for _, src := range statusSources {
		s.Sources[src] = SourceStatus{Written: bySrc[src], Done: done}
	}
	profiles, err := d.WatchmanProfiles(wb.ID)
	if err != nil {
		return s, err
	}
	for _, p := range profiles {
		if p.Key == SleepWindowKey {
			s.SleepWindow, s.SleepWindowPinned = p.Text, p.Pinned
		}
	}
	if state == nil {
		est, err := statusEstimate(ctx, d, o.Git, wb.ID)
		if err != nil {
			return s, err
		}
		s.Estimate = est
	} else {
		at := state.EnabledAt.UTC().Format(time.RFC3339)
		s.EnabledAt = &at
		pending, err := d.WatchmanFlagsPending(wb.ID)
		if err != nil {
			return s, err
		}
		s.Learning = &LearningStatus{Written: written + state.Unlabelled, Estimated: state.EstimatedDecisions, Done: done, RelabelPending: pending}
	}
	latest, rows, err := d.LatestWatchmanBacktest(wb.ID)
	if err != nil {
		return s, err
	}
	s.Backtest = backtestStatus(latest, rows, o.Running)
	lastDone, rows, err := d.LatestDoneWatchmanBacktest(wb.ID)
	if err != nil {
		return s, err
	}
	s.LastDone = backtestStatus(lastDone, rows, o.Running)
	return s, nil
}

// statusGitTimeout bounds the `git rev-list` of one workbench's estimate: a
// huge or stuck repository does not hold the whole status up. Tests replace it.
var statusGitTimeout = 3 * time.Second

// statusEstimate is a not-enabled workbench's estimate, nil when counting
// its commits ran past statusGitTimeout.
func statusEstimate(ctx context.Context, d *db.DB, git GitRunner, workbenchID int64) (*EstimateStatus, error) {
	gctx, cancel := context.WithTimeout(ctx, statusGitTimeout)
	defer cancel()
	est, err := Estimate(gctx, d, git, workbenchID)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &EstimateStatus{Decisions: est.Decisions, NeedLabels: est.NeedLabels, Tokens: est.Tokens}, nil
}

// backtestStatus converts a backtest row; a running row while the lock is
// free is reported interrupted.
func backtestStatus(b *db.WatchmanBacktest, rows []db.WatchmanBacktestRow, running bool) *BacktestStatus {
	if b == nil {
		return nil
	}
	out := &BacktestStatus{ID: b.ID, Status: b.Status, StartedAt: b.StartedAt.UTC().Format(time.RFC3339), Error: b.Error,
		Verdict: b.Verdict, CostUSD: b.CostUSD, Progress: b.Progress, Categories: []CategoryResult{}}
	if b.Status == "running" && !running {
		out.Status = BacktestInterrupted
	}
	if b.FinishedAt != nil {
		f := b.FinishedAt.UTC().Format(time.RFC3339)
		out.FinishedAt = &f
	}
	for _, r := range rows {
		out.Categories = append(out.Categories, CategoryResult{Category: r.Category, Total: r.Total, Agree: r.Agree,
			Acceptable: r.Acceptable, Bad: r.Bad, WrongHigh: r.WrongHigh, Status: r.Status, CostUSD: r.CostUSD,
			Baseline: r.Baseline, RecBaseline: r.RecBaseline, Handed: r.Handed})
	}
	return out
}
