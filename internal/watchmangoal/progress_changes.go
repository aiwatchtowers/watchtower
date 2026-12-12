package watchmangoal

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/db"
)

// A task's Serves and Changes (spec §7 task detail) come from what is stored
// already; nothing new is written for them.
//
// Serves: the goal's criteria whose evidence names the task. Only the judge
// writes a criterion's evidence (CAS on the goal's revision, WATCHMAN-07):
// a target ref names the task, a review ref one of its review rounds, a
// commit ref the head of one of them. The current verdict's evidence and the
// judge's past events both count, so a criterion met long ago still serves
// the task that met it.
//
// Changes: the task's PR or branch as the PR cache (workbench_pr_states,
// written by the session report's refresh) last saw it, and the commits its
// review rounds were taken at. File and test counts are not stored anywhere.

// TaskChanges is what a task changed, as far as it is stored.
type TaskChanges struct {
	PR        int64  `json:"pr,omitempty"`       // 0 = no PR known
	PRState   string `json:"pr_state,omitempty"` // merged | open | closed | none | unknown; "" = never checked
	Branch    string `json:"branch,omitempty"`
	Additions *int64 `json:"additions,omitempty"`
	Deletions *int64 `json:"deletions,omitempty"`
	// Commits are the heads of the task's review rounds, newest first.
	Commits []string `json:"commits,omitempty"`
}

// maxCommits caps a task's Commits.
const maxCommits = 5

// minCommitRef is the shortest commit ref the judge's evidence matches by
// prefix.
const minCommitRef = 7

// taskRef is a task's PR and branch, and the folder whose repository they are
// of (0 = the home folder).
type taskRef struct {
	pr, branch string
	folder     int64
}

// prKey is the PR cache key of targets.pr (db.PRCacheRef, the session
// report's own): "" when it holds no number.
func prKey(raw string) (string, int64) {
	if k, n := db.PRCacheRef(raw); n.Valid {
		return k, n.Int64
	}
	return "", 0
}

// key is the PR cache key the task's changes are read under, "" for none.
func (r taskRef) key() (string, int64) {
	if k, n := prKey(r.pr); k != "" {
		return k, n
	}
	if b := strings.TrimSpace(r.branch); b != "" {
		return db.BranchCacheRef(b), 0
	}
	return "", 0
}

// changes reads the tasks' PR states and review rounds, and from the rounds
// and the goal's evidence what each task serves. Three queries, however many
// tasks there are.
func (s snapshot) changes(ctx context.Context, p *Progress) error {
	at := make(map[int64]int, len(p.Items))
	keys := []string{}
	for i, it := range p.Items {
		at[it.TargetID] = i
		if k, n := s.refs[it.TargetID].key(); k != "" {
			keys = append(keys, k)
			p.Items[i].Changes.PR = n
		}
		p.Items[i].Changes.Branch = strings.TrimSpace(s.refs[it.TargetID].branch)
	}
	if err := s.prStates(ctx, p, at, keys); err != nil {
		return err
	}
	rounds, err := s.rounds(ctx, p, at)
	if err != nil {
		return err
	}
	return s.serves(ctx, p, at, rounds)
}

