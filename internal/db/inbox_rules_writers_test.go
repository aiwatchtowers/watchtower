package db

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// inboxItemsWriteRE finds a statement that inserts or updates inbox_items
// rows. DELETE is not here: a deleted row has no result to keep right.
var inboxItemsWriteRE = regexp.MustCompile(`(?i)\b(INSERT\s+(OR\s+\w+\s+)?INTO|UPDATE)\s+inbox_items\b`)

// rulesMatch marks a writer that decides rule_action and rule_key in the
// transaction of its own write.
const rulesMatch = "matches"

// inboxItemsWriters is every place in the Go sources that inserts or updates
// inbox_items rows, "<file>:<function or declaration>" with how many such
// statements it holds, and what it does about the owner's Inbox rules:
// rulesMatch, or why the write cannot change what the rules decide. The
// rules read an item's channel, trigger, senders and kinds (channel_id,
// trigger_type, sender_user_id, thread_ts, mentions, mentions_earlier,
// unlisted_messages) and nothing else, and only while it is open.
var inboxItemsWriters = map[string]struct {
	statements int
	decision   string
}{
	// The writers that add a message to an item, or the item itself, and the
	// two that write the result.
	"internal/db/inbox.go:CreateInboxItem":               {1, rulesMatch},
	"internal/db/inbox.go:UpdateInboxItemSnippet":        {1, rulesMatch},
	"internal/db/inbox.go:deduplicateThreadInboxItemsTx": {2, rulesMatch},
	"internal/db/inbox_mentions.go:AppendInboxMentions":  {2, rulesMatch},
	"internal/db/slack_deletions.go:blankSlackMention":   {1, rulesMatch + ": tombstoneSlackBatch matches the open items that listed the message"},
	"internal/db/inbox_rules.go:RematchOpenInboxItemsTx": {2, rulesMatch + ": writes only the result"},
	"internal/db/inbox_rules.go:applyInboxRulesTo":       {1, rulesMatch + ": writes only the result"},

	// Status, priority, read mark, target link, snooze, waiting_user_ids.
	"internal/db/inbox.go:UpdateInboxItemStatus":              {1, "status only; a closed item is not matched, and none can be reopened"},
	"internal/db/inbox.go:UpdateInboxItemPriority":            {1, "priority only"},
	"internal/db/inbox.go:UnsnoozeExpiredInboxItems":          {1, "status and snooze only; a re-match covers snoozed items, so the result is current"},
	"internal/db/inbox.go:MarkInboxRead":                      {1, "read mark only"},
	"internal/db/inbox.go:LinkInboxTarget":                    {1, "target link only"},
	"internal/db/inbox.go:MergeWaitingUserIDs":                {1, "waiting_user_ids only; the senders the rules read are in mentions and unlisted_messages"},
	"internal/db/inbox.go:ArchiveExpiredAmbient":              {1, "archives the item"},
	"internal/db/inbox.go:ArchiveStaleActionable":             {1, "archives the item"},
	"internal/db/inbox_writes.go:MarkInboxItemReadTx":         {1, "read mark only"},
	"internal/db/inbox_writes.go:ResolveInboxItemTx":          {1, "closes the item"},
	"internal/db/inbox_writes.go:DismissInboxItemTx":          {1, "closes the item"},
	"internal/db/inbox_writes.go:SnoozeInboxItemTx":           {1, "status and snooze only; a re-match covers snoozed items"},
	"internal/db/catchup_store.go:acknowledgeCatchupWindowTx": {1, "read mark only"},
	"internal/db/targets.go:setTargetStatusOn":                {1, "closes the item"},
	"internal/inbox/pipeline.go:autoResolveIssueComments":     {1, "closes the item"},
	"internal/inbox/pipeline.go:autoResolveCalendar":          {1, "closes the item"},

	// The text of a record deleted at its source. The rules read no text; a
	// deleted Slack message of a channel item is blankSlackMention above.
	"internal/db/slack_deletions.go:clearSlackCopies":                    {1, "blanks snippet, context and raw_text of the item's own message"},
	"internal/db/email_accounts.go:DeleteImapMessages":                   {1, "clears the text of a deleted mail"},
	"internal/db/email_accounts.go:DeleteImapMessagesOutsideUIDValidity": {1, "clears the text of a deleted mail"},
	"internal/db/gmail.go:DeleteGmailMessages":                           {1, "clears the text of a deleted mail"},
	"internal/db/jira_deletions.go:DeleteJiraIssues":                     {1, "clears the text of a deleted ticket"},

	// Rows no rule matches.
	"internal/db/targets_remind.go:NotifyDueTargets": {1, "inserts target_due rows, which are not in the feed and which no rule matches"},
	"internal/inboxfeed/feedtest/seed.go:seed":       {1, "a fixture for tests of the feed; it seeds no rule"},
	"internal/inboxfeed/feedtest/seed.go:seedBrief":  {1, "closed messages of the same fixture"},
}

