package db

import (
	"embed"
	"errors"
	"io/fs"
	"strings"

	watchtowerslack "watchtower/internal/slack"
)

// The production scan shapes, exported for the encrypted-database cache
// bench (internal/db/cmd/cachebench). TEST-ONLY: nothing in production
// reads these; they are the constants and builders production runs, never
// copies, so the bench measures what runs.

// PendingMentionsStoredSQLForBench is FindPendingMentions's query.
const PendingMentionsStoredSQLForBench = pendingMentionsStoredSQL

// PendingMentionsArgsForBench binds PendingMentionsStoredSQLForBench as
// FindPendingMentions does.
func PendingMentionsArgsForBench(accountID int64, currentUserID string, sinceTS float64) []any {
	return pendingMentionsArgs(accountID, currentUserID, sinceTS)
}

// ChannelStatsSQLForBench is GetChannelStats's query: the search-index
// prefilter form when ftsPrefilter is set, the full-scan form otherwise. ""
// = that form does not exist yet (the bench reports the row as not built).
func ChannelStatsSQLForBench(ftsPrefilter bool) string {
	if ftsPrefilter {
		return ""
	}
	return channelStatsSQL
}

// ChannelStatsArgsForBench binds ChannelStatsSQLForBench(ftsPrefilter) as
// GetChannelStats does.
func ChannelStatsArgsForBench(currentUserID string, ftsPrefilter bool) []any {
	if ftsPrefilter {
		return nil
	}
	return channelStatsArgs(currentUserID)
}

// The Desktop's ChannelStatsQueries.fetchAll SQL, kept once in testdata:
// channel_stats_desktop.sql is the query the app runs (its search-index
// prefilter form once that exists), channel_stats_desktop_fallback.sql the
// form it falls back to while the search index is pending.
//
//go:embed testdata/channel_stats_desktop*.sql
var desktopChannelStatsFS embed.FS

// DesktopChannelStatsSQLForBench is the Desktop's channel-stats query, the
// prefilter form (channel_stats_desktop.sql) or the fallback form
// (channel_stats_desktop_fallback.sql), as the app runs it (the file's final
// newline dropped). "" = that file does not exist yet.
func DesktopChannelStatsSQLForBench(ftsPrefilter bool) string {
	name := "testdata/channel_stats_desktop_fallback.sql"
	if ftsPrefilter {
		name = "testdata/channel_stats_desktop.sql"
	}
	b, err := desktopChannelStatsFS.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		panic(err) // an embedded file is read from memory: only a missing one fails
	}
	return strings.TrimSuffix(string(b), "\n")
}

// DesktopChannelStatsArgsForBench binds DesktopChannelStatsSQLForBench in
// the Desktop's argument order (ChannelStatsQueries.fetchAll): the owner id,
// its account prefix ("1:", "" for a bare id) and the two mention patterns of
// its raw form, twice.
func DesktopChannelStatsArgsForBench(currentUserID string) []any {
	strict, pipe := watchtowerslack.MentionPatterns(currentUserID)
	prefix := accountPrefixOf(currentUserID)
	return []any{currentUserID, prefix, strict, pipe, currentUserID, prefix, strict, pipe}
}
