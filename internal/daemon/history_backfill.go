package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/freshstart"
	"watchtower/internal/gmail"
	"watchtower/internal/historybackfill"
	"watchtower/internal/ideas"
	"watchtower/internal/localonly"
	"watchtower/internal/providers"
	"watchtower/internal/sync"
)

// historyBackfillBudget is the phase's wall-clock budget per cycle.
const historyBackfillBudget = 5 * time.Minute

// startHistoryBackfill records a source's backfill right after its first
// sync (docs/features/history-backfill.md). from is that sync's window start.
// A repeat is harmless: only the first call for a source inserts its row.
func (d *Daemon) startHistoryBackfill(kind string, accountID int64, from time.Time) {
	days := d.config.Sync.BackfillDays
	if days <= 0 || d.db == nil {
		return
	}
	now := time.Now()
	floor := now.AddDate(0, 0, -days)
	if !from.After(floor) {
		return // the first sync already reached the floor
	}
	created, err := d.db.StartHistoryBackfill(kind, accountID, float64(floor.Unix()), float64(from.Unix()), now)
	if err != nil {
		d.logger.Printf("history backfill: start %s account %d: %v", kind, accountID, err)
		return
	}
	if created {
		d.logger.Printf("history backfill: %s account %d — loading %s back to %s", kind, accountID,
			from.Format("2006-01-02"), floor.Format("2006-01-02"))
	}
}

// phaseHistoryBackfill walks each new source's history back one chunk per
// cycle. It is the last phase of runSync: it shares the digest pipeline and
// the ideas lock with the forward phases, so it never runs beside them. It
// also runs once all rows are done until the one-time Slack-done hooks have
// stamped (R14), so a hook failure is retried on later cycles.
// sync.backfill_days <= 0 is the kill switch (R20): the phase does not run
// and the rows stay as they are; setting it back resumes them. Memory waits
// for a running row at most memoryBackfillWaitMax (phaseMemory, #578).
// runSync passes the cycle's fetch context: a sleep cancels the Step, which
// then strikes no chunk (Runner.fail) and leaves no error on the row.
func (d *Daemon) phaseHistoryBackfill(ctx context.Context) {
	if d.db == nil || d.config.Sync.BackfillDays <= 0 {
		return
	}
	if !d.historyBackfillDue() {
		return
	}
	r := &historybackfill.Runner{
		Store:       d.db,
		Sources:     d.historyBackfillSources(),
		Account:     d.accountState,
		OnSlackDone: d.onSlackBackfillDone,
		Budget:      historyBackfillBudget,
		Now:         time.Now,
		Logger:      d.logger,
		Cursor:      &d.backfillCursor,
	}
	d.trackedPipelineRun("history-backfill", func() pipelineRunStats {
		// The digest and ideas pipelines are shared with the forward phases,
		// so their counters are running totals: report this Step's delta
		// (the phaseIdeas pattern). The phase runs alone, after them.
		u0 := d.historyBackfillUsage()
		err := r.Step(ctx)
		switch {
		case isLoopCancelErr(ctx, err):
			d.logger.Printf("history backfill: stopped by %s", fetchStopReason(ctx))
			err = nil // cancelled, not failed (the slack-sync row's rule)
		case err != nil:
			d.logger.Printf("history backfill: %v", err)
		}
		u := d.historyBackfillUsage()
		return pipelineRunStats{inTok: u.inTok - u0.inTok, outTok: u.outTok - u0.outTok,
			cost: u.cost - u0.cost, totalAPI: u.totalAPI - u0.totalAPI, err: err}
	})
}

// historyBackfillUsage sums the AI usage counters of the pipelines the
// backfill sources call.
func (d *Daemon) historyBackfillUsage() pipelineRunStats {
	var s pipelineRunStats
	if d.digestPipe != nil {
		in, out, cost, api := d.digestPipe.AccumulatedUsage()
		s.inTok, s.outTok, s.cost, s.totalAPI = s.inTok+in, s.outTok+out, s.cost+cost, s.totalAPI+api
	}
	if d.ideasPipe != nil {
		in, out, cost, api := d.ideasPipe.AccumulatedUsage()
		s.inTok, s.outTok, s.cost, s.totalAPI = s.inTok+in, s.outTok+out, s.cost+cost, s.totalAPI+api
	}
	return s
}

