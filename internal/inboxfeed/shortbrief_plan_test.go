package inboxfeed

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// recorded is one query a recording connection ran, with its arguments.
type recorded struct {
	query string
	args  []any
}

// recorder opens path through drv and keeps every query it runs, so a test
// can ask SQLite how it runs them.
type recorder struct {
	drv     driver.Driver
	path    string
	queries []recorded
}

func (r *recorder) Driver() driver.Driver { return r.drv }

func (r *recorder) Connect(context.Context) (driver.Conn, error) {
	c, err := r.drv.Open(r.path)
	if err != nil {
		return nil, err
	}
	return &recordingConn{Conn: c, rec: r}, nil
}

type recordingConn struct {
	driver.Conn
	rec *recorder
}

func (c *recordingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *recordingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q := recorded{query: query}
	for _, a := range args {
		q.args = append(q.args, a.Value)
	}
	c.rec.queries = append(c.rec.queries, q)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

// smallTables may be read whole: a handful of rows, and no index would help
// (p is projects). tracker_issues is the view: its two tables' own steps are
// checked by themselves.
var smallTables = []string{"slack_accounts", "google_accounts", "email_accounts", "jira_accounts", "linear_accounts",
	"p", "jira_user_map", "tracker_issues"}

var planScan = regexp.MustCompile(`^SCAN (\S+)`)

// TestShortBrief_ReadsNoHistory runs every query of the short brief and asks
// SQLite for its plan: none may walk a table that grows with history
// (messages, threads, events, asks, tickets), and one over the messages must
// come by id or through the open ones' index. Closed messages are never
// deleted, so a scan of them slows every feed a little more each day.
func TestShortBrief_ReadsNoHistory(t *testing.T) {
	seeds, _ := loadShortCases(t)
	var seed []string
	for _, name := range []string{"slack", "calendar", "jira", "linear"} {
		seed = append(seed, seeds[name]...)
	}
	seed = append(seed,
		`INSERT INTO briefings (id, user_id, date, attention, your_day, created_at) VALUES (1, '1:U1', '2026-12-08',
			'[{"text":"A","source_type":"inbox","source_id":"1"},{"text":"B","source_type":"jira","source_id":"DEMO-1"},
			  {"text":"C","source_type":"target","source_id":"1"},{"text":"D","source_type":"track","source_id":"1"},
			  {"text":"E","source_type":"project","source_id":"1"}]', '[{"text":"F","target_id":2}]', '2026-12-08T06:00:00Z')`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, target_id) VALUES (1, 'DEMO-1', '1.0', 'DEMO-1', 'jira_assigned', 2)`,
		`INSERT INTO targets (id, text, period_start, period_end, due_date, source_type, source_id) VALUES
			(1, 'T1', '2026-12-01', '2026-12-31', '2026-12-08', 'inbox', '1'), (2, 'T2', '2026-12-01', '2026-12-31', '', 'manual', '')`,
		`INSERT INTO tracks (id, text, ball_on, linked_target_id) VALUES (1, 'Thread', '1:U1', 2)`,
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme-api', '/work/1')`,
		`INSERT INTO owner_asks (id, project_id, kind, title) VALUES (1, 1, 'question', 'Q')`,
		`INSERT INTO calendar_events (id, calendar_id, title, start_time, end_time, organizer_email, attendees)
			VALUES ('e1', 'c1', 'Planning', '2026-12-08T10:00:00Z', '2026-12-08T11:00:00Z', 'owner@example.com', '[{"email":"a@example.com"}]')`,
		`INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, assignee_account_id, due_date, created_at, updated_at, synced_at)
			VALUES (1, 'DEMO-1', 'DEMO', 'One', 'Open', 'todo', 'j-owner', '2026-12-08', '', '', '')`,
	)
	d, path := seededAt(t, seed)
	rec := &recorder{drv: d.Driver(), path: path}
	raw := sql.OpenDB(rec)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })

	ctx := context.Background()
	tx, err := raw.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	s, err := read(ctx, tx, now, now, nil, briefRead{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec.queries = nil
	if err := s.readShortBriefs(ctx, tx, s.legacy.storedBriefs()); err != nil {
		t.Fatal(err)
	}
	if _, err := foldedThreads(ctx, tx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	queries := slices.Clone(rec.queries)
	if len(queries) < 12 {
		t.Fatalf("only %d queries recorded: the seed does not reach every read", len(queries))
	}
	for _, q := range queries {
		var plan []string
		err := eachRow(ctx, tx, "EXPLAIN QUERY PLAN "+q.query, q.args, func(rows *sql.Rows) error {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		onMessages := strings.Contains(q.query, "FROM inbox_items")
		for _, step := range plan {
			m := planScan.FindStringSubmatch(step)
			if m != nil && !slices.Contains(smallTables, m[1]) && step != "SCAN CONSTANT ROW" && !strings.Contains(step, "VIRTUAL TABLE") {
				t.Errorf("%s\nin %s", step, q.query)
			}
			if onMessages && (strings.HasPrefix(step, "SEARCH inbox_items ") || strings.HasPrefix(step, "SEARCH i ")) &&
				!strings.Contains(step, "PRIMARY KEY") && !strings.Contains(step, "status=?") {
				t.Errorf("reads closed messages: %s\nin %s", step, q.query)
			}
		}
	}
}
