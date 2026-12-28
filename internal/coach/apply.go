package coach

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/logredact"
)

var (
	// ErrStale refuses an Accept whose destination no longer holds the text
	// the proposal was made against; the proposal is marked superseded.
	ErrStale = errors.New("the text changed since this proposal — it is superseded")
	// ErrChangedSince refuses a Rollback whose destination no longer holds the
	// accepted text; the owner sees the diff and may force it.
	ErrChangedSince = errors.New("the text changed since this edit")
	// ErrInvalidEdit refuses an Accept whose text breaks the destination's rules.
	ErrInvalidEdit = errors.New("the text breaks its destination's rules")

	errNotSupported = errors.New("this destination is not supported yet")
)

// baselineWindow is the period before an Accept its baseline is measured over.
const baselineWindow = 14 * 24 * time.Hour

// Applier carries out the owner's decisions on coach proposals: the only code
// that writes the owner's setup. Errors name the proposal id and destination,
// never the text (FILES-01).
type Applier struct {
	DB       *db.DB
	AgentLog *agentlogdb.DB
	// Home is the home folder ~/.claude/settings.json lives in (a seam:
	// os.UserHomeDir in production, a temp dir in tests).
	Home string
	// CodexHome is Codex's home ($CODEX_HOME when the owner set one); ""
	// means <Home>/.codex.
	CodexHome string
	// LoginEnv is the owner's login shell's environment (nil map: this
	// process's own), read only for a harness file: its variables may move the
	// agent's config folder (harness.CoachFolders). nil means the default one.
	LoginEnv func() map[string]string
	// Getenv is Env.Getenv: the environment the modules' facets read.
	Getenv func(string) string
	Now    func() time.Time
	// RepoState reads the git state of one workbench repository file
	// (folder, its relative path); RepoBranch the branch checked out in a
	// workbench folder ("detached:<short sha>" for a detached HEAD). Both are
	// seams with no default here — internal/coach runs no git (COACH-01) — and
	// cmd fills them over workbenchgit's read-only helpers. A nil RepoState
	// refuses every Accept of a repository file.
	RepoState  func(folder, rel string) (RepoFileState, error)
	RepoBranch func(folder string) (string, error)
	// The pull-request seams (repopr.go), filled by cmd only — the coach CLI
	// processes the owner starts — over workbenchgit; the daemon leaves them
	// nil. RepoRoute decides how a workbench folder takes a repository edit:
	// PR true opens a pull request (a GitHub folder), false keeps the
	// working-copy route; ErrNoGH for a GitHub folder without a logged-in gh.
	// A nil RepoRoute is the working-copy route for every folder. RepoPublish
	// commits req.After over req.Before on req.Branch and opens (or finds)
	// its pull request, returning its URL and the branch pushed; RepoPRState
	// reads a pull request's state (OPEN, CLOSED or MERGED) and when it was
	// merged; RepoClosePR closes an open one. Their failures carry the
	// mirrored sentinels (ErrNoGH, ErrBaseDiffers, ErrPushFailed, ErrPRFailed,
	// ErrTimeout).
	RepoRoute   func(folder string) (RepoRoute, error)
	RepoPublish func(folder string, req RepoPublishReq) (prURL, branch string, err error)
	RepoPRState func(folder, url string) (state string, mergedAt time.Time, err error)
	RepoClosePR func(folder, url string) error
}

// env is where a's file destinations live.
func (a *Applier) env() Env {
	return Env{Home: a.Home, CodexHome: a.CodexHome, LoginEnv: a.LoginEnv, Getenv: a.Getenv, RepoState: a.RepoState}
}

func (a *Applier) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// AcceptResult is what an Accept changed beyond the destination: for a pack
// overlay, how many installed copies of the skill were re-rendered and how
// many were left because the owner edited them by hand; for a workbench
// repository file, the file written, relative to the workbench folder, and
// the branch checked out there at the write ("detached:<short sha>" for a
// detached HEAD; "" when it could not be read, and for every other
// destination). An Accept that opened a pull request has its URL in PRURL
// and its branch (coach/<workspace token>/proposal-<id>) in WrittenBranch; the working copy
// was not written.
type AcceptResult struct {
	PackCopiesUpdated, PackCopiesDrifted int
	WrittenPath, WrittenBranch           string
	PRURL                                string
}

