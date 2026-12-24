package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/localonly"
	"watchtower/internal/logredact"
	"watchtower/internal/prompts"
)

// ErrGenerating says that another process is making the same result of the
// same recording right now.
var ErrGenerating = errors.New("this is already being generated for the recording")

// generationWait is how long an owner's action waits for such a run.
var generationWait = 10 * time.Minute

// generationLockDir holds the lock files, in the workspace folder.
const generationLockDir = "meeting_locks"

// unusable is an error about the recording itself: it is gone, private or
// holds nothing to work on, so no later try can succeed.
type unusable struct{ error }

func isUnusable(err error) bool {
	var u unusable
	return errors.As(err, &u)
}

// TranscriptForAI loads a recording an AI command is about to send to a
// provider: a missing row and a private one (MEETPRIV-01) are both errors,
// returned before anything runs or is written.
func TranscriptForAI(database *db.DB, id int64) (*db.MeetingTranscript, error) {
	tr, err := database.GetMeetingTranscript(id)
	if err != nil {
		return nil, err
	}
	if tr == nil {
		return nil, unusable{fmt.Errorf("transcript %d not found", id)}
	}
	if tr.Private {
		return nil, unusable{fmt.Errorf("recording %d is private", id)}
	}
	return tr, nil
}

// generation is a result that is made and stored for a saved recording: its
// recap or its chapters.
type generation struct {
	tag  string // of the AI call, and of its rows in ai_local_state
	name string // of the lock file
	// check refuses a recording this cannot be made from; nil checks nothing.
	check func(tr *db.MeetingTranscript) error
	done  func(d *db.DB, tr *db.MeetingTranscript) (bool, error)
	make  func(p *Pipeline, ctx context.Context, tr *db.MeetingTranscript) error
}

var (
	recapGeneration = generation{tag: prompts.MeetingRecap, name: "recap", done: recapDone, make: (*Pipeline).makeRecap}

	chaptersGeneration = generation{tag: prompts.MeetingChapters, name: "chapters",
		check: func(tr *db.MeetingTranscript) error { _, err := chapterUtterances(tr); return err },
		done:  func(_ *db.DB, tr *db.MeetingTranscript) (bool, error) { return tr.ChaptersJSON.Valid, nil },
		make:  (*Pipeline).makeChapters}
)

func recapDone(d *db.DB, tr *db.MeetingTranscript) (bool, error) {
	if tr.SummaryJSON.Valid {
		return true, nil
	}
	own, err := d.GetMeetingRecapByTranscript(tr.ID)
	return own != nil, err
}

// SetWarnings sends the bookkeeping warnings of GenerateAndStoreRecap and
// GenerateAndStoreChapters to w (a command's stderr) instead of the log.
func (p *Pipeline) SetWarnings(w io.Writer) { p.warnings = w }

func (p *Pipeline) warnf(format string, args ...any) {
	if p.warnings != nil {
		fmt.Fprintf(p.warnings, "warning: "+format+"\n", args...)
		return
	}
	p.logger.Printf("meeting: "+format, args...)
}

// GenerateAndStoreRecap makes the recap of a saved recording and stores it
// (storeRecap says where). With skipIfDone it leaves a recap that is there
// alone; without, it makes a new one, unless another process finished the
// first one while this one waited for it.
func (p *Pipeline) GenerateAndStoreRecap(ctx context.Context, transcriptID int64, skipIfDone bool) error {
	_, err := p.generate(ctx, recapGeneration, transcriptID, skipIfDone)
	return err
}

// GenerateAndStoreChapters is GenerateAndStoreRecap for the chapters. They
// need per-utterance segments.
func (p *Pipeline) GenerateAndStoreChapters(ctx context.Context, transcriptID int64, skipIfDone bool) error {
	_, err := p.generate(ctx, chaptersGeneration, transcriptID, skipIfDone)
	return err
}

