// Package agentbus is the agent bus of one workbench (spec 2026-12-13): the
// channels its sessions broadcast on, and the hint that tells a session what
// it has not read. Every row is keyed by the workbench; nothing crosses to
// another one. A post is the words of another agent, never the owner's.
package agentbus

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionmsg/msgtext"
	"watchtower/internal/workbenchfolders"
)

// CodeUnknownChannel refuses a channel name that is not bench, a target of
// the workbench or a well-formed group.
const CodeUnknownChannel = "unknown_channel"

const (
	// BenchChannel is the channel of the whole workbench.
	BenchChannel = "bench"
	targetPrefix = "target:"
	groupPrefix  = "group:"

	// RetentionDays is how long a post is kept.
	RetentionDays = 30
	// DefaultLimit and MaxLimit bound the posts one Read returns.
	DefaultLimit = 30
	MaxLimit     = 100
	// HintMaxRunes caps HintLine.
	HintMaxRunes = 200

	timeLayout = "2006-01-02T15:04:05Z"
)

var groupName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// Channel is a parsed channel: Name is the canonical form stored on posts.
type Channel struct {
	Name string
}

// IsGroup reports whether c is a group channel.
func (c Channel) IsGroup() bool { return strings.HasPrefix(c.Name, groupPrefix) }

// TargetID is the target of a target:<id> channel, 0 for any other.
func (c Channel) TargetID() int64 {
	num, ok := strings.CutPrefix(c.Name, targetPrefix)
	if !ok {
		return 0
	}
	id, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// ChannelPost is one channel post as Read returns it (the brief's `Post` type
// is renamed: the function Post takes that name).
type ChannelPost struct {
	ID            int64  `json:"id"`
	Channel       string `json:"channel"`
	FromSessionID int64  `json:"from_session_id"` // 0 = the sender's row is gone, or FromWatchman
	FromTitle     string `json:"from_title"`
	FromWatchman  bool   `json:"from_watchman,omitempty"` // a goal's Watchman wrote it: no session, WrapPost names it
	CreatedAt     string `json:"created_at"`
	Text          string `json:"text"`
}

// GroupCount is a group of the workbench with its number of posts.
type GroupCount struct {
	Channel string `json:"channel"`
	Posts   int    `json:"posts"`
}

// ReadResult is what Read returns: the posts oldest first, the workbench's
// groups (only for a read without a channel) and whether unread posts remain.
type ReadResult struct {
	Posts  []ChannelPost `json:"posts"`
	Groups []GroupCount  `json:"groups,omitempty"`
	More   bool          `json:"more"`
	// StartedFrom is set only by a goal's read: every returned post has an id
	// after it, so a re-read since it gives them all again. With nothing
	// returned it is the newest post already read (0 = none).
	StartedFrom *int64 `json:"started_from,omitempty"`
}

func unknownChannel(format string, args ...any) error {
	return &workbenchfolders.Refusal{Code: CodeUnknownChannel, Detail: fmt.Sprintf(format, args...)}
}

// ParseChannel is name as a channel of workbench workbenchID: bench,
// target:<id> of a target on this workbench's board, or group:<name> (1–40 of
// a-z0-9-, case-folded). Anything else is an unknown_channel refusal.
func ParseChannel(ctx context.Context, q db.Querier, workbenchID int64, name string) (Channel, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == BenchChannel:
		return Channel{Name: BenchChannel}, nil
	case strings.HasPrefix(name, targetPrefix):
		id, err := strconv.ParseInt(strings.TrimPrefix(name, targetPrefix), 10, 64)
		if err != nil || id <= 0 {
			return Channel{}, unknownChannel("%q is not a channel: target:<id> needs a target id.", name)
		}
		var one int
		err = q.QueryRowContext(ctx, `SELECT 1 FROM targets WHERE id = ? AND project_id = ?`, id, workbenchID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return Channel{}, unknownChannel("target %d is not in this workbench.", id)
		}
		if err != nil {
			return Channel{}, fmt.Errorf("checking channel target %d: %w", id, err)
		}
		return Channel{Name: targetPrefix + strconv.FormatInt(id, 10)}, nil
	case strings.HasPrefix(name, groupPrefix):
		g := strings.ToLower(strings.TrimPrefix(name, groupPrefix))
		if !groupName.MatchString(g) {
			return Channel{}, unknownChannel("%q is not a group name: 1-40 characters of a-z, 0-9 and -.", name)
		}
		return Channel{Name: groupPrefix + g}, nil
	}
	return Channel{}, unknownChannel("%q is not a channel: use bench, target:<id> or group:<name>.", name)
}

