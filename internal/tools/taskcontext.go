package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// Per-section caps keep the dossier context-window-sized. A dossier that blows
// the window is worse than a partial one: the agent silently loses the tail,
// usually the recent material.
const (
	taskContextMaxComments = 30
	taskContextMaxThreads  = 8
	taskContextMaxReplies  = 25
	taskContextMaxMeetings = 5
	taskContextMaxIdeas    = 15
)

type getTaskContextArgs struct {
	Key string `json:"key" jsonschema:"Jira or Linear issue key, e.g. PROJ-123 (a Linear key the issue had before a team move works too)"`
}

type taskIssue struct {
	Key         string `json:"key"`
	Summary     string `json:"summary"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status"`
	IssueType   string `json:"issue_type,omitempty"`
	Priority    string `json:"priority,omitempty"`
	Assignee    string `json:"assignee,omitempty"`
	Reporter    string `json:"reporter,omitempty"`
	SprintName  string `json:"sprint,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type taskComment struct {
	Author    string `json:"author"`
	Body      string `json:"body"`
	UpdatedAt string `json:"updated_at"`
}

type taskMessage struct {
	Sender    string `json:"sender"`
	Text      string `json:"text"`
	TS        string `json:"ts"`
	Permalink string `json:"permalink,omitempty"`
}

// taskThread is a linked Slack conversation. issue_slack_links names one message;
// the value is the discussion around it, so the tool resolves the message to its
// thread and returns the replies.
type taskThread struct {
	ChannelID   string        `json:"channel_id"`
	ChannelName string        `json:"channel,omitempty"`
	Messages    []taskMessage `json:"messages"`
}

type taskMeeting struct {
	TranscriptID int64  `json:"transcript_id"`
	Title        string `json:"title"`
	CreatedAt    string `json:"created_at"`
	Snippet      string `json:"snippet"`
}

type taskDecision struct {
	ID      int64  `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Essence string `json:"essence,omitempty"`
	Status  string `json:"status"`
}

// taskContext is the dossier. Every section but the issue is omitempty: a
// section with nothing in it is absent, never an empty array, so the agent can
// tell "nothing found" from "not looked for".
type taskContext struct {
	Issue      taskIssue            `json:"issue"`
	Comments   []taskComment        `json:"comments,omitempty"`
	Threads    []taskThread         `json:"threads,omitempty"`
	Meetings   []taskMeeting        `json:"meetings,omitempty"`
	Decisions  []taskDecision       `json:"decisions,omitempty"`
	Confluence []taskConfluencePage `json:"confluence,omitempty"`
	People     []string             `json:"people,omitempty"`
	Notes      []string             `json:"notes,omitempty"`
}

// NewGetTaskContext assembles everything Watchtower knows about a Jira or Linear
// issue: the ticket, its comments, the linked Slack threads, meetings that
// mentioned it, recorded decisions, Confluence pages (Jira), and the people
// involved. A key is looked up in Jira first (a key both trackers carry
// resolves to the Jira issue, unchanged), then in Linear by its current or a
// previous key.
func NewGetTaskContext() *Tool {
	return &Tool{
		Name: "get_task_context",
		Description: "Everything Watchtower knows about a Jira or Linear issue — the ticket and comments, Slack threads, meetings, " +
			"recorded decisions and Confluence pages that mention it, and the people involved. Use before starting work on " +
			"a ticket.",
		InputSchema: mustSchema[getTaskContextArgs]("get_task_context"),
		Access:      AccessRead,
		CompanyData: true,
		RawText:     RawFilter,
		RawSources:  []string{config.LocalOnlySlack, config.LocalOnlyMeetings},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var args getTaskContextArgs
			if err := json.Unmarshal(call.Args, &args); err != nil {
				return nil, &ValidationError{Msg: "invalid arguments"}
			}
			key := strings.TrimSpace(args.Key)
			if key == "" {
				return nil, &ValidationError{Msg: "key is required, e.g. PROJ-123"}
			}

			issue, err := d.GetJiraIssueByKey(key)
			if err != nil {
				return nil, fmt.Errorf("loading issue: %w", err)
			}
			if issue == nil {
				lin, lerr := d.GetLinearIssueDossier(key)
				if lerr != nil {
					return nil, fmt.Errorf("loading issue: %w", lerr)
				}
				if lin == nil {
					return nil, fmt.Errorf("no issue with key %s", key)
				}
				return linearTaskContext(d, lin, call), nil
			}

			out := taskContext{Issue: taskIssue{
				Key: issue.Key, Summary: issue.Summary, Description: issue.DescriptionText,
				Status: issue.Status, IssueType: issue.IssueType, Priority: issue.Priority,
				Assignee: issue.AssigneeDisplayName, Reporter: issue.ReporterDisplayName,
				SprintName: issue.SprintName, UpdatedAt: issue.UpdatedAt,
			}}
			people := newPersonSet()
			people.add(issue.AssigneeDisplayName)
			people.add(issue.ReporterDisplayName)

			out.Comments, out.Notes = collectTaskComments(d, key, people, out.Notes)
			out.Threads, out.Notes = collectTaskThreads(d, call, key, people, out.Notes)
			out.Meetings, out.Notes = collectTaskMeetings(d, key, out.Notes)
			hideMeetingSnippets(call, out.Meetings)
			out.Decisions, out.Notes = collectTaskDecisions(d, "jira", []string{key}, out.Notes)
			out.Confluence, out.Notes = collectTaskConfluence(ctx, d, key, out.Notes)
			out.People = people.list()

			return out, nil
		},
	}
}