// Accept applies an open proposal (accept); a pack overlay then re-renders
// the skill's installed copies (rerenderPack) and the result counts them.
func (a *Applier) Accept(id int64, edited string) (AcceptResult, error) {
	p, err := a.DB.GetCoachProposal(id)
	if err != nil {
		return AcceptResult{}, err
	}
	r, err := a.accept(p, edited)
	if err != nil {
		return AcceptResult{}, err
	}
	if p.Destination == DestPackOverlay {
		r.PackCopiesUpdated, r.PackCopiesDrifted = a.rerenderPack(p.Skill)
	}
	if isRepoDest(p.Destination) {
		r.WrittenPath, _ = RepoRelPath(p.Destination, p.Skill)
	}
	return r, nil
}

// accept applies p. edited "" applies the proposed text; otherwise edited is
// the owner's own whole after-text, checked by the same rules. The
// destination must still hold the proposal's before-text, else the proposal
// is superseded and ErrStale returned; an owner text is written by a
// compare-and-set on that before-text, so an edit made after the check is
// never overwritten. When the destination already holds the proposal's own
// after-text (an earlier Accept wrote it but failed to record it), only the
// status is written; an edited text never takes that shortcut. The
// destination is written first, then the status; when the status write fails
// the before-state is put back. A workbench repository file's branch is read
// between the two and returned ("" for any other destination). A workbench
// repository file of a folder RepoRoute sends to a pull request takes
// acceptPR instead: nothing local is read or written.
func (a *Applier) accept(p db.CoachProposal, edited string) (AcceptResult, error) {
	id := p.ID
	if p.Status != "open" {
		return AcceptResult{}, fmt.Errorf("coach proposal %d is %s, not open: %w", id, p.Status, db.ErrCoachStateChanged)
	}
	// decided_at is stored to the second, so the baseline window ends at
	// the same second: an event later in that second counts after Accept
	// only, never on both sides.
	now := a.now().UTC().Truncate(time.Second)
	folder, pr := "", false
	if isRepoDest(p.Destination) {
		var err error
		if folder, pr, err = a.repoRoute(p); err != nil { // a no_gh refusal needs no measure
			return AcceptResult{}, fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
		}
	}
	// The slow measure runs before the destination is read, so the read and
	// the write stay adjacent.
	baseline, err := a.baseline(p, now)
	if err != nil {
		return AcceptResult{}, fmt.Errorf("coach proposal %d: measuring the baseline: %w", id, err)
	}
	if pr {
		return a.acceptPR(p, folder, edited, baseline, now)
	}
	branch, err := a.acceptLocal(p, edited, baseline, now)
	return AcceptResult{WrittenBranch: branch}, err
}