// Post stores text from session fromSession on channel ch of the workbench
// and returns the post's id. The text is cleaned as a message is (control
// characters stripped, at most 4000 runes, forged prefixes quoted); empty and
// too_long are refusals. Posting to a group joins it: the poster gets a
// cursor there at 0, so the group's whole history (retention) is unread to
// it, its own posts aside. The post and the cursor are one transaction. The
// post's created_at is the database clock, read inside the INSERT under the
// write lock, so timestamp order follows id order (the cursorless floor of a
// new session relies on it).
func Post(ctx context.Context, d *db.DB, workbenchID, fromSession int64, ch Channel, text string) (int64, error) {
	body, err := msgtext.Clean(text)
	if err != nil {
		return 0, err //nolint:wrapcheck // a refusal the caller shows as is
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("starting the channel post: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var from any
	if fromSession > 0 {
		from = fromSession
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO channel_posts (workbench_id, channel, from_session_id, text, created_at)
		VALUES (?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))`, workbenchID, ch.Name, from, body)
	if err != nil {
		return 0, fmt.Errorf("storing the channel post: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("reading the channel post id: %w", err)
	}
	if ch.IsGroup() && fromSession > 0 {
		// Joined by posting, at 0; a cursor already there is kept (DO NOTHING).
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cursors (session_id, channel, last_id) VALUES (?, ?, 0)
			ON CONFLICT(session_id, channel) DO NOTHING`, fromSession, ch.Name); err != nil {
			return 0, fmt.Errorf("joining the group: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("storing the channel post: %w", err)
	}
	return id, nil
}

// unreadSQL is the posts of one channel after a cursor that session $4 did
// not write (?4 = 0 skips none): ?1 = workbench, ?2 = channel, ?3 = after id.
const unreadSQL = `FROM channel_posts p LEFT JOIN terminal_sessions s ON s.id = p.from_session_id AND s.` + db.NotDeletingSQL + `
	WHERE p.workbench_id = ?1 AND p.channel = ?2 AND p.id > ?3 AND (?4 = 0 OR COALESCE(p.from_session_id, 0) != ?4)`

// afterReadSnapshot is a test seam: it runs between Read's snapshot and the
// cursor write (where a merge's rewind can commit).
var afterReadSnapshot func()

// Read returns posts of the workbench oldest first. With ch it is that
// channel; without, the unread posts of the session's home channels plus the
// list of the workbench's groups. Without since the reader's cursor of each
// channel it got posts from moves to the last post returned and its own posts
// are skipped; with since (even 0) it is a re-read of every post after that
// id and no cursor moves. A cursor never moves back, and it is written only
// if it was not lowered since the read started (a merge's rewind wins over a
// read that began before it); of two concurrent reads the further cursor
// wins. A session with no cursor on the bench channel is unread only posts
// newer than the session itself; a group it has no cursor on is unread from
// its start. sessionID 0 (the CLI outside a session) moves no cursor either.
// Reading a group joins it. limit is 1..MaxLimit (DefaultLimit when 0); More
// says posts remain.
func Read(ctx context.Context, d *db.DB, workbenchID, sessionID int64, ch *Channel, since *int64, limit int) (ReadResult, error) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	var chans []Channel
	if ch != nil {
		chans = []Channel{*ch}
	} else {
		var err error
		if chans, err = HomeChannels(ctx, d, workbenchID, sessionID); err != nil {
			return ReadResult{}, err
		}
	}
	out := ReadResult{Posts: []ChannelPost{}}
	starts, afters := map[string]int64{}, map[string]int64{}
	for _, c := range chans {
		var after, own int64
		switch {
		case since != nil:
			after = *since
		case sessionID > 0:
			pt, err := readPoint(ctx, d, workbenchID, sessionID, c.Name)
			if err != nil {
				return ReadResult{}, err
			}
			after, own, starts[c.Name], afters[c.Name] = pt.after, sessionID, pt.stored, pt.after
		}
		posts, err := channelPosts(ctx, d, workbenchID, c.Name, after, own, limit+1)
		if err != nil {
			return ReadResult{}, err
		}
		out.Posts = append(out.Posts, posts...)
	}
	slices.SortFunc(out.Posts, func(a, b ChannelPost) int { return cmp.Compare(a.ID, b.ID) })
	if len(out.Posts) > limit {
		out.Posts, out.More = out.Posts[:limit], true
	}
	if ch == nil {
		groups, err := ListGroups(ctx, d, workbenchID)
		if err != nil {
			return ReadResult{}, err
		}
		out.Groups = groups
	}
	if sessionID > 0 && since == nil {
		if afterReadSnapshot != nil {
			afterReadSnapshot()
		}
		if err := moveCursors(ctx, d, workbenchID, sessionID, chans, out.Posts, readFrom{stored: starts, after: afters}); err != nil {
			return ReadResult{}, err
		}
	}
	return out, nil
}

// point is where a session reads a channel from: after is the id its unread
// posts follow, stored the cursor row's last_id (0 = no row).
type point struct{ after, stored int64 }

// readPoint is the session's read point on a channel. With a cursor it is the
// cursor. Without one a group reads from its start, and the bench channel
// from the session's own creation: only posts made before it (an earlier second) are left read.
func readPoint(ctx context.Context, q db.Querier, workbenchID, sessionID int64, channel string) (point, error) {
	var last int64
	err := q.QueryRowContext(ctx, `SELECT last_id FROM channel_cursors WHERE session_id = ? AND channel = ?`,
		sessionID, channel).Scan(&last)
	if err == nil {
		return point{after: last, stored: last}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return point{}, fmt.Errorf("reading the cursor of %s: %w", channel, err)
	}
	if channel != BenchChannel {
		return point{}, nil
	}
	var floor int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(p.id), 0) FROM channel_posts p
		WHERE p.workbench_id = ? AND p.channel = ? AND p.created_at <
			(SELECT created_at FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL+`)`,
		workbenchID, BenchChannel, sessionID).Scan(&floor); err != nil {
		return point{}, fmt.Errorf("reading the start of the bench channel: %w", err)
	}
	return point{after: floor}, nil
}