func collectTaskComments(d *db.DB, key string, people *personSet, notes []string) ([]taskComment, []string) {
	rows, err := d.GetJiraCommentsByIssueKey(key, taskContextMaxComments)
	if err != nil {
		return nil, append(notes, "jira comments unavailable: "+err.Error())
	}
	out := make([]taskComment, 0, len(rows))
	for _, c := range rows {
		people.add(c.Author)
		out = append(out, taskComment{Author: c.Author, Body: c.BodyText, UpdatedAt: c.UpdatedAt})
	}
	if len(out) == 0 {
		return nil, notes
	}
	return out, notes
}

func collectTaskThreads(d *db.DB, call Call, key string, people *personSet, notes []string) ([]taskThread, []string) {
	links, err := d.GetJiraSlackLinksByIssue(key)
	if err != nil {
		return nil, append(notes, "linked slack threads unavailable: "+err.Error())
	}
	return threadsFromLinks(d, call, links, people, notes)
}

// threadsFromLinks resolves each mention link to its Slack thread (deduped,
// capped at taskContextMaxThreads) — the shared body of the Jira and Linear
// dossiers' thread sections.
func threadsFromLinks(d *db.DB, call Call, links []db.IssueSlackLink, people *personSet, notes []string) ([]taskThread, []string) {
	if call.Hides(config.LocalOnlySlack) {
		if slices.ContainsFunc(links, func(l db.IssueSlackLink) bool { return l.ChannelID != "" && l.MessageTS != "" }) {
			notes = append(notes, "linked Slack threads left out: "+KeptOnThisMac(config.LocalOnlySlack))
		}
		return nil, notes
	}
	var out []taskThread
	seen := map[string]bool{}
	for _, l := range links {
		if len(out) >= taskContextMaxThreads {
			break
		}
		// link_type 'track'/'decision' rows carry no message_ts — nothing to
		// resolve to a thread, so they contribute no conversation here.
		if l.ChannelID == "" || l.MessageTS == "" {
			continue
		}
		anchors, err := d.GetMessagesByTS(l.ChannelID, []string{l.MessageTS})
		if err != nil {
			notes = append(notes, fmt.Sprintf("linked message unavailable for %s|%s: %v", l.ChannelID, l.MessageTS, err))
			continue
		}
		if len(anchors) == 0 {
			// The linked message was never synced (or was since deleted). Not a
			// failure, so no note.
			continue
		}
		anchor := anchors[0]
		threadTS := anchor.TS
		if anchor.ThreadTS.Valid && anchor.ThreadTS.String != "" {
			threadTS = anchor.ThreadTS.String
		}
		dedupeKey := l.ChannelID + "|" + threadTS
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true

		var thread taskThread
		thread, notes = buildTaskThread(d, l.ChannelID, threadTS, anchor, people, notes)
		out = append(out, thread)
	}
	return out, notes
}

