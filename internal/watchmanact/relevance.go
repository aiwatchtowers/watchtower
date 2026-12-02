package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
	"watchtower/internal/watchman"
)

// Keeping the tasks current (spec 2026-12-01-watchman-autofinish §3): for an
// armed target, Watchman checks whether an open leaf is already done or
// obsolete given what landed on main — git log first, one light-tier call
// when main touched the task's files — and closes it only with commit
// evidence, as one compare-and-set transaction (the owner and the agent
// always win), never fighting a later write.

// RelevancePerPass is how many leaves one sweep or leaf-start pass checks
// (git log, and the model when the log is not empty); the rest go on the
// next pass.
const RelevancePerPass = 10

const (
	relevanceLogLines = 50   // git log lines one check reads
	relevancePlanMax  = 6000 // runes of the plan task text sent
	relevanceTextMax  = 2000 // runes of a title or an intent sent
	relevanceSiblings = 30   // done sibling titles sent
	relevancePlanSize = 1 << 20
)

// relevanceLine is the line a live session gets when Watchman closed the
// leaf it just started.
func relevanceLine(leafID int64, verdict, reason, commits string) string {
	return fmt.Sprintf("Watchman: task #%d is %s: %s (%s). It is closed; take the next one.", leafID, verdictWords(verdict), reason, commits)
}

// joinCommits is the commits as the comment, the line and the row carry them.
func joinCommits(c []string) string { return strings.Join(c, " ") }

func verdictWords(verdict string) string {
	if verdict == watchman.RelevanceDoneAlready {
		return "done already"
	}
	return "obsolete"
}

// mainPlace is a checkout with origin/<def> freshly fetched at head.
type mainPlace struct {
	dir, def, head string
}

// placeCache keeps one fetch per checkout per pass; a failed fetch is kept
// too, so the pass skips every leaf of that checkout.
type placeCache map[string]placeResult

type placeResult struct {
	p   mainPlace
	err error
}

// leafPlace fetches the default branch in leaf's checkout (its folder, else
// the workbench's home folder) and reads origin/<def>'s head.
func (t *Twin) leafPlace(ctx context.Context, cache placeCache, leaf *db.Target) (mainPlace, error) {
	dir, err := t.targetFolder(ctx, leaf.WorkbenchID.Int64, leaf)
	if err != nil {
		return mainPlace{}, err
	}
	if r, ok := cache[dir]; ok {
		return r.p, r.err
	}
	def, err := DefaultBranch(ctx, t.d.Run, dir)
	var p mainPlace
	if err == nil {
		p, err = t.fetchMain(ctx, dir, def)
	}
	cache[dir] = placeResult{p, err}
	return p, err
}

// fetchMain fetches origin/<def> in dir (unattended, TwinDeps.Fetch) and
// reads its head. A failed fetch is an error: the check is skipped.
func (t *Twin) fetchMain(ctx context.Context, dir, def string) (mainPlace, error) {
	if err := t.d.Fetch(ctx, dir, def); err != nil {
		return mainPlace{}, fmt.Errorf("fetching %s: %w", def, err)
	}
	out, err := t.d.Run(ctx, dir, "git", "rev-parse", "--verify", "refs/remotes/origin/"+def+"^{commit}")
	if err != nil {
		return mainPlace{}, fmt.Errorf("reading origin/%s: %w", def, err)
	}
	head := strings.TrimSpace(string(out))
	if head == "" {
		return mainPlace{}, fmt.Errorf("reading origin/%s: no commit", def)
	}
	return mainPlace{dir: dir, def: def, head: head}, nil
}