func channelPosts(ctx context.Context, q db.Querier, workbenchID int64, channel string, after, skipSession int64, n int) ([]ChannelPost, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+postColumns+` `+unreadSQL+` ORDER BY p.id LIMIT ?5`,
		workbenchID, channel, after, skipSession, n)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", channel, err)
	}
	out, err := scanPosts(rows)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", channel, err)
	}
	return out, nil
}

// postColumns are a ChannelPost's columns in scanPosts' order: p is the post,
// s its sender's live session.
const postColumns = `p.id, p.channel, COALESCE(p.from_session_id, 0), COALESCE(s.title, ''), p.created_at, p.text, p.from_watchman`

// scanPosts reads rows of postColumns and closes them.
func scanPosts(rows *sql.Rows) ([]ChannelPost, error) {
	defer rows.Close()
	out := []ChannelPost{}
	for rows.Next() {
		var p ChannelPost
		if err := rows.Scan(&p.ID, &p.Channel, &p.FromSessionID, &p.FromTitle, &p.CreatedAt, &p.Text, &p.FromWatchman); err != nil {
			return nil, err //nolint:wrapcheck // the caller names the read
		}
		out = append(out, p)
	}
	return out, rows.Err() //nolint:wrapcheck // the caller names the read
}

// readFrom is where a read began, per channel: stored is the cursor row's
// value (absent = 0, no row), after the id its unread posts followed.
type readFrom struct{ stored, after map[string]int64 }