// acceptLocal is accept's working-copy route: every destination but a
// repository file of a pull-request folder.
func (a *Applier) acceptLocal(p db.CoachProposal, edited string, baseline db.CoachBaseline, now time.Time) (string, error) {
	id := p.ID
	if isRepoDest(p.Destination) {
		// The git check is not repeated after the write, which makes the path
		// dirty itself (spec §4.3a).
		if err := a.checkRepo(p); err != nil {
			return "", fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
		}
	}
	cur, err := a.readCurrent(p)
	if err != nil {
		return "", fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
	}
	after := p.AfterText
	if edited != "" {
		after = edited
	}
	if cur.guessed && cur.Text != p.BeforeText {
		return "", folderUnknown(p)
	}
	if cur.Text != p.BeforeText {
		// Recovery only: an edited text always takes the normal path below.
		if cur.Text == p.AfterText {
			// The branch now, which may not be the one of the earlier write.
			branch := a.writtenBranch(p)
			if err := a.DB.MarkCoachAccepted(id, cur.Text, branch, "", baseline, now); err != nil {
				return "", fmt.Errorf("accepting coach proposal %d: %w", id, err)
			}
			return branch, nil
		}
		return "", a.supersede(p, now)
	}
	if err := ValidateAfter(cur, after); err != nil {
		return "", logredact.Errorf("coach proposal %d (%s): %w: %s", id, p.Destination, ErrInvalidEdit,
			logredact.Text(err.Error()))
	}
	w, err := a.writeDestination(p, cur, after, now)
	if errors.Is(err, ErrStale) {
		if cur.guessed {
			return "", folderUnknown(p)
		}
		return "", a.supersede(p, now)
	}
	if err != nil {
		return "", fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
	}
	branch := a.writtenBranch(p)
	if err := a.DB.MarkCoachAccepted(id, w.result, branch, "", baseline, now); err != nil {
		err = fmt.Errorf("accepting coach proposal %d: %w", id, err)
		if uerr := w.undo(); uerr != nil {
			return "", errors.Join(err, fmt.Errorf("restoring %s of coach proposal %d: %w", p.Destination, id, uerr))
		}
		return "", err
	}
	return branch, nil
}

// folderUnknown leaves p as it is: another text in a folder that is a guess
// may be another file than p's.
func folderUnknown(p db.CoachProposal) error {
	return fmt.Errorf("coach proposal %d (%s): %w", p.ID, p.Destination, errFolderUnknown)
}

// supersede closes p because its destination no longer holds its before-text.
func (a *Applier) supersede(p db.CoachProposal, now time.Time) error {
	if err := a.DB.DecideCoachProposal(p.ID, "open", "superseded", now); err != nil {
		return fmt.Errorf("coach proposal %d: %w", p.ID, err)
	}
	return fmt.Errorf("coach proposal %d (%s): %w", p.ID, p.Destination, ErrStale)
}

// Decline closes an open proposal for good: its fingerprint never returns.
func (a *Applier) Decline(id int64) error {
	if err := a.DB.DecideCoachProposal(id, "open", "declined", a.now()); err != nil {
		return fmt.Errorf("declining coach proposal %d: %w", id, err)
	}
	return nil
}

// Rollback undoes an accepted proposal. When the destination no longer holds
// the accepted edit (stillHolds) and force is false, nothing is written and it
// returns a unified diff (accepted → now) with ErrChangedSince. An owner text gets its
// before-text back; a prompt or a pack skill's overlay loses the lines this
// proposal made and gets back the ones it removed (an overlay then re-renders
// the skill's installed copies); the allow list loses the rules this proposal
// added, every other key and rule staying as it is. A proposal whose Accept
// opened a pull request is undone on GitHub instead (rollbackPR).
func (a *Applier) Rollback(id int64, force bool) (string, error) {
	r, err := a.RollbackWithResult(id, force)
	return r.Diff, err
}

// RollbackResult is what a Rollback returns: the diff (accepted → now) that
// refused it with ErrChangedSince, and the revert pull request a rollback of
// a merged pull request opened.
type RollbackResult struct{ Diff, RevertPRURL string }

// RollbackWithResult is Rollback, reporting the revert pull request too.
func (a *Applier) RollbackWithResult(id int64, force bool) (RollbackResult, error) {
	p, err := a.DB.GetCoachProposal(id)
	if err != nil {
		return RollbackResult{}, err
	}
	if p.Status != "accepted" {
		return RollbackResult{}, fmt.Errorf("coach proposal %d is %s, not accepted: %w", id, p.Status, db.ErrCoachStateChanged)
	}
	if p.PRURL != "" {
		url, diff, err := a.rollbackPR(p)
		return RollbackResult{Diff: diff, RevertPRURL: url}, err
	}
	diff, err := a.rollbackLocal(p, force)
	return RollbackResult{Diff: diff}, err
}

