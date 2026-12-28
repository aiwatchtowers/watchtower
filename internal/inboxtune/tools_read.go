package inboxtune

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tools"
)

// The presses window: 14 days by default, at most 90.
const (
	defaultPressDays = 14
	maxPressDays     = 90
)

// overviewLimit caps the cards inbox_overview lists (waiting ones first,
// inboxfeed.Limit); the rest is counted in more.
const overviewLimit = 200

// titleClipBytes is the most of a card title inbox_overview returns: a title
// is written by a recipe, and 200 long ones must not flood the chat.
const titleClipBytes = 512

// stampLayout is how the automation tables write their times (RFC 3339 UTC,
// whole seconds), so a window bound compares as text.
const stampLayout = "2006-01-02T15:04:05Z"

// ReadTools are the inbox Tune chat's two reads. Neither writes anything.
func ReadTools(deps Deps) []*tools.Tool {
	return []*tools.Tool{
		readTool[struct{}]("inbox_overview",
			"Read the owner's Inbox as it is now: every folder (id, kind, title, hidden) and up to 200 cards (waiting "+
				"first), each with its id, folder_id, title, kind, group (waiting, today or earlier), unread and the "+
				"automation behind it (automation_id, automation); no card body, titles cut at 512 bytes. "+
				"open_folder_id is the folder the "+
				"owner had open when this chat started; more counts the cards left out.",
			true, tools.RawFilter,
			func(ctx context.Context, d *db.DB, call tools.Call, _ struct{}) (any, error) {
				return overview(ctx, d, call, deps)
			}),
		readTool[pressesArgs]("inbox_presses",
			"Count, per automation, what happened to its Inbox cards in the last days (default 14, at most 90), each "+
				"by its own time: written (cards written in the window), opened, done and dismissed (the owner's presses "+
				"made in the window, on cards of any age) and never_opened (cards written in the window and not read), "+
				"noisiest first, with totals. An automation with nothing in the window is not listed. The counts reflect "+
				"each card's current state, not a full event history: a rewrite that changes a living card's content "+
				"clears its read, done and dismissed marks.",
			false, tools.RawUndecided, // counts and names, no card text
			func(ctx context.Context, d *db.DB, _ tools.Call, a pressesArgs) (any, error) {
				return presses(ctx, d, deps, a.Days)
			}),
	}
}

type pressesArgs struct {
	Days int `json:"days,omitempty" jsonschema:"the window in days; default 14, at most 90"`
}

// readTool builds one read tool over typed arguments. companyData marks a
// read that returns synced source text (card titles), READ-01.
func readTool[A any](name, desc string, companyData bool, raw tools.RawMark, run func(context.Context, *db.DB, tools.Call, A) (any, error)) *tools.Tool {
	schema, err := jsonschema.For[A](nil)
	if err != nil {
		panic(name + " schema: " + err.Error())
	}
	t := &tools.Tool{
		Name:        name,
		Description: desc,
		InputSchema: schema,
		Access:      tools.AccessRead,
		CompanyData: companyData,
		RawText:     raw,
		Surfaces:    []string{tools.SurfaceInboxTuning},
		Execute: func(ctx context.Context, d *db.DB, call tools.Call) (any, error) {
			var a A
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &tools.ValidationError{Msg: "invalid arguments: " + err.Error()}
			}
			return run(ctx, d, call, a)
		},
	}
	if raw == tools.RawFilter {
		t.RawSources = tools.AllLocalSources()
	}
	return t
}

type overviewFolder struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Hidden bool   `json:"hidden"`
}

type overviewCard struct {
	ID           string `json:"id"`
	FolderID     int64  `json:"folder_id"`
	Title        string `json:"title"`
	Kind         string `json:"kind"`
	Group        string `json:"group"`
	Unread       bool   `json:"unread"`
	AutomationID int64  `json:"automation_id,omitempty"`
	Automation   string `json:"automation,omitempty"`
}

type overviewResult struct {
	OpenFolderID *int64           `json:"open_folder_id,omitempty"`
	Folders      []overviewFolder `json:"folders"`
	Cards        []overviewCard   `json:"cards"`
	More         int              `json:"more"`
}