// TestInboxWriters_AreAllDecided: every INSERT or UPDATE of inbox_items in
// the Go sources is in inboxItemsWriters with its decision, and the Desktop
// and the phone write no inbox_items row in SQL at all. A new writer fails
// this until somebody decides whether it must match the item again.
func TestInboxWriters_AreAllDecided(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]int{}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path) //nolint:gosec // G122: a read-only scan of the repository's own sources
			if err != nil {
				return err
			}
			if !inboxItemsWriteRE.Match(src) {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			return countInboxItemsWrites(filepath.ToSlash(rel), src, found)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) < 10 {
		t.Fatalf("the sweep found only %d writers: %v", len(found), found)
	}

	var problems []string
	for where, n := range found {
		want, ok := inboxItemsWriters[where]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s writes inbox_items (%d statement(s)) and is not in inboxItemsWriters: decide whether it must call applyInboxRules", where, n))
		case want.statements != n:
			problems = append(problems, fmt.Sprintf("%s has %d inbox_items write(s), the list says %d: decide the new one", where, n, want.statements))
		}
	}
	for where, w := range inboxItemsWriters {
		if _, ok := found[where]; !ok {
			problems = append(problems, fmt.Sprintf("%s is in inboxItemsWriters and writes inbox_items no more: remove it", where))
		}
		if strings.TrimSpace(w.decision) == "" {
			problems = append(problems, fmt.Sprintf("%s has no decision", where))
		}
	}
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}

	// The writers that match are the ones the spec's table names (§1.3).
	var matching []string
	for where, w := range inboxItemsWriters {
		if strings.HasPrefix(w.decision, rulesMatch) {
			matching = append(matching, where[strings.LastIndex(where, ":")+1:])
		}
	}
	slices.Sort(matching)
	want := []string{"AppendInboxMentions", "CreateInboxItem", "RematchOpenInboxItemsTx", "UpdateInboxItemSnippet",
		"applyInboxRulesTo", "blankSlackMention", "deduplicateThreadInboxItemsTx"}
	if !slices.Equal(matching, want) {
		t.Errorf("writers that match: %v, want %v", matching, want)
	}

	// The apps: no SQL write of inbox_items at all (their read mark and
	// buttons go through Go).
	for _, dir := range []string{"WatchtowerDesktop/Sources", "WatchtowerKit/Sources"} {
		files := 0
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(path, ".swift") {
				return nil
			}
			files++
			src, err := os.ReadFile(path) //nolint:gosec // G122: a read-only scan of the repository's own sources
			if err != nil {
				return err
			}
			if loc := inboxItemsWriteRE.FindIndex(src); loc != nil {
				line := 1 + strings.Count(string(src[:loc[0]]), "\n")
				t.Errorf("%s:%d writes inbox_items: a row written outside Go is not matched against the Inbox rules", path, line)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if files == 0 {
			t.Errorf("%s: no Swift source was read", dir)
		}
	}
}

// countInboxItemsWrites adds to found, per top-level function or
// declaration of the Go file, how many of its string literals insert or
// update inbox_items.
func countInboxItemsWrites(rel string, src []byte, found map[string]int) error {
	file, err := parser.ParseFile(token.NewFileSet(), rel, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		count := func(name string, node ast.Node) {
			ast.Inspect(node, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					text = lit.Value
				}
				if n := len(inboxItemsWriteRE.FindAllString(text, -1)); n > 0 {
					found[rel+":"+name] += n
				}
				return true
			})
		}
		switch d := decl.(type) {
		case *ast.FuncDecl:
			count(d.Name.Name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok && len(v.Names) > 0 {
					count(v.Names[0].Name, v)
				}
			}
		}
	}
	return nil
}