// rollbackLocal is Rollback of an edit Accept wrote itself.
func (a *Applier) rollbackLocal(p db.CoachProposal, force bool) (string, error) {
	id := p.ID
	cur, err := a.readCurrent(p)
	if err != nil {
		return "", fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
	}
	holds, err := a.stillHolds(p, cur)
	if err != nil {
		return "", fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, err)
	}
	// Not even forced: the text it would replace may be another file's.
	if !holds && cur.guessed {
		return "", folderUnknown(p)
	}
	if !holds && !force {
		return unifiedDiff(p.AfterText, cur.Text), fmt.Errorf("coach proposal %d (%s): %w", id, p.Destination, ErrChangedSince)
	}
	now := a.now()
	if err := a.restoreDestination(p, cur, now); err != nil {
		return "", fmt.Errorf("rolling back coach proposal %d (%s): %w", id, p.Destination, err)
	}
	if p.Destination == DestPackOverlay {
		// The rows are back: the copies follow them whatever the status write
		// does. The counts are reported for an Accept only.
		_, _ = a.rerenderPack(p.Skill)
	}
	// The destination is back; only the status is left. An accepted proposal
	// can only move to rolled_back, so a failed CAS means another rollback won.
	if err := a.DB.MarkCoachRolledBack(id, "", now); err != nil {
		return "", fmt.Errorf("rolling back coach proposal %d: %w", id, err)
	}
	return "", nil
}

// stillHolds is whether the destination still contains p's accepted edit: an
// owner text is exactly the after-text; a prompt or a pack skill's overlay
// still has every row this proposal added, with the same text; the allow list
// or the Codex rules still have every rule the proposal added. Later
// additions and rules of others do not count.
func (a *Applier) stillHolds(p db.CoachProposal, cur CurrentText) (bool, error) {
	switch p.Destination {
	case DestPromptAdd, DestPackOverlay:
		return a.linesStillHold(p)
	case DestSettingsAllow, DestCodexRulesAllow:
		have := CountLines(NonEmptyLines(cur.Text))
		for _, r := range linesAdded(p.BeforeText, p.AfterText) {
			if have[r] == 0 {
				return false, nil
			}
		}
		return true, nil
	}
	return cur.Text == p.AfterText, nil
}

// linesAdded is the lines of after that before lacks (counting repeats).
func linesAdded(before, after string) []string {
	had := CountLines(NonEmptyLines(before))
	var out []string
	for _, l := range NonEmptyLines(after) {
		if had[l] > 0 {
			had[l]--
			continue
		}
		out = append(out, l)
	}
	return out
}

// baseline measures what Accept stores over the baselineWindow before now:
// for a v2 row the signal's value and its N (none: nothing) with the metric
// as context; for a pre-v2 row (no signal) the metric, with no context.
func (a *Applier) baseline(p db.CoachProposal, now time.Time) (db.CoachBaseline, error) {
	if a.AgentLog == nil {
		return db.CoachBaseline{}, errors.New("no agent log database")
	}
	m, err := Measure(a.DB, a.AgentLog, p.WorkbenchID, now.Add(-baselineWindow), now, AgentFor(p.Destination))
	if err != nil {
		return db.CoachBaseline{}, err
	}
	metric := m.Of(p.Metric)
	if p.Signal == "" {
		return db.CoachBaseline{Value: metric.ptr(), N: metric.n()}, nil
	}
	sig := m.OfSignal(p.Signal, p.SignalArg)
	return db.CoachBaseline{Value: sig.ptr(), N: sig.n(), Context: metric.ptr()}, nil
}

func instructionField(dest string) db.InstructionField {
	switch dest {
	case DestSession:
		return db.InstructionSession
	case DestProcedure:
		return db.InstructionProcedure
	}
	return db.InstructionChat
}

func (a *Applier) settingsPath() (string, error) {
	if a.Home == "" {
		return "", errors.New("no home folder")
	}
	return claudeSettingsPath(a.Home), nil
}

func (a *Applier) claudeMDPath() (string, error) {
	if a.Home == "" {
		return "", errors.New("no home folder")
	}
	return claudeMDPath(a.Home), nil
}