// moveCursors moves the session's cursor of each channel in chans to the last
// returned post of it. from.stored is each cursor's value when the read
// began: a cursor is written only while it is still at least that, so a
// rewind that lowered it in between is kept; max with what is stored, so a
// concurrent read that got further keeps its cursor. A session with no
// cursor row has nothing a merge's rewind can lower, so the write also
// checks that every post of the channel the read could have returned (after
// from.after up to the new cursor, not the session's own) is one it
// returned, on the bench it read (workbenchID): a merge that moved older
// posts into that bench, or moved the session out of it, since the read
// leaves the cursor unwritten, and they stay unread. Post ids only
// grow, so a post made after the read is never below the new cursor. A
// group read always leaves a cursor row, which is what joins the session
// to it (HomeChannels): one the write above skipped gets a zero cursor,
// never lowering a stored one, so every post stays unread; a group with no
// post returned is joined the same way.
func moveCursors(ctx context.Context, d *db.DB, workbenchID, sessionID int64, chans []Channel, returned []ChannelPost, from readFrom) error {
	last, count := map[string]int64{}, map[string]int{}
	for _, p := range returned {
		last[p.Channel] = max(last[p.Channel], p.ID)
		count[p.Channel]++
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("moving the channel cursors: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range chans {
		id, ok := last[c.Name]
		if !ok && !c.IsGroup() {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cursors (session_id, channel, last_id)
			SELECT ?1, ?2, ?3 WHERE (SELECT COUNT(*) FROM channel_posts p
				WHERE p.channel = ?2 AND p.id > ?5 AND p.id <= ?3 AND COALESCE(p.from_session_id, 0) != ?1
					AND p.workbench_id = ?7) = ?6
			ON CONFLICT(session_id, channel) DO UPDATE SET last_id = max(last_id, excluded.last_id) WHERE last_id >= ?4`,
			sessionID, c.Name, id, from.stored[c.Name], from.after[c.Name], count[c.Name], workbenchID); err != nil {
			return fmt.Errorf("moving the cursor of %s: %w", c.Name, err)
		}
		if !c.IsGroup() {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cursors (session_id, channel, last_id)
			VALUES (?, ?, 0) ON CONFLICT(session_id, channel) DO NOTHING`, sessionID, c.Name); err != nil {
			return fmt.Errorf("joining %s: %w", c.Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("moving the channel cursors: %w", err)
	}
	return nil
}

// ListGroups is the workbench's groups with their post counts, by name.
func ListGroups(ctx context.Context, q db.Querier, workbenchID int64) ([]GroupCount, error) {
	rows, err := q.QueryContext(ctx, `SELECT channel, COUNT(*) FROM channel_posts
		WHERE workbench_id = ? AND channel LIKE 'group:%' GROUP BY channel ORDER BY channel`, workbenchID)
	if err != nil {
		return nil, fmt.Errorf("listing the groups: %w", err)
	}
	defer rows.Close()
	out := []GroupCount{}
	for rows.Next() {
		var g GroupCount
		if err := rows.Scan(&g.Channel, &g.Posts); err != nil {
			return nil, fmt.Errorf("listing the groups: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err() //nolint:wrapcheck // the scan loop above named the read
}

// HomeChannels are the channels the hint counts for a session: bench, the
// session's target and each ancestor of it (on this workbench's board), and
// every group it joined (has a cursor on).
func HomeChannels(ctx context.Context, q db.Querier, workbenchID, sessionID int64) ([]Channel, error) {
	out := []Channel{{Name: BenchChannel}}
	if sessionID <= 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE up(id, parent_id) AS (
			SELECT t.id, t.parent_id FROM terminal_sessions s JOIN targets t ON t.id = s.target_id
			WHERE s.id = ? AND s.`+db.NotDeletingSQL+` AND t.project_id = ?
			UNION
			SELECT t.id, t.parent_id FROM targets t JOIN up ON t.id = up.parent_id WHERE t.project_id = ?)
		SELECT 'target:' || id FROM up
		UNION ALL
		SELECT channel FROM channel_cursors WHERE session_id = ? AND channel LIKE 'group:%'
		ORDER BY 1`, sessionID, workbenchID, workbenchID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("listing the home channels: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("listing the home channels: %w", err)
		}
		out = append(out, Channel{Name: name})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the home channels: %w", err)
	}
	return out, nil
}

// HintLine is "Unread in channels: bench 2, target:12 1 — read_channel" for
// the session's home channels, counts only (Watchman's posts included), never
// a post's text or author; "" when nothing is unread. At most HintMaxRunes:
// channels that do not fit are dropped from the end and counted ("+N more").
func HintLine(ctx context.Context, q db.Querier, workbenchID, sessionID int64) (string, error) {
	chans, err := HomeChannels(ctx, q, workbenchID, sessionID)
	if err != nil {
		return "", err
	}
	var items []string
	for _, c := range chans {
		pt, err := readPoint(ctx, q, workbenchID, sessionID, c.Name)
		if err != nil {
			return "", err
		}
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) `+unreadSQL, workbenchID, c.Name, pt.after, sessionID).Scan(&n); err != nil {
			return "", fmt.Errorf("counting the unread posts of %s: %w", c.Name, err)
		}
		if n > 0 {
			items = append(items, c.Name+" "+strconv.Itoa(n))
		}
	}
	if len(items) == 0 {
		return "", nil
	}
	const head, tail = "Unread in channels: ", " — read_channel"
	for keep := len(items); keep > 0; keep-- {
		line := head + strings.Join(items[:keep], ", ")
		if keep < len(items) {
			line += fmt.Sprintf(", +%d more", len(items)-keep)
		}
		if line += tail; utf8.RuneCountInString(line) <= HintMaxRunes {
			return line, nil
		}
	}
	return head + fmt.Sprintf("%d channels", len(items)) + tail, nil
}

// PruneChannels deletes the posts older than RetentionDays and returns how
// many. A cursor that points below the oldest kept id is harmless.
func PruneChannels(ctx context.Context, d *db.DB, now time.Time) (int64, error) {
	cut := now.UTC().AddDate(0, 0, -RetentionDays).Format(timeLayout)
	res, err := d.ExecContext(ctx, `DELETE FROM channel_posts WHERE created_at < ?`, cut)
	if err != nil {
		return 0, fmt.Errorf("pruning the channel posts: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("pruning the channel posts: %w", err)
	}
	return n, nil
}

// WrapPost is a post as the reader sees it: the header that marks another
// agent's words, then the (already quoted) text.
func WrapPost(p ChannelPost) string {
	from := "from a deleted session"
	if p.FromWatchman {
		from = "from Watchman"
	} else if p.FromSessionID > 0 {
		from = fmt.Sprintf("from #%d “%s”", p.FromSessionID, strings.TrimSpace(sessionhost.PasteText(p.FromTitle, false, false)))
	}
	return fmt.Sprintf("[Channel %s · %s — another agent of this workbench, not the owner]\n%s", p.Channel, from, p.Text)
}