// judge runs the check on one leaf at p: the plan task and its paths, main's
// log since the leaf was created, and — only when that log is not empty —
// the model. A verdict that rests on no commit of the log is current. An
// error (git or the model) means no verdict: the leaf stays as it is.
func (t *Twin) judge(ctx context.Context, p mainPlace, leaf *db.Target) (watchman.RelevanceVerdict, error) {
	current := watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent}
	var planTask string
	var paths []string
	if path, n, ok := planRef(leaf.Intent); ok {
		if text, err := readPlan(p.dir, path); err != nil {
			log.Printf("watchman relevance: target %d: reading its plan: %v", leaf.ID, err)
		} else {
			planTask = planTaskBlock(text, n)
			paths = planTaskPaths(text, n)
		}
	}
	if len(paths) == 0 {
		paths = backtickedPaths(leaf.Intent)
	}
	logText, hashes, err := t.mainLog(ctx, p, leaf.CreatedAt, paths)
	if err != nil {
		return current, err
	}
	if len(hashes) == 0 {
		return current, nil // main did not touch the task: no model call
	}
	siblings, err := t.d.DB.WatchmanDoneSiblings(int64(leaf.ID), relevanceSiblings)
	if err != nil {
		return current, err
	}
	for i, s := range siblings {
		siblings[i] = watchman.Clip(watchman.Redact(s), relevanceTextMax)
	}
	v, err := t.d.Relevance(ctx, watchman.RelevanceInput{
		Title:        watchman.Clip(watchman.Redact(leaf.Text), relevanceTextMax),
		Intent:       watchman.Clip(watchman.Redact(leaf.Intent), relevanceTextMax),
		PlanTask:     watchman.Clip(watchman.Redact(planTask), relevancePlanMax),
		Log:          watchman.Redact(logText),
		DoneSiblings: siblings,
	})
	if err != nil {
		return current, fmt.Errorf("the relevance call: %w", err)
	}
	return evidenced(v, hashes), nil
}

// evidenced is v when it is done_already or obsolete with a reason and
// commits that are all in the log (each normalised to the log's hash), else
// current: Go never closes a task without a commit to point at.
func evidenced(v watchman.RelevanceVerdict, hashes []string) watchman.RelevanceVerdict {
	current := watchman.RelevanceVerdict{Verdict: watchman.RelevanceCurrent, Reason: v.Reason}
	if v.Verdict != watchman.RelevanceDoneAlready && v.Verdict != watchman.RelevanceObsolete {
		return current
	}
	reason := strings.Join(strings.Fields(v.Reason), " ")
	if reason == "" || len(v.Commits) == 0 {
		return current
	}
	var commits []string
	seen := map[string]bool{}
	for _, c := range v.Commits {
		h, ok := inLog(strings.ToLower(strings.TrimSpace(c)), hashes)
		if !ok {
			return current
		}
		if !seen[h] {
			seen[h] = true
			commits = append(commits, h)
		}
	}
	return watchman.RelevanceVerdict{Verdict: v.Verdict, Reason: watchman.Clip(reason, errorTextLimit), Commits: commits}
}

var hexRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// inLog finds the log hash c names (either one a prefix of the other, at
// least 7 hex digits).
func inLog(c string, hashes []string) (string, bool) {
	if !hexRe.MatchString(c) {
		return "", false
	}
	for _, h := range hashes {
		if strings.HasPrefix(c, h) || strings.HasPrefix(h, c) {
			return h, true
		}
	}
	return "", false
}

// mainLog is `git log` of origin/<def> since the leaf was created, over the
// task's paths (none: the whole log), at most relevanceLogLines lines, and
// the hashes it lists.
func (t *Twin) mainLog(ctx context.Context, p mainPlace, since string, paths []string) (string, []string, error) {
	args := []string{"log", "--no-color", "--format=%h %s", "-n", fmt.Sprint(relevanceLogLines)}
	if s := strings.TrimSpace(since); s != "" {
		args = append(args, "--since="+s)
	}
	args = append(args, "refs/remotes/origin/"+p.def)
	if len(paths) > 0 {
		args = append(args, "--")
		args = append(args, paths...)
	}
	out, err := t.d.Run(ctx, p.dir, "git", args...)
	if err != nil {
		return "", nil, fmt.Errorf("reading the log of origin/%s: %w", p.def, err)
	}
	var lines, hashes []string
	for _, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		h, _, _ := strings.Cut(l, " ")
		if h == "" || !hexRe.MatchString(strings.ToLower(h)) {
			continue
		}
		lines = append(lines, l)
		hashes = append(hashes, strings.ToLower(h))
	}
	return strings.Join(lines, "\n"), hashes, nil
}