// buildTaskThread renders one resolved anchor message into a taskThread: it
// fetches the thread's replies, falls back to the anchor alone if that read
// fails, caps the reply count (keeping the linked message plus the most recent
// replies — never the oldest ones), resolves the channel name, and records every
// sender in people.
func buildTaskThread(d *db.DB, channelID, threadTS string, anchor db.Message, people *personSet, notes []string) (taskThread, []string) {
	// GetThreadReplies is parent-inclusive (its SQL matches ts = threadTS OR
	// thread_ts = threadTS) and orders chronologically — so it already carries
	// the anchor exactly once, in place. Prepending the anchor separately would
	// duplicate it, out of order, at index 0.
	msgs, err := d.GetThreadReplies(channelID, threadTS)
	if err != nil {
		// Degrade, don't fabricate: a thread rendered with only its anchor is
		// indistinguishable from "nobody replied" — the note is what tells the
		// caller this shape is incomplete. The anchor is the one message we know
		// exists, so it is still worth surfacing alone.
		notes = append(notes, fmt.Sprintf("thread replies unavailable for %s|%s: %v", channelID, threadTS, err))
		msgs = []db.Message{anchor}
	}
	if len(msgs) > taskContextMaxReplies {
		var dropped int
		msgs, dropped = truncateThreadReplies(msgs, anchor.TS, taskContextMaxReplies)
		notes = append(notes, fmt.Sprintf(
			"thread %s|%s has %d more replies than shown; kept the linked message and the most recent ones",
			channelID, threadTS, dropped))
	}

	thread := taskThread{ChannelID: channelID}
	if ch, err := d.GetChannelByID(channelID); err == nil && ch != nil {
		thread.ChannelName = ch.Name
	}
	for _, m := range msgs {
		name, err := d.UserNameByID(m.UserID)
		if err != nil || name == "" {
			name = m.UserID
		}
		people.add(name)
		thread.Messages = append(thread.Messages, taskMessage{
			Sender: name, Text: m.Text, TS: m.TS, Permalink: m.Permalink,
		})
	}
	return thread, notes
}

// truncateThreadReplies keeps the linked (anchor) message plus the newest
// maxKept-1 replies, in chronological order — never the oldest maxKept, which
// would silently drop the recent material a reader needs most. msgs must already
// be ordered ascending by time and is assumed to contain a message whose TS
// equals anchorTS (GetThreadReplies is parent-inclusive); if that assumption
// breaks, this falls back to just the newest maxKept. Returns the kept slice and
// how many were dropped.
func truncateThreadReplies(msgs []db.Message, anchorTS string, maxKept int) (kept []db.Message, dropped int) {
	if len(msgs) <= maxKept || maxKept <= 0 {
		return msgs, 0
	}
	recentCount := maxKept - 1
	recent := msgs[len(msgs)-recentCount:]
	for _, m := range recent {
		if m.TS == anchorTS {
			// The anchor is already inside the recent window.
			return recent, len(msgs) - len(recent)
		}
	}
	for _, m := range msgs {
		if m.TS == anchorTS {
			kept = append([]db.Message{m}, recent...)
			return kept, len(msgs) - len(kept)
		}
	}
	kept = msgs[len(msgs)-maxKept:]
	return kept, len(msgs) - len(kept)
}

func collectTaskMeetings(d *db.DB, key string, notes []string) ([]taskMeeting, []string) {
	hits, err := d.SearchTranscripts(key, taskContextMaxMeetings)
	if err != nil {
		return nil, append(notes, "meeting search unavailable: "+err.Error())
	}
	out := make([]taskMeeting, 0, len(hits))
	for _, h := range hits {
		out = append(out, taskMeeting{TranscriptID: h.ID, Title: h.Title, CreatedAt: h.CreatedAt, Snippet: h.Snippet})
	}
	if len(out) == 0 {
		return nil, notes
	}
	return out, notes
}

func collectTaskDecisions(d *db.DB, source string, keys []string, notes []string) ([]taskDecision, []string) {
	// idea_mentions stores a bare issue key as the ref for source='jira' and
	// source='linear', and (source, ref) is indexed (migration 00051) —
	// ListIdeasByMentionRef joins on it directly, so a decision is found
	// regardless of registry size. A Linear issue is looked up under every
	// key it has had (a mention minted before a team move keeps its old key).
	var out []taskDecision
	seen := map[int64]bool{}
	for _, key := range keys {
		ideas, err := d.ListIdeasByMentionRef(source, key, taskContextMaxIdeas)
		if err != nil {
			return nil, append(notes, "registry unavailable: "+err.Error())
		}
		for _, idea := range ideas {
			if seen[idea.ID] || len(out) >= taskContextMaxIdeas {
				continue
			}
			seen[idea.ID] = true
			out = append(out, taskDecision{
				ID: idea.ID, Kind: idea.Kind, Title: idea.Title, Essence: idea.Essence, Status: idea.Status,
			})
		}
	}
	if len(out) == 0 {
		return nil, notes
	}
	return out, notes
}

// personSet collects display names in first-seen order without duplicates.
type personSet struct {
	seen  map[string]bool
	order []string
}

func newPersonSet() *personSet { return &personSet{seen: map[string]bool{}} }

func (p *personSet) add(name string) {
	name = strings.TrimSpace(name)
	if name == "" || p.seen[name] {
		return
	}
	p.seen[name] = true
	p.order = append(p.order, name)
}

func (p *personSet) list() []string { return p.order }
