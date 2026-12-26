package watchmanblock

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/textutil"
)

// maxCommand is how much of a command a line to the agent repeats, in runes.
const maxCommand = 300

// Stop is one stopped command the owner has still to answer, for his answer.
type Stop struct {
	// Question is what he is asked, on one line, without its last mark; the
	// command follows a question that needs it.
	Question string
	Session  int64
	Live     bool // its session is not finished: it can use a pass
	// Task is the held task the stop belongs to, 0 = none; its block asks
	// about this stop, or about a newer one.
	Task int64
	// Key is Block.Key of what he is asked, as LoadStops gives it.
	Key string
}

// ReadStop reads the stop itemID as Load does; nil when the owner has nothing
// to answer there.
func ReadStop(ctx context.Context, tx *sql.Tx, itemID int64, now time.Time) (*Stop, error) {
	picked, err := readStops(ctx, tx, []int64{itemID}, now)
	if err != nil {
		return nil, fmt.Errorf("reading the stop %d: %w", itemID, err)
	}
	p := picked[itemID]
	if p == nil {
		return nil, nil
	}
	out := &Stop{Question: p.stop.question(), Session: p.stop.session, Live: p.stop.live}
	if t := p.owner; t != nil && t.block(now).Row == RowStop {
		out.Task = t.id
	}
	out.Key = p.shown(itemID, now).Key
	return out, nil
}

// StopBlock is the block of the stop Item.
type StopBlock struct {
	Item  int64 `json:"item"`
	Block Block `json:"block"`
}

// LoadStops says for each of items that is a stop the owner has still to
// answer what he is asked, in the order given, each once; the others are left
// out. A stop that the block of a held task asks about has that task's block,
// as Load gives it; any other one is told from the item alone.
func LoadStops(ctx context.Context, tx *sql.Tx, items []int64, now time.Time) ([]StopBlock, error) {
	picked, err := readStops(ctx, tx, items, now)
	if err != nil {
		return nil, fmt.Errorf("reading the stopped commands: %w", err)
	}
	out := []StopBlock{}
	for _, id := range items {
		p := picked[id]
		if p == nil {
			continue
		}
		delete(picked, id)
		out = append(out, StopBlock{Item: id, Block: p.shown(id, now)})
	}
	return out, nil
}

// shown is the block the owner sees for the stop id.
func (p *pickedStop) shown(id int64, now time.Time) Block {
	if p.owner != nil {
		if of := p.owner.fullBlock(now); of.Row == RowStop && of.ItemID == id {
			return of
		}
	}
	b := p.stop.block(now)
	b.Key = blockKey(b, nil, p.stop)
	return b
}

// readStops reads those of items the owner has still to answer; the others are
// nil. Every held task of their workbenches is read: a stop may be theirs.
func readStops(ctx context.Context, tx *sql.Tx, items []int64, now time.Time) (map[int64]*pickedStop, error) {
	r := reader{tx: tx, now: now, held: map[int64]*task{}, picked: map[int64]*pickedStop{}}
	for _, id := range items {
		r.picked[id] = nil
	}
	list := func(what, query string, args ...any) (found []int64, err error) {
		err = r.each(ctx, what, query, func(rows *sql.Rows) error {
			var id int64
			err := rows.Scan(&id)
			found = append(found, id)
			return err
		}, args...)
		return found, err
	}
	var err error
	if r.benches, err = list("workbenches", `SELECT DISTINCT workbench_id FROM watchman_items WHERE id IN (SELECT value FROM json_each(?))`, ids(items)); err != nil || len(r.benches) == 0 {
		return nil, err
	}
	held, err := list("held targets", `SELECT id FROM targets WHERE project_id IN (SELECT value FROM json_each(?)) AND `+db.TargetHeldSQL(""), ids(r.benches))
	if err != nil {
		return nil, err
	}
	if err := r.run(ctx, held); err != nil {
		return nil, err
	}
	return r.picked, nil
}

func (s *stop) question() string {
	q := s.asked.read()
	lines := slices.Clone(q.lines)
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, "?.")
	}
	out := strings.Join(lines, "; ")
	if q.show {
		out += ": " + textutil.Truncate(oneLine(s.shown), maxCommand, "…")
	}
	return out
}
