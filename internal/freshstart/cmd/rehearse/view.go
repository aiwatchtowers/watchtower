package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tower/api"
)

// ownerViewFile is for the owner only: it holds the owner's own words.
const ownerViewFile = "owner-view.txt"

// ownerView adds the short brief and the Older lists, as inbox.feed has them
// now, to the owner's file. It adds and never replaces: the clearing deletes
// the briefs and makes the Older lists, so both can be seen only by one call
// before it and one after.
func (r *rehearsal) ownerView(ctx context.Context) error {
	var feed api.Feed
	if err := r.readMigrated(ctx, func(d *db.DB) (err error) {
		feed, err = inboxfeed.Build(ctx, d, inboxfeed.Options{Now: time.Now()})
		return at("building the feed", err)
	}); err != nil {
		return err
	}
	text, briefs, older := viewText(feed)
	if err := appendPrivate(filepath.Join(r.folder, ownerViewFile), text); err != nil {
		return at("writing the owner's file", err)
	}
	r.printf("written to %s: %d lines (short briefs: %d, older rows: %d)", ownerViewFile, strings.Count(text, "\n"), briefs, older)
	return nil
}

func appendPrivate(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.WriteString(text)
	}
	return errors.Join(err, f.Close())
}

func viewText(feed api.Feed) (text string, briefs, older int) {
	var b strings.Builder
	line := func(format string, args ...any) {
		// One line each, whatever the text holds.
		b.WriteString(strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ") + "\n")
	}
	state := "unknown"
	if feed.Setup != nil {
		state = feed.Setup.FreshStart
	}
	line("===== The Inbox at %s, the clearing: %s", feed.BuiltAt, state)
	line("--- The short brief")
	for _, c := range feed.Cards {
		if c.Legacy == nil || c.Legacy.Short == nil {
			continue
		}
		briefs++
		line("%s: %s", c.Title, c.Legacy.DayTitle)
		for _, l := range c.Legacy.Short.Lines {
			line("* %s | %s | %s", l.Title, l.Reason, strings.Join([]string{string(l.Action), l.Start, l.Due}, " "))
		}
		if s := c.Legacy.Short.Sentence; s != "" {
			line("no lines: %s, waiting: %d", s, c.Legacy.Short.Waiting)
		}
	}
	if briefs == 0 {
		line("there is none")
	}
	line("--- Older")
	for _, c := range feed.Cards {
		if c.Legacy == nil {
			continue
		}
		for _, it := range c.Legacy.Items {
			if it.Older {
				older++
				line("* %s | %s | %s | %s", c.Title, it.Title, it.Subtitle, it.Stamp)
			}
		}
	}
	if older == 0 {
		line("there is none")
	}
	return b.String(), briefs, older
}