// overview is the feed the Inbox draws (inboxfeed.Build, one read-only
// transaction), reduced to titles and kinds.
func overview(ctx context.Context, d *db.DB, call tools.Call, deps Deps) (any, error) {
	if deps.Now == nil {
		return nil, fmt.Errorf("inbox_overview: the clock is not wired")
	}
	var disabled []string
	if deps.DisabledFeatures != nil {
		disabled = deps.DisabledFeatures()
	}
	feed, err := inboxfeed.Build(ctx, d, inboxfeed.Options{Limit: overviewLimit, Clip: true,
		DisabledFeatures: disabled, Now: deps.Now()})
	if err != nil {
		return nil, fmt.Errorf("reading the Inbox: %w", err)
	}
	res := overviewResult{Folders: make([]overviewFolder, 0, len(feed.Folders)), Cards: make([]overviewCard, 0, len(feed.Cards))}
	for _, f := range feed.Folders {
		res.Folders = append(res.Folders, overviewFolder{ID: f.ID, Kind: string(f.Kind), Title: f.Title, Hidden: f.Hidden})
		if b := call.Binding; b.ContextType == ContextType && strconv.FormatInt(f.ID, 10) == b.ContextID {
			id := f.ID
			res.OpenFolderID = &id
		}
	}
	for _, c := range feed.Cards {
		title, _ := inboxfeed.Clip(c.Title, titleClipBytes)
		call.HideRaw(&title, "") // a card may quote any source
		oc := overviewCard{ID: c.ID, FolderID: c.FolderID, Title: title, Kind: string(c.CardKind),
			Group: string(c.Group), Unread: c.Unread}
		if c.Automation != nil {
			oc.AutomationID, oc.Automation = c.Automation.ID, c.Automation.Name
		}
		res.Cards = append(res.Cards, oc)
	}
	for _, m := range feed.More {
		res.More += m.Count
	}
	return res, nil
}

type pressCounts struct {
	Written     int `json:"written"`
	Opened      int `json:"opened"`
	Done        int `json:"done"`
	Dismissed   int `json:"dismissed"`
	NeverOpened int `json:"never_opened"`
}

func (p *pressCounts) add(o pressCounts) {
	p.Written += o.Written
	p.Opened += o.Opened
	p.Done += o.Done
	p.Dismissed += o.Dismissed
	p.NeverOpened += o.NeverOpened
}

type pressRow struct {
	AutomationID int64  `json:"automation_id"`
	Name         string `json:"name"`
	Slug         string `json:"slug"`
	BuiltinID    string `json:"builtin_id"`
	Enabled      bool   `json:"enabled"`
	Removed      bool   `json:"removed"`
	pressCounts
}

type pressesResult struct {
	Days        int         `json:"days"`
	Since       string      `json:"since"`
	Automations []pressRow  `json:"automations"`
	Totals      pressCounts `json:"totals"`
}

// pressesSQL counts each event of an automation's Inbox cards by its own
// time against the window's start (every ? is since): a card written (its
// last write, written_at, else created_at), opened (read_at), done (done_at)
// or dismissed (dismissed_at) at or after it — a press in the window on an
// older card counts, an older press on a card rewritten in the window does
// not — and never_opened among the cards written in the window. A deleted
// automation's outputs are gone with it (ON DELETE CASCADE); a removed one
// (removed_at) is still listed.
const pressesSQL = `SELECT a.id, a.name, a.slug, COALESCE(a.builtin_id, ''), a.enabled, a.removed_at IS NOT NULL,
	SUM(COALESCE(o.written_at, o.created_at) >= ?),
	SUM(COALESCE(o.read_at >= ?, 0)),
	SUM(COALESCE(o.done_at >= ?, 0)),
	SUM(COALESCE(o.dismissed_at >= ?, 0)),
	SUM(COALESCE(o.written_at, o.created_at) >= ? AND o.read_at IS NULL)
FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
WHERE o.kind = 'inbox' AND (COALESCE(o.written_at, o.created_at) >= ? OR o.read_at >= ? OR o.done_at >= ?
	OR o.dismissed_at >= ?)
GROUP BY a.id
ORDER BY 7 DESC, a.id`

// pressesSQLArgs is how many times pressesSQL names the window's start.
const pressesSQLArgs = 9

// presses reads the window's counts in one statement, outside any write
// transaction.
func presses(ctx context.Context, d *db.DB, deps Deps, days int) (any, error) {
	if days < 0 {
		return nil, &tools.ValidationError{Msg: "days must not be negative"}
	}
	if deps.Now == nil {
		return nil, fmt.Errorf("inbox_presses: the clock is not wired")
	}
	if days == 0 {
		days = defaultPressDays
	}
	days = min(days, maxPressDays)
	since := deps.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(stampLayout)
	args := make([]any, pressesSQLArgs)
	for i := range args {
		args[i] = since
	}
	rows, err := d.QueryContext(ctx, pressesSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the Inbox presses: %w", err)
	}
	defer rows.Close()
	res := pressesResult{Days: days, Since: since, Automations: []pressRow{}}
	for rows.Next() {
		var r pressRow
		if err := rows.Scan(&r.AutomationID, &r.Name, &r.Slug, &r.BuiltinID, &r.Enabled, &r.Removed,
			&r.Written, &r.Opened, &r.Done, &r.Dismissed, &r.NeverOpened); err != nil {
			return nil, fmt.Errorf("reading the Inbox presses: %w", err)
		}
		res.Totals.add(r.pressCounts)
		res.Automations = append(res.Automations, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the Inbox presses: %w", err)
	}
	return res, nil
}