// historyBackfillDue reports whether the phase has work: a running or paused
// row, or a done slack row whose one-time hooks have not stamped yet (R24:
// slack rows that are all off give the hooks nothing to do, as in the
// runner's slackDone).
func (d *Daemon) historyBackfillDue() bool {
	active, err := d.db.HasActiveHistoryBackfill()
	if err != nil {
		d.logger.Printf("history backfill: %v", err)
		return false
	}
	if active {
		return true
	}
	if d.historyBackfillHooksDone() {
		return false
	}
	rows, err := d.db.ListHistoryBackfills()
	if err != nil {
		d.logger.Printf("history backfill: %v", err)
		return false
	}
	for _, row := range rows {
		if row.SourceKind == "slack" && row.Status == "done" {
			return true
		}
	}
	return false
}

// historyBackfillSources builds one source per wired Slack orchestrator,
// Gmail syncer, IMAP syncer and Jira syncer.
func (d *Daemon) historyBackfillSources() []historybackfill.Source {
	out := make([]historybackfill.Source, 0, len(d.orchestrators)+len(d.gmailSyncers)+len(d.imapSyncers)+len(d.jiraSyncers))
	// Accounts purged or being purged (#601) are left out.
	for _, o := range d.orchestrators {
		if !d.purgeHeld("slack", o.AccountID()) {
			out = append(out, slackSource{o: o, id: o.AccountID(), d: d})
		}
	}
	for _, s := range d.gmailSyncers {
		if !d.purgeHeld("google", s.AccountID()) && d.accountAllowedQuiet("google", s.AccountID()) {
			out = append(out, gmailSource{s: s, id: s.AccountID(), d: d})
		}
	}
	for _, s := range d.jiraSyncers {
		if !d.purgeHeld("jira", s.AccountID()) {
			out = append(out, jiraSource{id: s.AccountID(), d: d})
		}
	}
	for _, s := range d.imapSyncers {
		out = append(out, imapSource{s: s, id: s.AccountID(), d: d})
	}
	return out
}

// accountState maps a row's account to the runner's states. An account whose
// source is turned off reads as Gone (R15): it is never wired, so its row
// would otherwise stay running forever and hold memory extraction back. A
// lookup error other than "not found" reads as OK: the chunk's fetch then
// fails on its own and is retried, while a wrong Gone would turn the
// backfill off for good. Jira reads as Gone also when jira.enabled is off.
// IMAP accounts have no enabled flag and no revoked
// state, so only a deleted mailbox ends theirs.
func (d *Daemon) accountState(kind string, id int64) historybackfill.AccountState {
	status, off, err := d.backfillAccount(kind, id)
	switch {
	case off:
		return historybackfill.AccountGone
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, db.ErrJiraAccountNotFound):
		return historybackfill.AccountGone
	case err != nil:
		d.logger.Printf("history backfill: %s account %d lookup: %v", kind, id, err)
		return historybackfill.AccountOK
	case status == "revoked", kind == "slack" && d.slackTeamMismatch(id):
		return historybackfill.AccountRevoked
	}
	return historybackfill.AccountOK
}

// slackTeamMismatch reports that the account's sync this cycle refused its
// token as another team than its data (#915): like a revoked account, its
// backfill row pauses until the Re-login instead of holding chunks into
// MaxHold strikes.
func (d *Daemon) slackTeamMismatch(id int64) bool {
	for _, o := range d.orchestrators {
		if o.AccountID() == id {
			return o.TeamMismatch()
		}
	}
	return false
}