// readCurrent reads p's destination as the proposer saw it (currentTexts):
// the owner text, the prompt's additions one per line, or the allow list one
// rule per line — except that a settings file the coach cannot write safely
// (a symlink, invalid JSON) is an error here, not an empty list.
func (a *Applier) readCurrent(p db.CoachProposal) (CurrentText, error) {
	t := CurrentText{Destination: p.Destination, WorkbenchID: p.WorkbenchID, PromptID: p.PromptID, Skill: p.Skill}
	if isGlobalDest(p.Destination) && p.WorkbenchID != 0 {
		return CurrentText{}, errors.New("this destination has no per-workbench text")
	}
	switch destClass(p.Destination) {
	case DestSession, DestProcedure, DestChat:
		t.Budget = BudgetOf(p.Destination, "")
		var o db.OwnerInstructions
		var err error
		if p.WorkbenchID == 0 {
			o, err = a.DB.GetOwnerInstructions()
		} else {
			o, err = a.DB.GetWorkbenchInstructions(p.WorkbenchID)
		}
		if err != nil {
			return CurrentText{}, err
		}
		switch p.Destination {
		case DestSession:
			t.Text = o.Session
		case DestProcedure:
			t.Text = o.Procedure
		default:
			t.Text = o.Chat
		}
	case DestPromptAdd, DestPackOverlay:
		t.Budget = BudgetOf(p.Destination, "")
		rows, err := a.linesOf(p).list()
		if err != nil {
			return CurrentText{}, err
		}
		t.Text = joinLines(rows)
	case DestSettingsAllow:
		path, err := a.settingsPath()
		if err != nil {
			return CurrentText{}, err
		}
		rules, err := readAllowRules(path)
		if err != nil {
			return CurrentText{}, err
		}
		t.Text = strings.Join(rules, "\n")
	case DestClaudeMDUser:
		path, err := a.claudeMDPath()
		if err != nil {
			return CurrentText{}, err
		}
		if t, err = readClaudeMD(path); err != nil {
			return CurrentText{}, err
		}
		t.WorkbenchID, t.PromptID = p.WorkbenchID, p.PromptID
	case DestClaudeSkillUser, DestCodexSkillUser, DestCodexAgentsMDUser, DestCodexRulesAllow,
		moduleSkillUser, moduleInstructionsUser:
		return a.readUserFile(p, t)
	case DestRepoClaudeMD, DestRepoAgentsMD, DestRepoClaudeSkill, DestRepoCodexSkill, DestRepoWorkflow,
		moduleSkillRepo, moduleInstructionsRepo:
		return a.readRepo(p, t)
	default:
		return CurrentText{}, errors.New("unknown destination")
	}
	return t, nil
}

// readUserFile reads p's file in the owner's home.
func (a *Applier) readUserFile(p db.CoachProposal, t CurrentText) (CurrentText, error) {
	u, err := userFileOf(a.env(), p.Destination, p.Skill)
	if err != nil {
		return CurrentText{}, err
	}
	if t.Text, err = u.readText(); err != nil {
		return CurrentText{}, err
	}
	t.Budget, t.guessed = BudgetOf(p.Destination, t.Text), u.guessed
	return t, nil
}

// swapText sets p's owner text to body only while it is still from; false
// when someone changed it in between.
func (a *Applier) swapText(p db.CoachProposal, from, body string) (bool, error) {
	f := instructionField(p.Destination)
	if p.WorkbenchID == 0 {
		return a.DB.SwapOwnerInstruction(f, from, body)
	}
	return a.DB.SwapWorkbenchInstruction(p.WorkbenchID, f, from, body)
}

// written is a destination write: the text the destination now holds (stored
// as the proposal's after_text) and how to put the before-state back.
type written struct {
	result string
	undo   func() error
}