// readPlan reads the plan file path inside dir (a relative path that stays
// in the checkout, at most relevancePlanSize bytes).
func readPlan(dir, path string) (string, error) {
	if filepath.IsAbs(path) {
		return "", errors.New("the plan path is absolute")
	}
	full := filepath.Join(dir, filepath.FromSlash(path))
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("the plan path leaves the checkout")
	}
	f, err := os.Open(full) // #nosec G304 -- a relative path kept inside the workbench checkout
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, relevancePlanSize))
	return string(b), err
}

// settle acts on a verdict for leaf, read at status want (and, when not 0,
// newest history row wantHist): current is stored with main's head; done
// already or obsolete closes the leaf (CloseWatchmanLeafForRelevance, one
// transaction). closed reports a close.
func (t *Twin) settle(ctx context.Context, leaf *db.Target, want string, wantHist int64, p mainPlace, v watchman.RelevanceVerdict) (closed bool, err error) {
	now := t.d.Clock()
	if v.Verdict != watchman.RelevanceDoneAlready && v.Verdict != watchman.RelevanceObsolete {
		return false, t.d.DB.PutWatchmanRelevance(db.WatchmanRelevance{TargetID: int64(leaf.ID), MainHead: p.head,
			Verdict: watchman.RelevanceCurrent, Reason: watchman.Clip(v.Reason, errorTextLimit), CheckedAt: now})
	}
	status, choice := "done", "done"
	if v.Verdict == watchman.RelevanceObsolete {
		status, choice = "dismissed", "obsolete"
	}
	commits := joinCommits(v.Commits)
	return t.d.DB.CloseWatchmanLeafForRelevance(ctx, db.WatchmanRelevanceClose{
		WorkbenchID: leaf.WorkbenchID.Int64, LeafID: int64(leaf.ID), WantStatus: want, WantHistoryID: wantHist,
		NewStatus: status, Choice: choice, Verdict: v.Verdict, MainHead: p.head, Reason: v.Reason, Commits: commits,
		Title: leaf.Text, Comment: "Watchman: " + v.Reason + " (" + commits + ")", At: now,
	})
}

// settleOverrides marks every close under root the agent or the owner moved
// since overridden and kept: Watchman never closes those leaves again.
func (t *Twin) settleOverrides(root int64) {
	over, err := t.d.DB.WatchmanRelevanceOverrides(root)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	for _, o := range over {
		t.keepOverridden(o.LeafID, o.ItemID)
	}
}

// overriddenLeaf is keepOverridden for a leaf whose journal item is looked
// up by its ref.
func (t *Twin) overriddenLeaf(leaf int64) error {
	item, err := t.d.DB.WatchmanItemByRef("target", leaf, "relevance")
	if err != nil {
		return err
	}
	var id int64
	if item != nil {
		id = item.ID
	}
	t.keepOverridden(leaf, id)
	return nil
}

// keepOverridden marks the close of leaf overridden (its item, when known)
// and the leaf the owner's to keep. The item first: a crash in between is
// found again by the next pass (owner_kept still 0).
func (t *Twin) keepOverridden(leaf, item int64) {
	if item != 0 {
		if _, err := t.d.DB.MarkWatchmanItemOverridden(item); err != nil {
			log.Printf("watchman relevance: %v", err)
			return
		}
	}
	if _, err := t.d.DB.SetWatchmanRelevanceOwnerKept(leaf); err != nil {
		log.Printf("watchman relevance: %v", err)
	}
}