// generate runs g once across all processes. tried is true once a model may
// have been asked. A result, or a recording that can have none, ends the wait
// for the local model whoever started the run.
func (p *Pipeline) generate(ctx context.Context, g generation, id int64, skipIfDone bool) (tried bool, err error) {
	defer func() {
		if err == nil || isUnusable(err) {
			if clearErr := p.db.ClearLocalState(g.tag, strconv.FormatInt(id, 10)); clearErr != nil {
				p.warnf("%v", clearErr)
			}
		}
	}()
	tr, err := p.usable(g, id)
	if err != nil {
		return false, err
	}
	wasDone, doneErr := g.done(p.db, tr)
	unlock, err := p.lockGeneration(ctx, g, id)
	if err != nil {
		return false, err
	}
	defer unlock()
	// Read again: another process may have worked on it until now.
	if tr, err = p.usable(g, id); err != nil {
		return false, err
	}
	switch done, err := g.done(p.db, tr); {
	case err != nil && skipIfDone:
		return false, err
	case err == nil && done && (skipIfDone || (doneErr == nil && !wasDone)):
		return false, nil
	}
	return true, g.make(p, ctx, tr)
}

func (p *Pipeline) usable(g generation, id int64) (*db.MeetingTranscript, error) {
	tr, err := TranscriptForAI(p.db, id)
	if err == nil && g.check != nil {
		err = g.check(tr)
	}
	return tr, err
}

func (p *Pipeline) generationLockPath(g generation, id int64) (string, error) {
	dir := filepath.Join(p.cfg.WorkspaceDir(), generationLockDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating the folder of the recordings' locks: %w", err)
	}
	return filepath.Join(dir, fmt.Sprintf("%d.%s.lock", id, g.name)), nil
}

// lockGeneration keeps every other process from making the same result. The
// owner's action waits for one that runs; background work comes back later.
func (p *Pipeline) lockGeneration(ctx context.Context, g generation, id int64) (unlock func(), err error) {
	path, err := p.generationLockPath(g, id)
	if err != nil {
		return nil, err
	}
	if runsInBackground(ctx) {
		unlock, ok, err := fsutil.TryLockFile(path)
		if err == nil && !ok {
			err = ErrGenerating
		}
		return unlock, err
	}
	wait, cancel := context.WithTimeout(ctx, generationWait)
	defer cancel()
	unlock, err = fsutil.LockFile(wait, path)
	if err != nil && ctx.Err() == nil && wait.Err() != nil {
		err = ErrGenerating
	}
	return unlock, err
}

func runsInBackground(ctx context.Context) bool {
	origin, _ := aiconsent.OriginOf(ctx)
	return origin == aiconsent.OriginBackground
}

// startRun opens a pipeline_runs row and returns the func that closes it.
// Failures of either are only warned about.
func (p *Pipeline) startRun(ctx context.Context, name string) func(items int, usage *digest.Usage, err error) {
	source := "cli"
	if runsInBackground(ctx) {
		source = "daemon"
	}
	runID, err := p.db.CreatePipelineRun(name, source, "auto")
	if err != nil {
		p.warnf("recording %s pipeline run: %v", name, err)
	}
	return func(items int, usage *digest.Usage, err error) {
		in, out, api, errMsg := 0, 0, 0, ""
		if usage != nil {
			in, out, api = usage.InputTokens(), usage.OutputTokens(), usage.TotalAPITokens()
		}
		if err != nil {
			errMsg = logredact.Full(err)
		}
		if err := p.db.CompletePipelineRun(runID, items, in, out, 0, api, nil, nil, errMsg); err != nil {
			p.warnf("completing %s pipeline run %d: %v", name, runID, err)
		}
	}
}

// refresh reads again what may have changed during a model call, which can
// take many minutes: the event the recording is linked to, its own recap copy
// and its chapters. A recording deleted meanwhile is an error.
func (p *Pipeline) refresh(tr *db.MeetingTranscript) error {
	now, err := p.db.GetMeetingTranscript(tr.ID)
	if err != nil {
		p.warnf("%v", err)
		return nil
	}
	if now == nil {
		return unusable{fmt.Errorf("transcript %d not found", tr.ID)}
	}
	tr.EventID, tr.SummaryJSON, tr.ChaptersJSON = now.EventID, now.SummaryJSON, now.ChaptersJSON
	return nil
}

