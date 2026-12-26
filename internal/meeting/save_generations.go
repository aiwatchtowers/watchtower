package meeting

import (
	"context"
	"database/sql"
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

// ErrTranscriptChanged says that the recording was edited while its prompt
// waited for the model, each time it was built (sendTries). Nothing was sent.
var ErrTranscriptChanged = errors.New("the transcript changed while this was being generated, please try again")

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
	if err := sharable(tr, id); err != nil {
		return nil, err
	}
	return tr, nil
}

// sharable refuses recording id when it is gone (tr is nil) or private.
func sharable(tr *db.MeetingTranscript, id int64) error {
	if tr == nil {
		return unusable{fmt.Errorf("transcript %d not found", id)}
	}
	if tr.Private {
		return unusable{fmt.Errorf("recording %d is private", id)}
	}
	return nil
}

// generation is a result that is made and stored for a saved recording: its
// recap or its chapters.
type generation struct {
	tag  string // of the AI call, and of its rows in ai_local_state
	name string // of the lock file
	// check refuses a recording this cannot be made from; nil checks nothing.
	check func(tr *db.MeetingTranscript) error
	// text is the part of the recording the prompt is built from.
	text func(tr *db.MeetingTranscript) string
	done func(d *db.DB, tr *db.MeetingTranscript) (bool, error)
	make func(p *Pipeline, ctx context.Context, g generation, tr *db.MeetingTranscript) error
}

