package watchmangoal

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// The "Under control" line lists at most underControlRows tasks, each title
// cut to underControlTitle runes.
const (
	underControlRows  = 50
	underControlTitle = 80
)

// markdownEscaper escapes what would format a task's title inside a line.
var markdownEscaper = strings.NewReplacer(`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `[`, `\[`, `]`, `\]`,
	`<`, `\<`, `>`, `\>`, `#`, `\#`, `|`, `\|`, `~`, `\~`, `&`, `\&`)

// orderedMarker is the number that would start a nested ordered list at the
// head of a list item; a leading "-" or "+" would start a nested bullet list.
var orderedMarker = regexp.MustCompile(`^(\d{1,9})([.)])( |$)`)

func underControlTitleOf(title string) string {
	s := markdownEscaper.Replace(watchman.OneLine(title, underControlTitle))
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return `\` + s
	}
	return orderedMarker.ReplaceAllString(s, `$1\$2$3`)
}

// UnderControlText is the goal chat's line that lists the tasks Watchman
// tracks, in the order given.
func UnderControlText(leaves []db.Target) string {
	noun := "tasks"
	if len(leaves) == 1 {
		noun = "task"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Under control** · %d %s\n", len(leaves), noun)
	for _, l := range leaves[:min(len(leaves), underControlRows)] {
		fmt.Fprintf(&b, "\n- %s — %s", underControlTitleOf(l.Text), l.Status)
	}
	if more := len(leaves) - underControlRows; more > 0 {
		fmt.Fprintf(&b, "\n\nand %d more on the board", more)
	}
	return b.String()
}

// underControlKey is one key per set of tasks, whatever their order.
func underControlKey(leaves []db.Target) string {
	ids := make([]int, len(leaves))
	for i, l := range leaves {
		ids[i] = l.ID
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(fmt.Sprint(ids)))
	return fmt.Sprintf("%sunder-control-%d-%x", db.WatchmanChatKeyPrefix, len(ids), sum[:8])
}

// WriteUnderControl puts the unfinished tasks under targetID into its goal
// chat, by id; a goal with none under it (the target itself does not count)
// gets no line, nor one reached or taken back by the time of the write.
//
// Writers of this line: HandOver after its commit, and the check-in that ends
// the start turn, after the commit that marks it done (finishCheckin in cmd). The
// client_key names the set of tasks and is unique per chat, so the two, or a
// repeated call, write one line for one set: a set the chat had before gets no
// second line.
func WriteUnderControl(ctx context.Context, d *db.DB, targetID int64) error {
	open, err := d.WatchmanUnfinishedLeaves(targetID)
	if err != nil {
		return err
	}
	open = slices.DeleteFunc(open, func(t db.Target) bool { return int64(t.ID) == targetID })
	if len(open) == 0 {
		return nil
	}
	text, key := UnderControlText(open), underControlKey(open) // not under the write lock
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("listing the tasks under target %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	// As the minute pass's lines; the command cursor does not matter here.
	armed, _, err := db.WatchmanFeedStillValidTx(ctx, tx, targetID, 0)
	if err != nil || !armed {
		return err
	}
	conv, err := ConversationFor(tx, targetID)
	if err != nil {
		return err
	}
	if _, err := db.InsertWatchmanChatNoteTx(tx, conv, text, key); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("listing the tasks under target %d: %w", targetID, err)
	}
	return nil
}