// backfillAccount looks up a row's account and returns its status, whether
// it is off (the lookup succeeded but the account or its source is turned
// off, or the kind is unknown) and the lookup error.
func (d *Daemon) backfillAccount(kind string, id int64) (string, bool, error) {
	switch kind {
	case "slack":
		a, err := d.db.GetSlackAccount(id)
		return a.Status, err == nil && (a.Status == "removed" || !a.Enabled), err
	case "gmail":
		a, err := d.db.GetGoogleAccount(id)
		return a.Status, err == nil && (!d.config.Gmail.Enabled || !a.GmailEnabled), err
	case "imap":
		_, err := d.db.GetEmailAccount(id) // IMAP has no revoked state
		return "", false, err
	case "jira":
		a, err := d.db.GetJiraAccount(id)
		return a.Status, err == nil && (!d.config.Jira.Enabled || a.Status == "removed" || !a.Enabled), err
	default:
		return "", true, nil
	}
}

func (d *Daemon) historyBackfillHooksStampPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "history_backfill_hooks_done.txt")
}

func (d *Daemon) historyBackfillHooksDone() bool {
	_, err := os.Stat(d.historyBackfillHooksStampPath())
	return err == nil
}

// onSlackBackfillDone runs the one-time follow-ups once every Slack backfill
// is done: the mention backfill and a people-card run over [floor, now]. The
// runner calls it on every Step while that holds; the stamp file makes it
// run-once, and is written only when both succeeded, so a failure is retried
// on the next Step. The mention backfill leaves out the accounts whose history
// was loaded before the Inbox was cleared. Neither touches lastPeople nor the
// attempt budgets. The runner calls it under its budget ctx.
//
// While people.reduce stays on this Mac, the people run may fail at the local
// model three times a day, by a counter of its own; then it is due again
// tomorrow. While it left people waiting for that model, a Step only tries
// those again. Neither repeats a mention backfill that succeeded.
func (d *Daemon) onSlackBackfillDone(ctx context.Context, floor time.Time) error {
	if d.historyBackfillHooksDone() {
		return nil
	}
	people := d.config.People.Enabled && d.config.Digest.Enabled && d.peoplePipe != nil
	localFailures, waiting := 0, false
	if people {
		if d.peoplePipe.ReduceStaysLocal(ctx) {
			localFailures = d.backfillLocalFailuresToday()
		}
		var err error
		if waiting, err = d.peoplePipe.HasBackfillWaiting(); err != nil {
			return err
		}
	}
	var err error
	if localFailures == 0 && !waiting || d.mentionsBackfilled == "" || d.mentionsBackfilled != d.mentionsMark(floor) {
		err = d.backfillMentions(ctx, floor)
	}
	if localFailures >= maxDailyAIAttempts {
		return err // no stamp: the people run is still due
	}
	if people {
		if peopleErr := d.backfillPeople(ctx, floor, localFailures == maxDailyAIAttempts-1); err == nil {
			err = peopleErr
		}
	}
	if err != nil {
		return err
	}
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	if err := os.WriteFile(d.historyBackfillHooksStampPath(), []byte(stamp), 0o600); err != nil {
		d.logger.Printf("history backfill: writing hooks stamp: %v", err)
		return err
	}
	return nil
}

// loadedBeforeFreshStart lists the Slack accounts whose history stopped
// loading, finished or turned off, before the Inbox was cleared: everything
// in it is old, and its messages carry no storing time that would say so. An
// account with no row, or one that stopped in the second of the clearing, is
// not listed.
func (d *Daemon) loadedBeforeFreshStart(ctx context.Context) ([]int64, error) {
	rows, err := d.db.ListHistoryBackfills()
	if err != nil {
		return nil, err
	}
	fresh, err := freshstart.Load(ctx, d.db)
	if err != nil {
		return nil, fmt.Errorf("history backfill: %w", err)
	}
	var out []int64
	for _, r := range rows {
		if r.SourceKind != "slack" {
			continue
		}
		var stopped time.Time
		switch {
		case r.Status == "done" && r.DoneAt != nil:
			stopped = *r.DoneAt
		case r.Status == "off":
			stopped = r.UpdatedAt
		default:
			continue
		}
		if stopped.Unix() < fresh.T {
			out = append(out, r.AccountID)
		}
	}
	return out, nil
}