func (p *Pipeline) makeRecap(ctx context.Context, tr *db.MeetingTranscript) error {
	complete := p.startRun(ctx, "meeting_transcript")
	res, usage, err := p.GenerateTranscriptRecap(ctx, tr.EventID.String, tr.TranscriptText)
	if err != nil {
		complete(0, nil, err)
		return err
	}
	recapJSON, err := json.Marshal(res)
	if err != nil {
		complete(0, nil, err)
		return fmt.Errorf("marshalling recap: %w", err)
	}
	if err = p.refresh(tr); err == nil {
		err = p.storeRecap(tr, string(recapJSON))
	}
	complete(1, usage, err)
	return err
}

// storeRecap writes a generated recap where the recording's Recap
// tab reads it (Swift RecordingDetailView resolves meeting_recaps by
// transcript_id, then by event_id, then falls back to summary_json):
//   - the recording's OWN meeting_recaps row (transcript_id = tr.ID, written by
//     an earlier save or copied from summary_json by Swift linkToEvent) is
//     refreshed in place. It is this recording's recap, never one the user
//     pasted (a paste rewrites transcript_id to NULL), so an explicit
//     `transcript recap <id>` — the recap-refresh hint's Regenerate — must
//     replace what is shown rather than hide the result in summary_json;
//   - otherwise the collision guard, mirroring Swift linkToEvent: a recap-less
//     event gets a new meeting_recaps row, while an event that already has one
//     (pasted, or another recording's) keeps it and the recap lands in
//     summary_json. On save the row is brand new, so only this branch applies.
//
// When the recap lands in meeting_recaps and the recording also holds its own
// summary_json copy, that copy (and its summary_updated_at stamp, which the
// Swift hint reads for such a row) is refreshed in the same transaction
// (db.WriteTranscriptRecap), so the two never diverge.
// A failed lookup falls back to summary_json with a warning — never an
// overwrite.
func (p *Pipeline) storeRecap(tr *db.MeetingTranscript, recapJSON string) error {
	own, err := p.db.GetMeetingRecapByTranscript(tr.ID)
	if err != nil {
		p.warnf("checking transcript %d's own recap (falling back to summary_json): %v", tr.ID, err)
		return p.db.SetMeetingTranscriptSummary(tr.ID, recapJSON)
	}
	eventID := tr.EventID.String
	row := db.TranscriptRecapRow{
		EventID: eventID, TranscriptID: tr.ID, SourceText: tr.TranscriptText,
		RecapJSON: recapJSON, SyncSummary: tr.SummaryJSON.Valid,
	}
	if own != nil {
		row.OwnRecapID = own.ID
	} else if eventID == "" || !p.eventHasNoRecap(eventID) {
		return p.db.SetMeetingTranscriptSummary(tr.ID, recapJSON)
	}
	return p.db.WriteTranscriptRecap(row)
}

// eventHasNoRecap reports whether the event has no meeting_recaps row yet. A
// lookup error counts as "has one" (logged), so the guard errs toward
// summary_json and never overwrites.
func (p *Pipeline) eventHasNoRecap(eventID string) bool {
	existing, err := p.db.GetMeetingRecap(eventID)
	if err != nil {
		p.warnf("checking existing recap for %s (falling back to summary_json): %v", eventID, err)
		return false
	}
	return existing == nil
}

func chapterUtterances(tr *db.MeetingTranscript) ([]TranscriptUtterance, error) {
	if !tr.SegmentsJSON.Valid {
		return nil, unusable{fmt.Errorf("transcript %d has no segments — chapters need per-utterance timecodes", tr.ID)}
	}
	utterances, err := ParseTranscriptSegments([]byte(tr.SegmentsJSON.String))
	if err != nil {
		return nil, unusable{err}
	}
	return utterances, nil
}

