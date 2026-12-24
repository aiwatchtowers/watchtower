package kb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// rawDocSources are the index sources whose documents hold the raw text of a
// source the owner can keep on this Mac (config ai.local_only.sources). An
// idea is not here: whether it holds raw text depends on its quotes.
var rawDocSources = map[string][]string{
	config.LocalOnlySlack:    {"slack"},
	config.LocalOnlyEmail:    {"gmail", "imap"},
	config.LocalOnlyMeetings: {"transcript"},
}

// rawMentionSources are the idea_mentions.source values quoting each source.
var rawMentionSources = map[string][]string{
	config.LocalOnlySlack:    {"slack"},
	config.LocalOnlyEmail:    {"gmail", "imap"},
	config.LocalOnlyMeetings: {"meeting"},
}

// HiddenSources is the SQL condition (over kb_documents aliased alias) that
// leaves out every document holding raw text of sources, with its arguments:
// the sources' own documents, and an idea with a quote from one of them or
// from a chat, whose text may come from anywhere. It is empty when nothing is
// hidden. alias is a constant at every call site, never input.
func HiddenSources(alias string, sources []string) (string, []any) {
	docs, mentions := hiddenNames(sources)
	if len(docs) == 0 {
		return "", nil
	}
	mentions = append(mentions, "chat")
	args := make([]any, 0, len(docs)+len(mentions))
	for _, s := range slices.Concat(docs, mentions) {
		args = append(args, s)
	}
	return `(` + alias + `.source NOT IN (?` + strings.Repeat(`, ?`, len(docs)-1) + `) AND NOT (` +
		alias + `.source = 'idea' AND EXISTS (SELECT 1 FROM idea_mentions hm
			WHERE hm.idea_id = CAST(substr(` + alias + `.id, length('idea:') + 1) AS INTEGER)
			AND trim(hm.quote) <> '' AND hm.source IN (?` + strings.Repeat(`, ?`, len(mentions)-1) + `))))`, args
}

func hiddenNames(sources []string) (docs, mentions []string) {
	for _, s := range sources {
		docs = append(docs, rawDocSources[s]...)
		mentions = append(mentions, rawMentionSources[s]...)
	}
	return docs, mentions
}

// OnlyHiddenSources reports whether a sources filter names nothing but
// sources whose every document is hidden, so a search over it can only come
// back empty.
func OnlyHiddenSources(filter, hidden []string) bool {
	docs, _ := hiddenNames(hidden)
	for _, s := range filter {
		if !slices.Contains(docs, s) {
			return false
		}
	}
	return len(filter) > 0
}

// HiddenError is GetDocument's answer for a document that exists but holds
// raw text of a hidden source. It names no title. Sources are the config
// names of the sources it may hold: its own, or every hidden one for an idea.
type HiddenError struct{ Sources []string }

func (e *HiddenError) Error() string {
	return "kb: document kept on this Mac (" + strings.Join(e.Sources, ", ") + ")"
}

// missingDocument tells a hidden document from an unknown one, for a ref the
// filtered read did not find.
func missingDocument(ctx context.Context, d *db.DB, ref string, opts DocOptions) error {
	notFound := fmt.Errorf("%w: %s", ErrNotFound, ref)
	if len(opts.Hidden) == 0 {
		return notFound
	}
	var source string
	err := d.QueryRowContext(ctx, `SELECT d.source FROM kb_documents d WHERE d.id = ? AND `+workbenchDocVisible,
		ref, strconv.FormatInt(opts.WorkbenchID, 10)).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound
	}
	if err != nil {
		return fmt.Errorf("kb: reading %s: %w", ref, err)
	}
	for _, s := range opts.Hidden {
		if slices.Contains(rawDocSources[s], source) {
			return &HiddenError{Sources: []string{s}}
		}
	}
	return &HiddenError{Sources: opts.Hidden}
}