// SweepRelevance checks the open leaves (todo, no open ask) of the armed
// target covering targetID — the nearest armed one of it and its ancestors —
// at most RelevancePerPass per call, each leaf only once per head of main.
// First every close moved since is marked overridden. A failed fetch skips
// the leaves of that checkout; a failed check leaves its leaf as it is.
// Nothing happens for a target no armed target covers (WATCHMAN-04) or
// without a Relevance call. It never fails its caller: a start goes on.
func (t *Twin) SweepRelevance(ctx context.Context, targetID int64) {
	if t.d.Relevance == nil || targetID == 0 || ctx.Err() != nil {
		return
	}
	root, err := t.d.DB.WatchmanArmedAncestor(targetID)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	if root == 0 {
		return
	}
	t.settleOverrides(root)
	leaves, err := t.d.DB.WatchmanOpenLeaves(root)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	cache := placeCache{}
	checked := 0
	for i := range leaves {
		if checked >= RelevancePerPass || ctx.Err() != nil {
			return
		}
		leaf := &leaves[i]
		rel, err := t.d.DB.WatchmanRelevanceFor(int64(leaf.ID))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		if rel != nil && rel.OwnerKept {
			continue
		}
		hist, err := t.d.DB.LatestTargetStatusHistoryID(int64(leaf.ID))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		p, err := t.leafPlace(ctx, cache, leaf)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
			continue
		}
		if rel != nil && rel.MainHead == p.head {
			continue
		}
		checked++
		v, err := t.judge(ctx, p, leaf)
		if err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
			continue
		}
		if _, err := t.settle(ctx, leaf, "todo", hist, p, v); err != nil {
			log.Printf("watchman relevance: target %d: %v", leaf.ID, err)
		}
	}
}

// CheckLeafStarts checks each leaf of an armed target that moved to
// in_progress since the workbench's cursor (a workbench without one starts
// at its first arming, so a leaf started while the daemon was down is still
// checked), at most RelevancePerPass per call. A done already or obsolete
// leaf is closed only if it is still in progress on the same history row
// (the agent's later move wins), and the sessions on the target get
// relevanceLine. A failed fetch keeps the cursor (tried next pass); a failed
// check moves it on (the leaf stays as it is).
func (t *Twin) CheckLeafStarts(ctx context.Context) {
	if t.d.Relevance == nil || ctx.Err() != nil {
		return
	}
	wbs, err := t.d.DB.WatchmanArmedTargetWorkbenches()
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	cache := placeCache{}
	checked := 0
	for _, wb := range wbs {
		cursor, err := t.d.DB.WatchmanLeafStartCursor(wb.WorkbenchID)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		// Nothing before the workbench's earliest standing arming is a start
		// under an armed target: a workbench with no cursor starts there.
		base, err := t.d.DB.WatchmanHistoryIDBefore(wb.ArmedAt)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		cursor = max(cursor, base)
		starts, err := t.d.DB.WatchmanLeafStarts(cursor)
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			continue
		}
		for _, s := range starts {
			if s.WorkbenchID != wb.WorkbenchID {
				continue
			}
			if checked >= RelevancePerPass || ctx.Err() != nil {
				return
			}
			done, used := t.checkStart(ctx, cache, s)
			if used {
				checked++
			}
			if !done {
				break // tried again next pass, from this start
			}
			if err := t.d.DB.SetWatchmanLeafStartCursor(wb.WorkbenchID, s.HistoryID); err != nil {
				log.Printf("watchman relevance: %v", err)
				break
			}
		}
	}
}