func (s snapshot) prStates(ctx context.Context, p *Progress, at map[int64]int, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	refs, _ := json.Marshal(keys)
	rows, err := s.tx.QueryContext(ctx, `SELECT workbench_folder_id, ref, state, COALESCE(pr_number, 0), additions, deletions
		FROM workbench_pr_states WHERE project_id = ? AND ref IN (SELECT value FROM json_each(?)) ORDER BY checked_at, rowid`,
		s.workbench, string(refs))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type state struct {
		state         string
		pr            int64
		adds, deletes sql.NullInt64
	}
	// By folder and ref: a task reads only its own folder's rows, never
	// another folder's PR of the same number or branch of the same name.
	inFolder := map[string]state{}
	for rows.Next() {
		var folder int64
		var ref string
		var st state
		if err := rows.Scan(&folder, &ref, &st.state, &st.pr, &st.adds, &st.deletes); err != nil {
			return err
		}
		inFolder[strconv.FormatInt(folder, 10)+" "+ref] = st
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// A task with no folder is of the home folder, as the session report's
	// writer keys it (sessionreport.folderOf).
	home, err := db.HomeFolderIDOn(ctx, s.tx, s.workbench)
	if err != nil {
		return err
	}
	for id, i := range at {
		r := s.refs[id]
		k, _ := r.key()
		folder := r.folder
		if folder == 0 {
			folder = home
		}
		st, ok := inFolder[strconv.FormatInt(folder, 10)+" "+k]
		if !ok {
			continue
		}
		c := &p.Items[i].Changes
		c.PRState = st.state
		if st.pr > 0 {
			c.PR = st.pr
		}
		if st.adds.Valid {
			c.Additions = &st.adds.Int64
		}
		if st.deletes.Valid {
			c.Deletions = &st.deletes.Int64
		}
	}
	return nil
}

// taskRound is a review round of a task's session.
type taskRound struct {
	id, target int64
	head       string
}

// rounds reads the review rounds of the subtree's sessions, newest first, and
// gives each task the heads they were taken at.
func (s snapshot) rounds(ctx context.Context, p *Progress, at map[int64]int) ([]taskRound, error) {
	rows, err := s.tx.QueryContext(ctx, subtree+`SELECT r.id, s.target_id, r.head_sha FROM review_rounds r
		JOIN terminal_sessions s ON s.id = r.session_id
		WHERE r.project_id = ?2 AND s.target_id IN (SELECT id FROM sub) AND s.`+db.NotDeletingSQL+` ORDER BY r.id DESC`, s.root, s.workbench)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []taskRound{}
	for rows.Next() {
		var r taskRound
		if err := rows.Scan(&r.id, &r.target, &r.head); err != nil {
			return nil, err
		}
		out = append(out, r)
		i, ok := at[r.target]
		if !ok || r.head == "" {
			continue
		}
		if c := &p.Items[i].Changes; len(c.Commits) < maxCommits && !slices.Contains(c.Commits, r.head) {
			c.Commits = append(c.Commits, r.head)
		}
	}
	return out, rows.Err()
}

// serves gives each task the goal's criteria whose evidence names it, in the
// goal's order.
func (s snapshot) serves(ctx context.Context, p *Progress, at map[int64]int, rounds []taskRound) error {
	rows, err := s.tx.QueryContext(ctx, `SELECT c.id, c.pos, c.evidence FROM watchman_criteria c WHERE c.target_id = ?1
		UNION ALL SELECT c.id, c.pos, e.evidence FROM watchman_criterion_events e JOIN watchman_criteria c ON c.id = e.criterion_id
		WHERE e.target_id = ?1 AND e.by = 'judge'`, s.root)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	byRound := make(map[string]int64, len(rounds))
	for _, r := range rounds {
		byRound[strconv.FormatInt(r.id, 10)] = r.target
	}
	commitOf := func(ref string) int64 {
		if len(ref) < minCommitRef {
			return 0
		}
		for _, r := range rounds {
			if r.head != "" && strings.HasPrefix(r.head, ref) {
				return r.target
			}
		}
		return 0
	}
	pos := map[int64]int{}
	for rows.Next() {
		var criterion int64
		var evidence string
		var place int
		if err := rows.Scan(&criterion, &place, &evidence); err != nil {
			return err
		}
		pos[criterion] = place
		var es []Evidence
		if json.Unmarshal([]byte(evidence), &es) != nil {
			continue // not the judge's JSON
		}
		for _, e := range es {
			var task int64
			ref := strings.TrimSpace(e.Ref)
			switch e.Kind {
			case "target":
				task, _ = strconv.ParseInt(strings.TrimPrefix(ref, "#"), 10, 64)
			case "review":
				task = byRound[strings.TrimPrefix(ref, "#")]
			case "commit":
				task = commitOf(strings.ToLower(ref))
			}
			if i, ok := at[task]; ok && !slices.Contains(p.Items[i].Serves, criterion) {
				p.Items[i].Serves = append(p.Items[i].Serves, criterion)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range p.Items {
		slices.SortFunc(p.Items[i].Serves, func(a, b int64) int { return pos[a] - pos[b] })
	}
	return nil
}