// writeDestination writes after to p's destination, which holds cur.
func (a *Applier) writeDestination(p db.CoachProposal, cur CurrentText, after string, now time.Time) (written, error) {
	switch destClass(p.Destination) {
	case DestSession, DestProcedure, DestChat:
		ok, err := a.swapText(p, cur.Text, after)
		if err != nil {
			return written{}, err
		}
		if !ok {
			return written{}, ErrStale
		}
		return written{result: after, undo: func() error {
			ok, err := a.swapText(p, after, cur.Text)
			if err == nil && !ok {
				err = ErrChangedSince
			}
			return err
		}}, nil
	case DestPromptAdd, DestPackOverlay:
		return a.writeLines(p, after, now)
	case DestSettingsAllow:
		return a.writeAllow(p, cur, after)
	case DestClaudeMDUser:
		return a.writeClaudeMD(cur, after)
	case DestClaudeSkillUser, DestCodexSkillUser, DestCodexAgentsMDUser, DestCodexRulesAllow,
		moduleSkillUser, moduleInstructionsUser:
		// The Codex rules too: after is the whole file, its old text plus the
		// added lines (ValidateAfter).
		return a.writeUserFile(p, cur, after)
	case DestRepoClaudeMD, DestRepoAgentsMD, DestRepoClaudeSkill, DestRepoCodexSkill, DestRepoWorkflow,
		moduleSkillRepo, moduleInstructionsRepo:
		return a.writeRepoFile(p, cur, after)
	}
	return written{}, errNotSupported
}

// writeAllow appends the rules the proposal adds (after − its before-text);
// ValidateAfter has already refused an after that drops a rule. The result is
// the list as read plus those rules, so a rule someone else adds meanwhile is
// never recorded as this proposal's.
func (a *Applier) writeAllow(p db.CoachProposal, cur CurrentText, after string) (written, error) {
	path, err := a.settingsPath()
	if err != nil {
		return written{}, err
	}
	rules := linesAdded(p.BeforeText, after)
	before, out, err := AppendAllowRules(path, rules)
	if err != nil {
		return written{}, err
	}
	result := NonEmptyLines(cur.Text)
	have := CountLines(result)
	for _, r := range rules {
		if have[r] == 0 {
			have[r]++
			result = append(result, r)
		}
	}
	w := written{result: strings.Join(result, "\n"), undo: func() error { return nil }}
	if bytes.Equal(before, out) {
		return w, nil
	}
	w.undo = func() error {
		raw, _, _, err := readSettingsFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, out) {
			return errSettingsChanged
		}
		return RestoreFile(path, before)
	}
	return w, nil
}

// writeClaudeMD replaces the file's text cur.Text by after, refused with
// ErrStale when the file is no longer cur.Text. The undo puts cur.Text back
// (removing a file this write created) only while the file still holds after.
func (a *Applier) writeClaudeMD(cur CurrentText, after string) (written, error) {
	path, err := a.claudeMDPath()
	if err != nil {
		return written{}, err
	}
	existed, err := replaceClaudeMD(path, cur.Text, after)
	if errors.Is(err, errClaudeMDChanged) {
		return written{}, ErrStale
	}
	if err != nil {
		return written{}, err
	}
	return written{result: after, undo: func() error {
		if !existed {
			raw, _, ok, err := readClaudeMDFile(path)
			if err != nil || !ok {
				return err
			}
			if string(raw) != after {
				return errClaudeMDChanged
			}
			return os.Remove(path)
		}
		_, err := replaceClaudeMD(path, after, cur.Text)
		return err
	}}, nil
}

// writeUserFile replaces the text cur.Text of a skill or of an agent's
// instruction file (AGENTS.md, GEMINI.md) by after, refused with ErrStale when
// the file is no longer cur.Text. The undo puts cur.Text back only while the
// file still holds after; an instruction file this write created is written
// back empty, never removed.
func (a *Applier) writeUserFile(p db.CoachProposal, cur CurrentText, after string) (written, error) {
	u, err := userFileOf(a.env(), p.Destination, p.Skill)
	if err != nil {
		return written{}, err
	}
	err = u.replaceText(cur.Text, after)
	if errors.Is(err, u.kind.changed) {
		return written{}, ErrStale
	}
	if err != nil {
		return written{}, err
	}
	return written{result: after, undo: func() error { return u.replaceText(after, cur.Text) }}, nil
}