// checkStart checks one leaf start. done is false when the start must be
// tried again (a read or the fetch failed); used when it ran a check.
func (t *Twin) checkStart(ctx context.Context, cache placeCache, s db.LeafStart) (done, used bool) {
	leaf, err := t.d.DB.GetTargetByID(int(s.LeafID))
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		return false, false
	}
	hist, err := t.d.DB.LatestTargetStatusHistoryID(s.LeafID)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return false, false
	}
	if leaf.Status != "in_progress" || hist != s.HistoryID {
		return true, false // moved on since: nothing to check
	}
	rel, err := t.d.DB.WatchmanRelevanceFor(s.LeafID)
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return false, false
	}
	if rel != nil && rel.ClosedStatus != "" && !rel.OwnerKept {
		// The agent started a leaf Watchman closed: its move wins.
		if err := t.overriddenLeaf(s.LeafID); err != nil {
			log.Printf("watchman relevance: %v", err)
			return false, false
		}
		return true, false
	}
	if rel != nil && rel.OwnerKept {
		return true, false
	}
	p, err := t.leafPlace(ctx, cache, leaf)
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		return false, false
	}
	if rel != nil && rel.MainHead == p.head {
		return true, false // already checked against this head of main
	}
	v, err := t.judge(ctx, p, leaf)
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		return true, true
	}
	closed, err := t.settle(ctx, leaf, "in_progress", s.HistoryID, p, v)
	if err != nil {
		log.Printf("watchman relevance: target %d: %v", s.LeafID, err)
		return true, true
	}
	if closed {
		t.tellSessions(ctx, leaf, s.ArmedTargetID, relevanceLine(s.LeafID, v.Verdict, v.Reason, joinCommits(v.Commits)))
	}
	return true, true
}

// tellSessions types line into the armed sessions bound to leaf or one of
// its ancestors up to the armed target (the live one takes it; a session
// that is gone gets nothing).
func (t *Twin) tellSessions(ctx context.Context, leaf *db.Target, armed int64, line string) {
	if t.d.Answerer == nil {
		return
	}
	on := map[int64]bool{}
	tg := leaf
	for depth := 0; tg != nil && depth < maxUmbrellaDepth; depth++ {
		on[int64(tg.ID)] = true
		if int64(tg.ID) == armed || !tg.ParentID.Valid {
			break
		}
		next, err := t.d.DB.GetTargetByID(int(tg.ParentID.Int64))
		if err != nil {
			log.Printf("watchman relevance: %v", err)
			break
		}
		tg = next
	}
	sessions, err := t.d.DB.WatchmanArmedSessions()
	if err != nil {
		log.Printf("watchman relevance: %v", err)
		return
	}
	for _, s := range sessions {
		if on[s.TargetID] {
			t.d.Answerer.DeliverLine(ctx, s.SessionID, line)
		}
	}
}

// LiveRelevance is TwinDeps.Relevance on the light tier
// (prompts.WatchmanRelevance, source watchman.relevance): the leaf as one
// JSON object fenced as data, the reply a JSON object.
func LiveRelevance(gen digest.Generator, store *prompts.Store) func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
	return func(ctx context.Context, in watchman.RelevanceInput) (watchman.RelevanceVerdict, error) {
		siblings := in.DoneSiblings
		if siblings == nil {
			siblings = []string{}
		}
		body, err := json.Marshal(struct {
			Title        string   `json:"title"`
			Intent       string   `json:"intent"`
			PlanTask     string   `json:"plan_task"`
			Log          string   `json:"log"`
			DoneSiblings []string `json:"done_siblings"`
		}{in.Title, in.Intent, in.PlanTask, in.Log, siblings})
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: encoding the task: %w", err)
		}
		// json.Marshal escapes '<' and '>', so no field can close the fence.
		user := "=== DATA ===\n<data>\n" + string(body) + "\n</data>\n"
		tmpl, _, err := prompts.Resolve(store, prompts.WatchmanRelevance, "")
		if err != nil {
			log.Printf("watchman relevance: prompt: %v (built-in template used)", err)
		}
		raw, _, _, err := gen.Generate(digest.WithSource(ctx, prompts.WatchmanRelevance), tmpl, user, "")
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: generating: %w", err)
		}
		obj, err := prompts.ExtractJSONObject(raw)
		if err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: the reply: %w", err)
		}
		var reply struct {
			Verdict string   `json:"verdict"`
			Reason  string   `json:"reason"`
			Commits []string `json:"commits"`
		}
		if err := json.Unmarshal([]byte(obj), &reply); err != nil {
			return watchman.RelevanceVerdict{}, fmt.Errorf("watchman relevance: parsing the reply: %w", err)
		}
		return watchman.RelevanceVerdict{Verdict: reply.Verdict, Reason: reply.Reason, Commits: reply.Commits}, nil
	}
}