func (d *Daemon) backfillMentions(ctx context.Context, floor time.Time) error {
	if !d.config.Inbox.Enabled || d.inboxPipe == nil {
		return nil
	}
	mark := d.mentionsMark(floor) // before the run: an account may be added meanwhile
	old, err := d.loadedBeforeFreshStart(ctx)
	if err != nil {
		d.logger.Printf("history backfill: mention backfill: %v", err)
		return err
	}
	res, err := d.inboxPipe.BackfillMentions(ctx, floor, false, old...)
	if err != nil {
		d.logger.Printf("history backfill: mention backfill: %v", err)
		return err
	}
	d.logger.Printf("history backfill: mention backfill created %d item(s) from %d candidate(s), %d stored before the Inbox was cleared",
		res.TotalCreated, res.TotalCandidates, res.TotalStored)
	d.mentionsBackfilled = mark
	return nil
}

// mentionsMark names what a mention backfill covers: its floor and the accounts
// with a known user. Empty when they cannot be read.
func (d *Daemon) mentionsMark(floor time.Time) string {
	accounts, err := d.db.ListEnabledSlackAccounts()
	if err != nil {
		d.logger.Printf("history backfill: %v", err)
		return ""
	}
	mark := strconv.FormatInt(floor.Unix(), 10)
	for _, a := range accounts {
		if a.CurrentUserID != "" {
			mark += fmt.Sprintf(" %d:%s", a.ID, a.CurrentUserID)
		}
	}
	return mark
}

func (d *Daemon) backfillPeople(ctx context.Context, floor time.Time, lastTry bool) (err error) {
	d.trackedPipelineRun("people-backfill", func() pipelineRunStats {
		inTok0, outTok0, cost0, totalAPI0 := d.peoplePipe.AccumulatedUsage()
		var n int
		n, err = d.peoplePipe.RunBackfill(ctx, float64(floor.Unix()), float64(time.Now().Unix()), lastTry)
		if err != nil {
			d.logger.Printf("history backfill: people cards: %v", err)
		}
		// ctx is the runner's budget ctx: only the loop's cancel or the
		// shutdown is benign, its passed deadline is a failure.
		reportErr := err
		if isLoopCancelErr(ctx, err) {
			reportErr = nil // cancelled, not failed: no stamp, retried on a later Step
		} else if localonly.IsItemError(err) {
			d.recordBackfillLocalFailure()
		}
		inTok, outTok, cost, totalAPI := d.peoplePipe.AccumulatedUsage()
		return pipelineRunStats{items: n, inTok: inTok - inTok0, outTok: outTok - outTok0,
			cost: cost - cost0, totalAPI: totalAPI - totalAPI0, err: reportErr}
	})
	return err
}

func (d *Daemon) backfillLocalFailuresPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "people_backfill_attempts.txt")
}

// backfillLocalFailuresToday is how many people runs of onSlackBackfillDone
// the local model failed today.
func (d *Daemon) backfillLocalFailuresToday() int {
	m := loadAttemptMarker(d.backfillLocalFailuresPath())
	if m.date != time.Now().Format(time.DateOnly) {
		return 0
	}
	return m.attempts
}

func (d *Daemon) recordBackfillLocalFailure() {
	n := d.backfillLocalFailuresToday() + 1
	marker := attemptMarker{date: time.Now().Format(time.DateOnly), attempts: n}
	if err := saveAttemptMarker(d.backfillLocalFailuresPath(), marker); err != nil {
		d.logger.Printf("history backfill: saving the people attempts: %v", err)
	}
	if n == maxDailyAIAttempts {
		d.logger.Printf("history backfill: people cards: the local model failed %d times today, will retry tomorrow", n)
	}
}

// slackSource backfills one Slack account: search fetch, then chunk digests
// and the chunk's daily rollups.
type slackSource struct {
	o  *sync.Orchestrator
	id int64
	d  *Daemon
}

func (s slackSource) Kind() string     { return "slack" }
func (s slackSource) AccountID() int64 { return s.id }

func (s slackSource) Fetch(ctx context.Context, from, to time.Time) error {
	_, err := s.o.BackfillSearch(ctx, from, to)
	return backfillErr(err)
}