// restoreDestination puts p's before-state back (see Rollback).
func (a *Applier) restoreDestination(p db.CoachProposal, cur CurrentText, now time.Time) error {
	switch destClass(p.Destination) {
	case DestSession, DestProcedure, DestChat:
		ok, err := a.swapText(p, cur.Text, p.BeforeText)
		if err == nil && !ok {
			err = ErrChangedSince
		}
		return err
	case DestPromptAdd, DestPackOverlay:
		return a.restoreLines(p, now)
	case DestSettingsAllow:
		path, err := a.settingsPath()
		if err != nil {
			return err
		}
		_, _, err = removeAllowRules(path, linesAdded(p.BeforeText, p.AfterText))
		return err
	case DestClaudeMDUser:
		// The file must still be what Rollback read (and showed the owner as a
		// diff), whether or not the owner forced it.
		path, err := a.claudeMDPath()
		if err != nil {
			return err
		}
		if _, err := replaceClaudeMD(path, cur.Text, p.BeforeText); err != nil {
			if errors.Is(err, errClaudeMDChanged) {
				return ErrChangedSince
			}
			return err
		}
		return nil
	case DestClaudeSkillUser, DestCodexSkillUser, DestCodexAgentsMDUser, moduleSkillUser, moduleInstructionsUser:
		return a.restoreUserFile(p, cur)
	case DestCodexRulesAllow:
		// Only the lines this proposal added go, from the text Rollback read;
		// the owner's own lines and bytes stay.
		u, err := userFileOf(a.env(), p.Destination, p.Skill)
		if err != nil {
			return err
		}
		d, err := codexRules()
		if err != nil {
			return err
		}
		to := d.CoachRemoveRules(cur.Text, linesAdded(p.BeforeText, p.AfterText))
		if err := u.replaceText(cur.Text, to); err != nil {
			if errors.Is(err, u.kind.changed) {
				return ErrChangedSince
			}
			return err
		}
		return nil
	case DestRepoClaudeMD, DestRepoAgentsMD, DestRepoClaudeSkill, DestRepoCodexSkill, DestRepoWorkflow,
		moduleSkillRepo, moduleInstructionsRepo:
		return a.restoreRepoFile(p, cur)
	}
	return errNotSupported
}

// restoreUserFile is Rollback of a user skill or an agent's instruction file
// (AGENTS.md, GEMINI.md). Like CLAUDE.md: the file must still be what Rollback
// read. A created instruction file goes back to its empty before-text and
// stays.
func (a *Applier) restoreUserFile(p db.CoachProposal, cur CurrentText) error {
	u, err := userFileOf(a.env(), p.Destination, p.Skill)
	if err != nil {
		return err
	}
	if err := u.replaceText(cur.Text, p.BeforeText); err != nil {
		if errors.Is(err, u.kind.changed) {
			return ErrChangedSince
		}
		return err
	}
	return nil
}

// CountLines counts each line of lines.
func CountLines(lines []string) map[string]int {
	m := map[string]int{}
	for _, l := range lines {
		m[l]++
	}
	return m
}

// unifiedDiff is a one-hunk unified diff of two texts, line by line.
func unifiedDiff(from, to string) string {
	split := func(s string) []string {
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
	a, b := split(from), split(to)
	// lcs[i][j] is the longest common subsequence of a[i:] and b[j:].
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	rng := func(n int) string {
		if n == 0 {
			return "0,0"
		}
		return fmt.Sprintf("1,%d", n)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- accepted\n+++ now\n@@ -%s +%s @@\n", rng(len(a)), rng(len(b)))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out.WriteString(" " + a[i] + "\n")
			i++
			j++
		case i < len(a) && (j == len(b) || lcs[i+1][j] >= lcs[i][j+1]):
			out.WriteString("-" + a[i] + "\n")
			i++
		default:
			out.WriteString("+" + b[j] + "\n")
			j++
		}
	}
	return out.String()
}
