package db

import (
	"database/sql"
	"embed"
	"errors"
	"io/fs"
	"strings"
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
// prefilter form when ftsPrefilter is set, the full-scan fallback form
// otherwise.
func ChannelStatsSQLForBench(ftsPrefilter bool) string {
	return channelStatsSQL(ftsPrefilter)
}

// ChannelStatsArgsForBench binds ChannelStatsSQLForBench(ftsPrefilter) as
// GetChannelStats does.
func ChannelStatsArgsForBench(currentUserID string, ftsPrefilter bool) []any {
	return channelStatsArgs(currentUserID, ftsPrefilter)
}

// The Desktop's ChannelStatsQueries.fetchAll SQL, kept once in testdata and
// compared byte for byte with the app's strings by the Swift test
// testFetchAllSQLMatchesSharedFiles: channel_stats_desktop.sql is the
// search-index prefilter form (sqlPrefilter), channel_stats_desktop_fallback.sql
// the form it falls back to while the search index is pending (sqlFallback).
//
//go:embed testdata/channel_stats_desktop*.sql
var desktopChannelStatsFS embed.FS

// DesktopChannelStatsSQLForBench is the Desktop's channel-stats query, the
// prefilter form (channel_stats_desktop.sql) or the fallback form
// (channel_stats_desktop_fallback.sql), as the app runs it (the file's final
// newline dropped). "" = that file does not exist.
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

// DesktopChannelStatsArgsForBench binds DesktopChannelStatsSQLForBench(ftsPrefilter)
// in the Desktop's argument order (ChannelStatsQueries.fetchAll), which is
// GetChannelStats's: the owner id twice, the MATCH term (prefilter form
// only), its account prefix ("1:", "" for a bare id) and the two mention
// patterns of its raw form.
func DesktopChannelStatsArgsForBench(currentUserID string, ftsPrefilter bool) []any {
	return channelStatsArgs(currentUserID, ftsPrefilter)
}

// MentionPrefilterOKForBench is GetChannelStats's readiness check: whether
// the mention count may read messages_fts (rawID one token, the search index
// not pending). The Desktop also requires messages_fts to exist.
func MentionPrefilterOKForBench(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, rawID string) (bool, error) {
	return mentionPrefilterOK(q, rawID)
}