func (p *Pipeline) makeChapters(ctx context.Context, tr *db.MeetingTranscript) error {
	utterances, err := chapterUtterances(tr)
	if err != nil {
		return err
	}
	complete := p.startRun(ctx, "meeting_chapters")
	res, usage, err := p.GenerateTranscriptChapters(ctx, tr.EventID.String, utterances, tr.DurationSec)
	if err != nil {
		complete(0, nil, err)
		return err
	}
	if err := p.storeChapters(tr, res); err != nil {
		complete(0, nil, err)
		return err
	}
	complete(1, usage, nil)
	return nil
}

func (p *Pipeline) storeChapters(tr *db.MeetingTranscript, res *ChaptersResult) error {
	if err := p.refresh(tr); err != nil {
		return err
	}
	// Regeneration must not silently wipe Action-item→Target links: stamps
	// from the previous chapters are re-keyed onto matching items in the new
	// ones (the Target rows themselves always survive).
	if tr.ChaptersJSON.Valid {
		if old, parseErr := ParseChapters([]byte(tr.ChaptersJSON.String)); parseErr == nil {
			CarryConvertedTargets(old, res)
		}
	}
	chaptersJSON, err := json.Marshal(res)
	if err != nil {
		return fmt.Errorf("marshalling chapters: %w", err)
	}
	return p.db.SetMeetingTranscriptChapters(tr.ID, string(chaptersJSON))
}

// KeepForLater records how the app's own generation of tag after a save ended
// with err. Work that waits for the local model gets a row, from which the
// daemon makes it (RetryWaiting), and is reported as waiting. A meeting too
// long for the model is remembered as given up on.
func (p *Pipeline) KeepForLater(tag string, transcriptID int64, err error) (waiting bool) {
	item := strconv.FormatInt(transcriptID, 10)
	if tooLong(err) {
		p.giveUp(tag, item)
		return false
	}
	if localonly.AsWait(err) == nil {
		return false
	}
	// The recording may have been deleted or turned private meanwhile.
	if _, err := TranscriptForAI(p.db, transcriptID); err != nil {
		p.warnf("%v", err)
		return false
	}
	if err := p.db.MarkLocalWaiting(tag, item, time.Now()); err != nil {
		p.warnf("%v", err)
		return false
	}
	return true
}

func tooLong(err error) bool {
	var item *localonly.ItemError
	return errors.As(err, &item) && item.Kind == localonly.TooLong
}

func (p *Pipeline) giveUp(tag, item string) {
	if err := p.db.SkipLocalItem(tag, item, time.Now()); err != nil {
		p.warnf("%v", err)
	}
}

// RetryWaiting makes a recap or chapters (tag) that waited for the local
// model, on whatever model the settings name now. The row stays when the work
// still has to wait (digest.ProviderDeferred, aiconsent.ErrPaused, a cancel),
// when another process is at it (ErrGenerating) and when the recording could
// not be read. Otherwise it ends: the local model gets three attempts, at a
// meeting too long for it one, and the cloud one, as after a save.
func (p *Pipeline) RetryWaiting(ctx context.Context, tag string, transcriptID int64) error {
	g := recapGeneration
	if tag == chaptersGeneration.tag {
		g = chaptersGeneration
	}
	local := digest.StaysLocal(digest.WithSource(ctx, tag), p.generator)
	tried, err := p.generate(ctx, g, transcriptID, true)
	if err == nil || !tried || isUnusable(err) || ctx.Err() != nil ||
		digest.ProviderDeferred(err) || errors.Is(err, aiconsent.ErrPaused) {
		return err
	}
	item := strconv.FormatInt(transcriptID, 10)
	switch {
	case tooLong(err):
		p.giveUp(tag, item)
	case local || localonly.IsItemError(err):
		attempts, skipped, recordErr := p.db.RecordLocalFailure(tag, item, time.Now())
		if recordErr != nil {
			return errors.Join(err, recordErr)
		}
		if skipped {
			return fmt.Errorf("the local model failed %d times, giving up: %w", attempts, err)
		}
	default:
		if clearErr := p.db.ClearLocalState(tag, item); clearErr != nil {
			return errors.Join(err, clearErr)
		}
	}
	return err
}
