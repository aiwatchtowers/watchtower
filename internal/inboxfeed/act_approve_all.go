package inboxfeed

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// Approve all (spec 2026-12-20-personal-target-hierarchy, "Inbox: cards and
// Approve all"): one owner gesture approves and applies the listed open
// proposals of one external agent — one `watchtower mcp --targets`
// connection, its Card.ApprovalGroup — oldest proposed first. Each row goes
// through a single approve's own steps: its decision (pinned to the digest
// its card drew, AGENT-07) in a short write of its own, then Apply outside
// any transaction. A row that is refused or fails stops nothing; ids of more
// than one group, or of no group, are refused before anything is written.

// reasonNotOneAgent refuses an approve_all whose rows are not all one
// agent's proposals.
const reasonNotOneAgent = "these changes are not all from one agent — look again."

// approveAll is the approve_all verb on card a<target>, one of the items.
func (a actor) approveAll(ctx context.Context, reg *tools.Registry, target int64, hub bool) (api.ActResult, error) {
	items, rows, err := a.approveAllRows(target)
	if err != nil {
		return api.ActResult{}, err
	}
	// Every lease fence is asked before the first decision, as a single
	// approve asks its own before any write.
	regs := make([]*tools.Registry, len(rows))
	for i, row := range rows {
		lease, err := a.insertFence(reg, row.ID)
		if err != nil {
			return api.ActResult{}, err
		}
		regs[i] = reg
		if lease != nil {
			if err := lease(); err != nil {
				return api.ActResult{}, err
			}
			regs[i] = reg.Fenced(lease)
		}
	}
	results := make([]api.ApproveAllResult, len(rows))
	var toRun []int
	for i, row := range rows {
		results[i] = api.ApproveAllResult{ID: row.ID}
		_, res, run, err := a.decideApprove(ctx, regs[i], row.ID, items[row.ID], nil, false)
		switch {
		case err != nil:
			results[i].Status, results[i].Error = statusFailed, a.rowError(row.ID, err)
		case run:
			results[i].Status = statusApplying
			toRun = append(toRun, i)
		default:
			results[i].Status, results[i].Error = res.Status, res.Error
		}
	}
	return approveAllResult(a.applyAll(ctx, regs, results, toRun, hub)), nil
}

// approveAllRows reads and checks the request's items: at least one, no id
// twice, each with its digest, the act's target among them, every row there
// and every one of the same agent's group (tools.TargetsGroupRow: the
// targets surface and its three tools, never another row under the
// context). Answers each id's digest and the rows oldest proposed first
// (created_at, then id).
func (a actor) approveAllRows(target int64) (map[int64]string, []*db.AgentAction, error) {
	items := a.req.Params.Items
	if len(items) == 0 {
		return nil, nil, a.refuse(api.CodeUnsupported, reasonUnsupported)
	}
	digests := make(map[int64]string, len(items))
	for _, it := range items {
		if _, twice := digests[it.ID]; twice {
			return nil, nil, a.refuse(api.CodeUnsupported, reasonUnsupported)
		}
		digests[it.ID] = it.ArgsSHA256
	}
	if _, ok := digests[target]; !ok {
		return nil, nil, a.refuse(api.CodeUnsupported, reasonUnsupported)
	}
	for _, sha := range digests {
		if sha == "" {
			// Each approval binds the args the owner saw (AGENT-07).
			return nil, nil, a.refuse(api.CodeChanged, reasonChanged)
		}
	}
	rows := make([]*db.AgentAction, 0, len(items))
	for _, it := range items {
		row, err := a.row(it.ID)
		if err != nil {
			return nil, nil, err
		}
		rows = append(rows, row)
	}
	key := ""
	for _, row := range rows {
		if !tools.TargetsGroupRow(row.Surface, row.Tool, row.ContextType, row.ContextID) {
			return nil, nil, a.refuse(api.CodeUnsupported, reasonUnsupported)
		}
		if key == "" {
			key = row.ContextID
		}
		if row.ContextID != key {
			return nil, nil, a.refuse(api.CodeChanged, reasonNotOneAgent)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].CreatedAt != rows[j].CreatedAt {
			return rows[i].CreatedAt < rows[j].CreatedAt
		}
		return rows[i].ID < rows[j].ID
	})
	return digests, rows, nil
}

// rowError is a decision's refusal or fault as that row's error, in the
// row's own words, not the whole call's: a refusal's sentence without its
// "Couldn't approve them all: " lead (args_changed is its own sentence), a
// fault only its reason (FaultSentence's; the error itself goes to the log).
func (a actor) rowError(id int64, err error) string {
	var r *tower.RefusalError
	if !errors.As(err, &r) {
		log.Printf("inbox.act: approve all: deciding action %d: %v", id, err)
		r = &tower.RefusalError{Sentence: FaultSentence("inbox.act", faultOf(a.req, err))}
	}
	return upperFirst(strings.TrimPrefix(r.Sentence, "Couldn't "+phrase(a.req)+": "))
}

// upperFirst capitalises a reason that now starts its own sentence.
func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// applyAll applies the decided rows toRun (indexes into results) one after
// another in their order, never two at once and never inside a
// transaction. Over the hub one Background run applies them and the call
// answers them applying; over the socket the call waits for the whole pass
// up to ApproveWaitCap once, then answers the rows not done yet applying
// while the pass goes on (each outcome on its row for the next feed). Such an
// answer's counts are of the rows done by the cap and stay as they are: the
// Mac's header keeps "N applied, M failed" from it while the rest finish
// (accepted for v1; the cards themselves show each row's state).
func (a actor) applyAll(ctx context.Context, regs []*tools.Registry, results []api.ApproveAllResult,
	toRun []int, hub bool) []api.ApproveAllResult {
	if len(toRun) == 0 {
		return results
	}
	runCtx := context.WithoutCancel(ctx)
	var mu sync.Mutex
	shared := append([]api.ApproveAllResult(nil), results...)
	pass := func() {
		for _, i := range toRun {
			res := a.applyRow(runCtx, regs[i], results[i].ID, hub)
			logOutcome(results[i].ID, res, " (approve all)")
			mu.Lock()
			shared[i].Status, shared[i].Error = res.Status, res.Error
			mu.Unlock()
		}
	}
	if hub {
		a.deps.Background(pass)
		return results
	}
	done := make(chan struct{})
	run := func() {
		defer close(done)
		pass()
	}
	if a.deps.Background != nil {
		// Tracked, so the daemon's stop waits for a pass still running.
		a.deps.Background(run)
	} else {
		go run()
	}
	timer := time.NewTimer(ApproveWaitCap)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]api.ApproveAllResult(nil), shared...)
}

// approveAllResult counts the outcomes: applied and failed; a row still
// applying counts in neither.
func approveAllResult(results []api.ApproveAllResult) api.ActResult {
	out := api.ActResult{Results: results}
	for _, r := range results {
		switch r.Status {
		case statusApplied:
			out.Applied++
		case statusFailed:
			out.Failed++
		}
	}
	return out
}