// backfillErr maps a source's transient failure to the runner's hold, so the
// chunk is retried on a later cycle without a strike (R23, #580). Strikes
// are left for errors about the chunk's data, such as an AI reply that
// cannot be used. Any other error passes through unchanged.
func backfillErr(err error) error {
	if err == nil || digest.ProviderDeferred(err) || errors.Is(err, historybackfill.ErrHold) || !transientErr(err) {
		return err
	}
	return fmt.Errorf("%w: %w", historybackfill.ErrHold, err)
}

// transientErr reports a failure that says nothing about the chunk's data:
// an incomplete Slack search (rate limit, partial pages), digest-lock
// contention, a transport-level AI failure (digest.ErrAICall), a failure the
// digests count and give up on themselves (digest.ErrLocalRetry), a spent AI
// limit (a routed one is a provider wait instead), a timeout,
// the network (dial, DNS, reset, a cut body), a busy database, and a Gmail or
// token-endpoint 429/5xx or quota 403. A chunk failure made of several errors
// (digest.ChunkErrors) is transient only when every one of them is, each
// judged alone: one data error makes it a strike (F8). A quota wait beside any
// other failure is a strike too; a wait for the local model is not.
func transientErr(err error) bool {
	// A typed wait joined with an ordinary cause must not inherit the wait's
	// legacy ErrAICall marker and hide the material/storage error.
	if hasQuotaWait(err) {
		return digest.ProviderDeferred(err)
	}
	var chunk *digest.ChunkErrors
	if errors.As(err, &chunk) && len(chunk.Errs) > 0 {
		for _, e := range chunk.Errs {
			if !transientErr(e) {
				return false
			}
		}
		return true
	}
	if hasProviderWait(err) { // of the local model
		return digest.ProviderDeferred(err)
	}
	var gmailErr *gmail.StatusError
	return errors.Is(err, sync.ErrBackfillIncomplete) ||
		errors.Is(err, digest.ErrDigestLocked) ||
		errors.Is(err, digest.ErrAICall) ||
		errors.Is(err, digest.ErrLocalRetry) ||
		providers.IsQuota(err) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		digest.NetworkFailure(err) ||
		db.IsBusy(err) ||
		(errors.As(err, &gmailErr) && gmailErr.Transient())
}

// hasProviderWait only detects mixed aggregates so their ordinary failure
// policy survives. Only digest.ProviderDeferred decides whether to defer.
func hasProviderWait(err error) bool {
	if err == nil {
		return false
	}
	if digest.ProviderDeferred(err) {
		return true
	}
	if many, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range many.Unwrap() {
			if hasProviderWait(child) {
				return true
			}
		}
	}
	if one, ok := err.(interface{ Unwrap() error }); ok {
		return hasProviderWait(one.Unwrap())
	}
	return false
}

// hasQuotaWait is hasProviderWait without the waits for the local model.
func hasQuotaWait(err error) bool {
	if err == nil {
		return false
	}
	if many, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(many.Unwrap(), hasQuotaWait)
	}
	return hasQuotaWait(errors.Unwrap(err)) || digest.ProviderDeferred(err) && localonly.AsWait(err) == nil
}

func (s slackSource) Process(ctx context.Context, from, to time.Time) (bool, error) {
	d := s.d
	if !d.config.Digest.Enabled || d.digestPipe == nil {
		return true, nil
	}
	fromTS, toTS := float64(from.Unix()), float64(to.Unix())
	res, _, err := d.digestPipe.RunBackfillWindow(ctx, s.id, fromTS, toTS)
	if err != nil || !res.Complete {
		return false, backfillErr(err)
	}
	// The rollups' digest-lock contention is a hold, like the window's (which
	// reports it as incomplete); any other lock error is a failure (F8).
	if err := d.digestPipe.RunBackfillRollupsForAccount(ctx, s.id, fromTS, toTS); err != nil {
		return false, backfillErr(err)
	}
	return true, nil
}

// gmailSource backfills one Google account's mail: range fetch, then that
// account's ideas stream digests over the chunk (R28). The stream digests
// are consolidated by the regular ideas run, which keeps the ideas.enabled
// gate.
type gmailSource struct {
	s  mailSyncer
	id int64
	d  *Daemon
}

