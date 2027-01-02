package sessionfeed

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/rollout"
)

// MaxSubagentDepth bounds FindSubagent's descent into nested subagents and
// the Codex spawn links the analytics importer stores.
const MaxSubagentDepth = 8

// AskLookupFor resolves the asks of workbench workbenchID only, with the
// answer rendered as the owner gave it. Reading never marks an ask
// delivered.
func AskLookupFor(d *db.DB, workbenchID int64) AskLookup {
	return func(id int64) (string, string, bool) {
		a, err := d.GetOwnerAsk(workbenchID, id)
		if err != nil {
			return "", "", false
		}
		if a.Status != "answered" && a.Status != "delivered" {
			return a.Title, "", true
		}
		text, _, err := asks.RenderStored(a.Kind, a.DocType, a.Payload, a.Answer)
		if err != nil {
			// The feed still shows the ask by its title; the refusal is logged
			// so an answer that stopped rendering is not lost without a trace.
			// By id, class and size only: RenderStored's error can quote a
			// label or question id of the stored answer (FILES-01).
			log.Printf("sessionfeed: ask %d: answer not rendered: %s refused (answer %d bytes)", id, renderRefusal(err), len(a.Answer))
			return a.Title, "", true
		}
		return a.Title, text, true
	}
}

// renderRefusal is the class of a RenderStored error, never its text: the
// payload could not be read, or the answer was unreadable or invalid for it.
func renderRefusal(err error) string {
	if strings.HasPrefix(err.Error(), "stored payload") {
		return "payload"
	}
	return "answer"
}

// FindSubagent finds the subagent started by tool call toolUseID in any
// conversation of the tab (or nested in another subagent) and returns its
// feed, nested markers resolved, with the path of its transcript file. It
// searches the feed's subagent list, so a marker known only from its sidecar
// meta file (its launch call not in the parent transcript) opens too. A
// one-off drill-in: it parses every subagent on the way, correctness over
// speed.
func FindSubagent(convs []Conversation, toolUseID string) (*Result, string, error) {
	return FindSubagentContext(context.Background(), convs, toolUseID)
}

// FindSubagentContext is FindSubagent under ctx, as BuildContext. The path is
// "" for a PulledFeed's subagent: it has no transcript file.
func FindSubagentContext(ctx context.Context, convs []Conversation, toolUseID string) (*Result, string, error) {
	for _, c := range convs {
		if p, ok := pulledOf(c); ok {
			if res, err := p.ReadSubagent(ctx, c, toolUseID); err != nil || res != nil {
				return withoutSilent(c.harnessID(), res), "", err
			}
			continue
		}
		if err := c.known(); err != nil {
			return nil, "", err
		}
		if c.Rollout() {
			res, path, err := findCodexSubagent(c, toolUseID, 0)
			if err != nil {
				return nil, "", err
			}
			if res != nil {
				return withoutSilent(c.harnessID(), res), path, nil
			}
			continue
		}
		// Only the subagent list is used: no task results to read.
		feed, _, err := build(ctx, []Conversation{c}, nil, nil)
		if err != nil {
			return nil, "", err
		}
		dir := strings.TrimSuffix(c.Path, ".jsonl")
		res, path, err := findSubagent(dir, feed.Subagents, toolUseID, 0)
		if err != nil {
			return nil, "", err
		}
		if res != nil {
			return withoutSilent(c.harnessID(), res), path, nil
		}
	}
	return nil, "", fmt.Errorf("subagent %s not found", toolUseID)
}

func findSubagent(sessionDir string, entries []Entry, toolUseID string, depth int) (*Result, string, error) {
	for _, e := range entries {
		ref := e.Subagent
		if e.Kind != KindSubagent || ref == nil || ref.AgentID == "" {
			continue
		}
		match := ref.ToolUseID == toolUseID
		if !match && depth >= MaxSubagentDepth {
			continue
		}
		path := filepath.Join(sessionDir, "subagents", "agent-"+ref.AgentID+".jsonl")
		res, err := ParseSubagent(path, ref.ParentReport)
		if err != nil {
			if match {
				return nil, "", err
			}
			continue // an unreadable subagent file hides only its own nesting
		}
		ResolveSubagents(sessionDir, res.Entries)
		if match {
			return res, path, nil
		}
		if found, foundPath, err := findSubagent(sessionDir, res.Entries, toolUseID, depth+1); err != nil || found != nil {
			return found, foundPath, err
		}
	}
	return nil, "", nil
}

func findCodexSubagent(c Conversation, selector string, depth int) (*Result, string, error) {
	if depth >= MaxSubagentDepth || !strings.HasPrefix(selector, "codex:") {
		return nil, "", nil
	}
	live, err := LiveOf(c, false, time.Now())
	if err != nil {
		return nil, "", err
	}
	// A broken sibling is irrelevant to a direct selection. Resolve all
	// direct matches before descending into unrelated child branches.
	for _, a := range live.Agents {
		if a.Ref.ToolUseID != selector {
			continue
		}
		path, ok := codexChildPath(c.Path, c.AgentSessionID, a.Ref.AgentID)
		if !ok {
			return nil, "", &selectedCodexSubagentError{fmt.Errorf("subagent transcript unavailable")}
		}
		child := Conversation{Path: path, AgentSessionID: a.Ref.AgentID, Harness: c.Harness}
		nested, err := LiveOf(child, false, time.Now())
		if err != nil {
			return nil, "", &selectedCodexSubagentError{err}
		}
		f, _, err := rollout.Open(path)
		if err != nil {
			return nil, "", &selectedCodexSubagentError{err}
		}
		defer f.Close()
		res, err := parseRollout(child.Harness, f, 0, child.AgentSessionID)
		if err != nil {
			return nil, "", &selectedCodexSubagentError{err}
		}
		res.Entries = append(res.Entries, liveMarkers(nested, child.AgentSessionID)...)
		return res, path, nil
	}
	for _, a := range live.Agents {
		path, ok := codexChildPath(c.Path, c.AgentSessionID, a.Ref.AgentID)
		if !ok {
			continue
		}
		child := Conversation{Path: path, AgentSessionID: a.Ref.AgentID, Harness: c.Harness}
		res, path, err := findCodexSubagent(child, selector, depth+1)
		if res != nil {
			return res, path, err
		}
		var selected *selectedCodexSubagentError
		if errors.As(err, &selected) {
			return nil, "", err
		}
		// Only this unrelated branch failed. A direct selected target's
		// error is returned by its direct pass rather than poisoning siblings.
	}
	return nil, "", nil
}

// This error belongs to the requested target, rather than an unrelated
// branch encountered while looking for it.
type selectedCodexSubagentError struct{ error }
