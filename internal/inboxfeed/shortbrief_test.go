package inboxfeed

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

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