func (g gmailSource) Kind() string     { return "gmail" }
func (g gmailSource) AccountID() int64 { return g.id }

func (g gmailSource) Fetch(ctx context.Context, from, to time.Time) error {
	_, err := g.s.FetchRange(ctx, from, to)
	return backfillErr(err)
}

func (g gmailSource) Process(ctx context.Context, from, to time.Time) (bool, error) {
	return g.d.backfillStreams(backfillResumeKey{"gmail", g.id, from.Unix()}, from,
		func(start time.Time) (time.Time, bool, error) {
			return g.d.ideasPipe.BackfillEmail(ctx, g.id, start, to)
		})
}

// jiraSource backfills one Jira account's stream digests (R29). Fetch is a
// no-op: Jira's first sync is a full scan, so every issue is already stored.
type jiraSource struct {
	id int64
	d  *Daemon
}

func (j jiraSource) Kind() string                                    { return "jira" }
func (j jiraSource) AccountID() int64                                { return j.id }
func (jiraSource) Fetch(context.Context, time.Time, time.Time) error { return nil }

func (j jiraSource) Process(ctx context.Context, from, to time.Time) (bool, error) {
	return j.d.backfillStreams(backfillResumeKey{"jira", j.id, from.Unix()}, from,
		func(start time.Time) (time.Time, bool, error) {
			return j.d.ideasPipe.BackfillJira(ctx, j.id, start, to)
		})
}

// backfillResumeKey names one chunk of one account's stage-1 drain: the
// source kind, the account and the chunk's start (unix seconds).
type backfillResumeKey struct {
	kind    string
	account int64
	from    int64
}

// backfillStreams runs one account's stage-1 stream drain under the ideas
// backfill lock, gated on streams.enabled. A held lock is not an error: the
// chunk is retried next cycle. The drain starts at the chunk's resume point
// when an earlier attempt was held or failed part-way (F2), so a chunk cut by
// the budget deadline or the drain's cycle cap does not re-pay the stage-1
// calls it already made; the point is dropped once the chunk completes.
func (d *Daemon) backfillStreams(key backfillResumeKey, from time.Time, drain func(start time.Time) (time.Time, bool, error)) (bool, error) {
	if d.ideasPipe == nil || !d.config.Streams.Enabled {
		return true, nil
	}
	release, err := ideas.AcquireBackfillLock(d.config.WorkspaceDir(), "daemon history backfill")
	if errors.Is(err, ideas.ErrBackfillLockHeld) {
		d.logger.Printf("history backfill: %s chunk waits — %v", key.kind, err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer release()
	start := from
	if r, ok := d.backfillResume[key]; ok {
		start = r
	}
	reached, complete, err := drain(start)
	err = backfillErr(err)
	if complete {
		delete(d.backfillResume, key)
		return true, err
	}
	if reached.After(start) {
		if d.backfillResume == nil {
			d.backfillResume = map[backfillResumeKey]time.Time{}
		}
		d.backfillResume[key] = reached
	}
	return false, err
}

// imapSource backfills one IMAP/Outlook mailbox like gmailSource: range
// fetch through s, then that mailbox's ideas stream digests over the chunk
// (#615) — none for a mailbox whose address is already mined as a Gmail
// account or an earlier mailbox (ideas.BackfillImap completes the chunk
// without an AI call). id is the email_accounts row.
type imapSource struct {
	s  mailSyncer
	id int64
	d  *Daemon
}

func (m imapSource) Kind() string     { return "imap" }
func (m imapSource) AccountID() int64 { return m.id }

func (m imapSource) Fetch(ctx context.Context, from, to time.Time) error {
	_, err := m.s.FetchRange(ctx, from, to)
	return backfillErr(err)
}

func (m imapSource) Process(ctx context.Context, from, to time.Time) (bool, error) {
	return m.d.backfillStreams(backfillResumeKey{"imap", m.id, from.Unix()}, from,
		func(start time.Time) (time.Time, bool, error) {
			return m.d.ideasPipe.BackfillImap(ctx, m.id, start, to)
		})
}
