package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/tower/api"
)

// shortCase is one case of testdata/short_brief_cases.json, which the
// interface package reads too (ShortBriefTextTests): a database, a moment,
// and what the day's card carries and shows. Swift checks shown.
type shortCase struct {
	Name string `json:"name"`
	Now  string `json:"now"`
	TZ   string `json:"tz"`
	// Seeds name the file's shared seeds; SQL is the case's own.
	Seeds            []string `json:"seeds"`
	SQL              []string `json:"sql"`
	DisabledFeatures []string `json:"disabled_features"`
	// Day is a past day the client has open; "" = today's card.
	Day string `json:"day"`
	// Error: the feed fails.
	Error bool            `json:"error"`
	Short *api.ShortBrief `json:"short"`
	Shown struct {
		Row string `json:"row"`
	} `json:"shown"`
}

func loadShortCases(t *testing.T) (seeds map[string][]string, cases []shortCase) {
	t.Helper()
	b, err := os.ReadFile("testdata/short_brief_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Seeds map[string][]string `json:"seeds"`
		Cases []shortCase         `json:"cases"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	return file.Seeds, file.Cases
}

// TestShortBrief_SharedCases builds the whole feed of every shared case on a
// real database and compares the day's short brief and its list row.
func TestShortBrief_SharedCases(t *testing.T) {
	seeds, cases := loadShortCases(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var sql []string
			for _, name := range c.Seeds {
				if len(seeds[name]) == 0 {
					t.Fatalf("no seed %q", name)
				}
				sql = append(sql, seeds[name]...)
			}
			now, err := time.Parse(time.RFC3339, c.Now)
			if err != nil {
				t.Fatal(err)
			}
			loc, err := time.LoadLocation(c.TZ)
			if err != nil {
				t.Fatal(err)
			}
			d := seeded(t, append(sql, c.SQL...))
			feed, err := Build(context.Background(), d, Options{Now: now, TZ: c.TZ, Day: c.Day, DisabledFeatures: c.DisabledFeatures})
			if c.Error {
				if err == nil {
					t.Fatal("the feed is built although a table cannot be read")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			date := c.Day
			if date == "" {
				date = now.In(loc).Format(time.DateOnly)
			}
			l := cardByID(t, feed, BriefCardID(date)).Legacy
			if got, want := canonical(t, l.Short), canonical(t, c.Short); got != want {
				t.Errorf("short\n%s\nwant\n%s", got, want)
			}
			if l.DayTitle != c.Shown.Row {
				t.Errorf("list row %q, want %q", l.DayTitle, c.Shown.Row)
			}
			if l.Short != nil && len(l.Short.Lines) > shortBriefLines {
				t.Errorf("%d lines", len(l.Short.Lines))
			}
			for _, h := range l.History {
				if strings.Contains(h.Title, "for today") || strings.Contains(h.Title, "Nothing") {
					t.Errorf("the history row of %s says %q", h.Date, h.Title)
				}
			}
		})
	}
}

// TestFoldedThreads keeps the read that C84's reversal turns on
// (foldedThreadMayBeLine) working while nothing else runs it.
func TestFoldedThreads(t *testing.T) {
	d := seeded(t, []string{
		`INSERT INTO inbox_items (id, channel_id, message_ts, thread_ts, sender_user_id, trigger_type, rule_action, status) VALUES
			(1, '1:C1', '10.0', '', '1:U2', 'mention', 'fold', 'pending'), (2, '1:C1', '20.0', '19.0', '1:U2', 'thread_reply', 'fold', 'pending'),
			(3, '1:C1', '30.0', '', '1:U2', 'mention', '', 'pending'), (4, '1:C1', '40.0', '', '1:U2', 'mention', 'fold', 'resolved')`,
		`INSERT INTO tracks (id, text, channel_ids, source_refs) VALUES
			(1, 'The folded message', '["1:C1"]', '[{"ts":"9.0"},{"ts":"10.0"}]'),
			(2, 'Its thread', '["1:C1"]', '[{"ts":"19.0"}]'),
			(3, 'A message no rule folds', '["1:C1"]', '[{"ts":"30.0"}]'),
			(4, 'The same ts in another channel', '["1:C2"]', '[{"ts":"10.0"}]'),
			(5, 'Does not read', 'x', '[1'),
			(6, 'A folded message that is closed', '["1:C1"]', '[{"ts":"40.0"}]'),
			(7, 'Folded, not asked for', '["1:C1"]', '[{"ts":"10.0"}]')`,
	})
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	got, err := foldedThreads(context.Background(), tx, []int64{1, 2, 3, 4, 5, 6})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[1] || !got[2] {
		t.Errorf("folded threads %v, want 1 and 2", got)
	}
}

// TestClipShortBrief: every text is cut to the limit; a link is kept whole or
// dropped with its button, since half of one opens nothing.
func TestClipShortBrief(t *testing.T) {
	long := strings.Repeat("я", 100)
	in := &api.ShortBrief{Waiting: 2, Lines: []api.BriefLine{
		{Title: long, Reason: long, Detail: long, Action: api.BriefOpen, Link: "https://acme.example.com/" + strings.Repeat("x", 100)},
		{Title: "Short", Action: api.BriefOpen, Link: "https://acme.example.com/1"},
	}}
	out := ClipShortBrief(in, 50)
	first := out.Lines[0]
	for _, text := range []string{first.Title, first.Reason, first.Detail} {
		if len(text) > 50 || !strings.HasSuffix(text, "…") || !utf8.ValidString(text) {
			t.Errorf("clipped to %q", text)
		}
	}
	if first.Link != "" || first.Action != "" {
		t.Errorf("a cut link stays: %q, %q", first.Link, first.Action)
	}
	if out.Lines[1] != in.Lines[1] || out.Waiting != 2 {
		t.Errorf("changed %+v", out)
	}
	if in.Lines[0].Title != long {
		t.Error("the input was changed")
	}
	if ClipShortBrief(nil, 50) != nil {
		t.Error("nil is not nil")
	}
}