var (
	recapGeneration = generation{tag: prompts.MeetingRecap, name: "recap",
		text: func(tr *db.MeetingTranscript) string { return tr.TranscriptText },
		done: recapDone, make: (*Pipeline).makeRecap}

	chaptersGeneration = generation{tag: prompts.MeetingChapters, name: "chapters",
		text:  func(tr *db.MeetingTranscript) string { return tr.SegmentsJSON.String },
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
	return p.generate(ctx, recapGeneration, transcriptID, skipIfDone)
}

// GenerateAndStoreChapters is GenerateAndStoreRecap for the chapters. They
// need per-utterance segments.
func (p *Pipeline) GenerateAndStoreChapters(ctx context.Context, transcriptID int64, skipIfDone bool) error {
	return p.generate(ctx, chaptersGeneration, transcriptID, skipIfDone)
}

// sendTries is how often a prompt is built before edits that keep arriving
// while it waits for the model end the run.
const sendTries = 3

// generate runs g once across all processes. A result, or a recording that can
// have none, ends the wait for the local model whoever started the run.
func (p *Pipeline) generate(ctx context.Context, g generation, id int64, skipIfDone bool) (err error) {
	defer func() {
		if noteErr := localonly.NoteAnswer(p.db); noteErr != nil {
			p.warnf("%v", noteErr)
		}
		if err == nil || isUnusable(err) {
			if clearErr := p.db.ClearLocalState(g.tag, strconv.FormatInt(id, 10)); clearErr != nil {
				p.warnf("%v", clearErr)
			}
		}
	}()
	tr, err := p.usable(g, id)
	if err != nil {
		return err
	}
	wasDone, doneErr := g.done(p.db, tr)
	unlock, err := p.lockGeneration(ctx, g, id)
	if err != nil {
		return err
	}
	defer unlock()
	// Read again: another process may have worked on it until now.
	if tr, err = p.usable(g, id); err != nil {
		return err
	}
	switch done, err := g.done(p.db, tr); {
	case err != nil && skipIfDone:
		return err
	case err == nil && done && (skipIfDone || (doneErr == nil && !wasDone)):
		return nil
	}
	for try := 1; ; try++ {
		built := tr
		err = g.make(p, digest.WithSendCheck(ctx, func() error {
			if err := p.unchanged(g, built); err != nil {
				return refusedSend{err}
			}
			return nil
		}), g, built)
		var refused refusedSend
		if try == sendTries || !errors.As(err, &refused) || !errors.Is(err, ErrTranscriptChanged) {
			return err
		}
		// Edited while the prompt waited for the model: build it anew.
		if tr, err = p.usable(g, id); err != nil {
			return err
		}
	}
}

// unchanged is nil while the recording may still be sent and its text is the
// one built was made from.
func (p *Pipeline) unchanged(g generation, built *db.MeetingTranscript) error {
	now, err := p.db.GetMeetingTranscript(built.ID)
	if err != nil {
		return err
	}
	return g.stillFrom(built, now)
}

// stillFrom checks now, the recording as it is stored, against tr, which a
// prompt was built from.
func (g generation) stillFrom(tr, now *db.MeetingTranscript) error {
	if err := sharable(now, tr.ID); err != nil {
		return err
	}
	if g.text(tr) != g.text(now) {
		return ErrTranscriptChanged
	}
	return nil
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
//
// The lock only prevents a second result. Where it cannot be taken at all, the
// owner's action goes on without it.
func (p *Pipeline) lockGeneration(ctx context.Context, g generation, id int64) (unlock func(), err error) {
	path, err := p.generationLockPath(g, id)
	if runsInBackground(ctx) {
		if err != nil {
			return nil, err
		}
		unlock, ok, err := fsutil.TryLockFile(path)
		if err == nil && !ok {
			err = ErrGenerating
		}
		return unlock, err
	}
	if err == nil {
		wait, cancel := context.WithTimeout(ctx, generationWait)
		defer cancel()
		unlock, err = fsutil.LockFile(wait, path)
		switch {
		case err == nil:
			return unlock, nil
		case ctx.Err() != nil:
			return nil, err
		case wait.Err() != nil:
			return nil, ErrGenerating
		}
	}
	p.warnf("generating without the recording's lock: %v", err)
	return func() {}, nil
}

func runsInBackground(ctx context.Context) bool {
	origin, _ := aiconsent.OriginOf(ctx)
	return origin == aiconsent.OriginBackground
}

// startRun opens a pipeline_runs row and returns the func that closes it. A
// database that refuses the row would refuse the result too, so background
// work ends there, before a call is paid for; the owner's action goes on.
func (p *Pipeline) startRun(ctx context.Context, name string) (complete func(items int, usage *digest.Usage, err error), err error) {
	source := "cli"
	if runsInBackground(ctx) {
		source = "daemon"
	}
	runID, err := p.db.CreatePipelineRun(name, source, "auto")
	if err != nil {
		if runsInBackground(ctx) {
			return nil, err
		}
		p.warnf("recording %s pipeline run: %v", name, err)
	}
	return func(items int, usage *digest.Usage, err error) {
		in, out, api, errMsg := 0, 0, 0, ""
		if usage != nil {
			in, out, api = usage.InputTokens(), usage.OutputTokens(), usage.TotalAPITokens()
		}
		switch {
		case errors.Is(err, aiconsent.ErrPaused) || isUnusable(err) || errors.Is(err, ErrTranscriptChanged):
			items = 0 // the owner's doing: a skip, not a failure
		case err != nil:
			errMsg = logredact.Full(err)
		}
		if err := p.db.CompletePipelineRun(runID, items, in, out, 0, api, nil, nil, errMsg); err != nil {
			p.warnf("completing %s pipeline run %d: %v", name, runID, err)
		}
	}, nil
}

func (p *Pipeline) makeRecap(ctx context.Context, g generation, tr *db.MeetingTranscript) error {
	complete, err := p.startRun(ctx, "meeting_transcript")
	if err != nil {
		return err
	}
	res, usage, err := p.GenerateTranscriptRecap(ctx, tr.EventID.String, tr.TranscriptText)
	if err != nil {
		err = callFailed(err)
		complete(0, nil, err)
		return err
	}
	recapJSON, err := json.Marshal(res)
	if err != nil {
		complete(0, nil, err)
		return fmt.Errorf("marshalling recap: %w", err)
	}
	err = p.storeRecap(g, tr, string(recapJSON))
	complete(1, usage, err)
	return err
}

// store runs write in one transaction with the check that the recording may
// still have a result: a call can take many minutes, and the owner may have
// deleted or closed it since. A text edited since refuses nothing: naming a
// speaker meanwhile is usual, and the call is paid for. now is the recording
// as it is stored.
func (p *Pipeline) store(g generation, tr *db.MeetingTranscript, write func(tx *sql.Tx, now *db.MeetingTranscript) error) error {
	err := p.db.WithMeetingTranscriptTx(tr.ID, func(tx *sql.Tx, now *db.MeetingTranscript) error {
		if err := sharable(now, tr.ID); err != nil {
			return err
		}
		return write(tx, now)
	})
	if err != nil && !isUnusable(err) {
		p.warnf("the %s of recording %d was made but could not be stored: %v", g.name, tr.ID, err)
	}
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
// (db.WriteTranscriptRecapTx), so the two never diverge.
// A failed lookup falls back to summary_json with a warning — never an
// overwrite.
func (p *Pipeline) storeRecap(g generation, tr *db.MeetingTranscript, recapJSON string) error {
	row := db.TranscriptRecapRow{
		EventID: tr.EventID.String, TranscriptID: tr.ID, SourceText: tr.TranscriptText, RecapJSON: recapJSON,
	}
	// The event may have been linked or deleted during the call.
	if now, err := p.db.GetMeetingTranscript(tr.ID); err != nil {
		return err
	} else if now != nil {
		row.EventID = now.EventID.String
	}
	inRecaps := false
	own, err := p.db.GetMeetingRecapByTranscript(tr.ID)
	switch {
	case err != nil:
		p.warnf("checking transcript %d's own recap (falling back to summary_json): %v", tr.ID, err)
	case own != nil:
		row.OwnRecapID, inRecaps = own.ID, true
	default:
		inRecaps = row.EventID != "" && p.eventHasNoRecap(row.EventID)
	}
	return p.store(g, tr, func(tx *sql.Tx, now *db.MeetingTranscript) error {
		if !inRecaps {
			return db.SetMeetingTranscriptSummaryTx(tx, tr.ID, recapJSON)
		}
		row.SyncSummary = now.SummaryJSON.Valid
		return db.WriteTranscriptRecapTx(tx, row)
	})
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

func (p *Pipeline) makeChapters(ctx context.Context, g generation, tr *db.MeetingTranscript) error {
	utterances, err := chapterUtterances(tr)
	if err != nil {
		return err
	}
	complete, err := p.startRun(ctx, "meeting_chapters")
	if err != nil {
		return err
	}
	res, usage, err := p.GenerateTranscriptChapters(ctx, tr.EventID.String, utterances, tr.DurationSec)
	if err != nil {
		err = callFailed(err)
		complete(0, nil, err)
		return err
	}
	if err := p.storeChapters(g, tr, res); err != nil {
		complete(0, nil, err)
		return err
	}
	complete(1, usage, nil)
	return nil
}

func (p *Pipeline) storeChapters(g generation, tr *db.MeetingTranscript, res *ChaptersResult) error {
	return p.store(g, tr, func(tx *sql.Tx, now *db.MeetingTranscript) error {
		// Regeneration must not silently wipe Action-item→Target links: stamps
		// from the previous chapters are re-keyed onto matching items in the new
		// ones (the Target rows themselves always survive).
		if now.ChaptersJSON.Valid {
			if old, parseErr := ParseChapters([]byte(now.ChaptersJSON.String)); parseErr == nil {
				CarryConvertedTargets(old, res)
			}
		}
		chaptersJSON, err := json.Marshal(res)
		if err != nil {
			return fmt.Errorf("marshalling chapters: %w", err)
		}
		return db.SetMeetingTranscriptChaptersTx(tx, tr.ID, string(chaptersJSON))
	})
}
