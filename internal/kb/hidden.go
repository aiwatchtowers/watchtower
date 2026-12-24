package kb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// rawOrigins says whose raw text a name stands for: an index source
// (SourceNames) or a source an idea quotes (idea_mentions.source). The value is
// the source the owner can keep on this Mac, anyOrigin or notRaw.
// TestRawOrigin_EverySourceIsClassified holds it to both lists.
var rawOrigins = map[string]string{
	"slack":      config.LocalOnlySlack,
	"gmail":      config.LocalOnlyEmail,
	"imap":       config.LocalOnlyEmail,
	"transcript": config.LocalOnlyMeetings,
	"meeting":    config.LocalOnlyMeetings,
	"chat":       anyOrigin, // a chat's words may come from anywhere

	// Written by Watchtower's AI or by the owner, or read from a source that
	// cannot be kept. An idea is judged by its quotes, a chat artifact by the
	// answer that made it (HiddenSources).
	"idea": notRaw, "digest": notRaw, "stream_digest": notRaw, "recap": notRaw,
	"chat_artifact": notRaw, "owner": notRaw, WorkbenchDocSource: notRaw, GuideSource: notRaw,
	"calendar": notRaw, "jira": notRaw, "linear": notRaw, "confluence": notRaw,
}

const (
	anyOrigin = ""
	notRaw    = "-"
)

// RawOrigin is the source that can be kept on this Mac whose raw text name
// stands for (rawOrigins); raw is false when it stands for none. local is ""
// for text of unknown origin, a name not classified included: hidden while
// anything is.
func RawOrigin(name string) (local string, raw bool) {
	local = rawOrigins[name] // a missing name reads as anyOrigin
	if local == notRaw {
		return "", false
	}
	return local, true
}

// HiddenIn returns those of the hidden sources that a search over filter can
// have left documents out of; an empty filter searches every source.
func HiddenIn(filter, hidden []string) []string {
	if len(filter) == 0 {
		return hidden
	}
	var out []string
	for _, h := range hidden {
		if slices.ContainsFunc(filter, func(name string) bool {
			local, raw := RawOrigin(name)
			return name == "idea" || name == "chat_artifact" || raw && (local == h || local == anyOrigin)
		}) {
			out = append(out, h)
		}
	}
	return out
}

// HiddenSources is the SQL condition (over kb_documents aliased alias) that
// leaves out every document holding raw text of sources, with its arguments:
// the sources' own documents, an idea with a quote from one of them or from a
// chat, and an artifact the local model wrote (notLocalArtifact). A name that
// is not classified is left out too. It is empty when nothing is hidden. alias
// is a constant at every call site, never input.
//
// For an idea it reads the live quotes, while the indexed text can be older:
// an idea that is merged or gone is left out here, and a reader of indexed text
// also asks ideaTextIsCurrent.
func HiddenSources(alias string, sources []string) (string, []any) {
	if len(sources) == 0 {
		return "", nil
	}
	var open []any
	for _, name := range slices.Sorted(maps.Keys(rawOrigins)) {
		if local, raw := RawOrigin(name); !raw || local != anyOrigin && !slices.Contains(sources, local) {
			open = append(open, name)
		}
	}
	in := ` IN (?` + strings.Repeat(`, ?`, len(open)-1) + `)`
	return `(` + alias + `.source` + in + ` AND (` + alias + `.source <> 'idea' OR EXISTS (SELECT 1 FROM ideas hi
			WHERE hi.id = CAST(substr(` + alias + `.id, length('idea:') + 1) AS INTEGER) AND hi.status <> 'merged'
			AND NOT EXISTS (SELECT 1 FROM idea_mentions hm
				WHERE hm.idea_id = hi.id AND trim(hm.quote) <> '' AND NOT hm.source` + in + `)))
			AND (` + alias + `.source <> 'chat_artifact' OR ` + notLocalArtifact(alias) + `))`,
		slices.Concat(open, open)
}

// ideaTextIsCurrent reports whether the indexed text of idea document ref is
// what its live rows render now. Only then do the live quotes say what the text
// holds: a merge, a delete or an edited quote leaves the old text in the index
// until the next run, or for good while knowledge search is off.
func ideaTextIsCurrent(ctx context.Context, q Queryer, ref string) (bool, error) {
	doc, err := ideaSource{}.Build(ctx, q, ref)
	if err != nil {
		return false, err
	}
	if doc == nil || isBlank(doc) {
		return false, nil
	}
	var indexed string
	if err := q.QueryRowContext(ctx, `SELECT content_hash FROM kb_documents WHERE id = ?`, ref).Scan(&indexed); err != nil {
		return false, fmt.Errorf("kb: reading hash of %s: %w", ref, err)
	}
	return prepareDoc(doc).hash == indexed, nil
}

// readIndex runs fn over d. While something is hidden it does so in one read
// transaction: an index run between reading a text and judging it would
// otherwise have the new text vouch for the old one.
func readIndex(ctx context.Context, d *db.DB, hidden []string, fn func(q Queryer) error) error {
	if len(hidden) == 0 {
		return fn(d)
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("kb: begin read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// OnlyHiddenSources reports whether a sources filter names nothing but
// sources whose every document is hidden, so a search over it can only come
// back empty.
func OnlyHiddenSources(filter, hidden []string) bool {
	for _, s := range filter {
		if local, raw := RawOrigin(s); !raw || !slices.Contains(hidden, local) {
			return false
		}
	}
	return len(filter) > 0
}

// HiddenError is GetDocument's answer for a document that exists but holds
// raw text of a hidden source. It names no title. Sources are the config
// names of the sources it may hold: its own, or every hidden one for an idea or
// a chat artifact.
type HiddenError struct{ Sources []string }

func (e *HiddenError) Error() string {
	return "kb: document kept on this Mac (" + strings.Join(e.Sources, ", ") + ")"
}

// missingDocument tells a hidden document from an unknown one, for a ref the
// filtered read did not find.
func missingDocument(ctx context.Context, q Queryer, ref string, opts DocOptions) error {
	notFound := fmt.Errorf("%w: %s", ErrNotFound, ref)
	if len(opts.Hidden) == 0 {
		return notFound
	}
	var source string
	err := q.QueryRowContext(ctx, `SELECT d.source FROM kb_documents d WHERE d.id = ? AND `+workbenchDocVisible,
		ref, strconv.FormatInt(opts.WorkbenchID, 10)).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound
	}
	if err != nil {
		return fmt.Errorf("kb: reading %s: %w", ref, err)
	}
	if local, raw := RawOrigin(source); raw && slices.Contains(opts.Hidden, local) {
		return &HiddenError{Sources: []string{local}}
	}
	return &HiddenError{Sources: opts.Hidden}
}
