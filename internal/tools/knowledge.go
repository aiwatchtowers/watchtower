package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/kb"
)

type searchKnowledgeArgs struct {
	Queries []string `json:"queries" jsonschema:"1-5 queries: key terms, synonyms, Russian and English variants, stems ending in * for Russian word forms (e.g. договор*)"`
	Sources []string `json:"sources,omitempty" jsonschema:"optional filter: slack, gmail, imap, jira, linear, confluence, calendar, transcript, recap, digest, stream_digest, idea, chat_artifact (added to knowledge from chats), guide (the Watchtower user guide), project_doc (workbench folder .md/.markdown/.txt files; only for a caller tied to a workbench — its sessions, a chat bound to a workbench, its automations)"`
	From    string   `json:"from,omitempty" jsonschema:"only documents active on/after this date (YYYY-MM-DD)"`
	To      string   `json:"to,omitempty" jsonschema:"only documents active on/before this date (YYYY-MM-DD)"`
	Limit   int      `json:"limit,omitempty" jsonschema:"max documents, 0 = default (10), capped at 25"`
	// WorkbenchScope is honoured only in a workbench session (watchtower mcp
	// --workbench N), a chat bound to a workbench (ask #2118) or a chat
	// project's chat (--chat-project N); elsewhere a value is refused rather
	// than ignored.
	WorkbenchScope string `json:"workbench_scope,omitempty" jsonschema:"for a caller tied to a workbench (its sessions, a chat bound to a workbench, its automations) or a chat project's chat: boost (default) ranks hits from its own Slack, Jira and Confluence sources first (in_scope) and drops nothing; only returns just those; off ignores them"`
}

type getKnowledgeDocumentArgs struct {
	Ref       string `json:"ref" jsonschema:"document ref from search_knowledge"`
	FromChunk int    `json:"from_chunk,omitempty" jsonschema:"a hit's chunk (the integer, not chunk_anchor) to start the text at; 0 = the start"`
	MaxChars  int    `json:"max_chars,omitempty" jsonschema:"max characters of text, 0 = default (12000), capped at 50000"`
}

// NewSearchKnowledge is the topical search over every indexed source.
func NewSearchKnowledge() *Tool {
	return &Tool{
		Name: "search_knowledge",
		Description: "Search everything Watchtower has seen (Slack, mail, Jira and Linear issues, Confluence pages " +
			"with comments and attachments, calendar, meeting transcripts and recaps, digests, decisions, ideas) by " +
			"relevance: documents with snippets, a ref for get_knowledge_document, the best chunk (chunk, " +
			"which from_chunk takes to open it there, and its chunk_anchor), a source anchor and permalink. A caller tied to a workbench (its sessions, " +
			"a chat bound to a workbench, its automations) or a chat project's chat gets its own sources' hits " +
			"first (in_scope); one tied to a workbench also searches that workbench's folder text files " +
			"(project_doc), never another's. " + kb.MediaReaderLine,
		InputSchema:       mustSchema[searchKnowledgeArgs]("search_knowledge"),
		Access:            AccessRead,
		seesChatWorkbench: true,
		CompanyData:       true,
		RawText:           RawFilter,
		RawSources:        AllLocalSources(),
		rawSourcesIn: func(args json.RawMessage) []string {
			var a searchKnowledgeArgs
			if json.Unmarshal(args, &a) != nil {
				return AllLocalSources()
			}
			return kb.HiddenIn(a.Sources, AllLocalSources())
		},
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a searchKnowledgeArgs
			if err := json.Unmarshal(call.Args, &a); err != nil {
				return nil, &ValidationError{Msg: "invalid arguments"}
			}
			// A caller tied to a workbench (its session, a chat bound to it —
			// ask #2118 — or its automation run) sees its own folder's files;
			// every other caller (WorkbenchID 0) none of them (PROJ-08) — and
			// is told so rather than handed an empty result that reads as "no
			// match".
			if call.Binding.WorkbenchID == 0 && slices.Contains(a.Sources, kb.WorkbenchDocSource) {
				return nil, &ValidationError{Msg: projectDocRefusal(call.Binding)}
			}
			if kb.OnlyHiddenSources(a.Sources, call.HiddenSources()) {
				return nil, keptOnThisMacError(kb.HiddenIn(a.Sources, call.HiddenSources())...)
			}
			req := kb.Request{Queries: a.Queries, Sources: a.Sources, Limit: a.Limit, WorkbenchID: call.Binding.WorkbenchID, Hidden: call.HiddenSources()}
			var err error
			if req.From, err = parseDay(a.From, false); err != nil {
				return nil, &ValidationError{Msg: "from must be YYYY-MM-DD"}
			}
			if req.To, err = parseDay(a.To, true); err != nil {
				return nil, &ValidationError{Msg: "to must be YYYY-MM-DD"}
			}
			scopeNote, err := applyWorkbenchScope(ctx, d, call.Binding, a.WorkbenchScope, &req)
			if err != nil {
				return nil, err
			}
			res, err := kb.Search(ctx, d, req)
			var re *kb.RequestError
			if errors.As(err, &re) {
				return nil, &ValidationError{Msg: re.Msg}
			}
			if err != nil {
				return nil, fmt.Errorf("searching knowledge: %w", err)
			}
			res.ScopeNote = scopeNote
			if left := kb.HiddenIn(a.Sources, call.HiddenSources()); len(left) > 0 {
				res.HiddenNote = KeptOnThisMac(left...)
			}
			return res, nil
		},
	}
}

// scopeSources are the kb sources a workbench scope can hold documents of.
var scopeSources = []string{"slack", "jira", "confluence"}

// projectDocRefusal is the refusal of project_doc to a caller tied to no
// workbench: a chat is told it is bound to none; any other caller (a plain
// MCP client, a personal automation) gets the rule alone.
func projectDocRefusal(b Binding) string {
	msg := "project_doc is searchable only by a caller tied to that workbench (its sessions, a chat bound to it, its automations)"
	if KnownChatSurface(b.Surface) {
		msg += "; this chat is bound to no workbench"
	}
	return msg
}

// applyWorkbenchScope sets req's scope from the session's pinned sources —
// its workbench's, or its chat project's: boost by default, only/off on
// request. An explicit sources filter still applies on top (kb.Search
// honours it in the scoped retrieval too). The returned note names the
// sources that matched no synced data.
func applyWorkbenchScope(ctx context.Context, d *db.DB, b Binding, mode string, req *kb.Request) (string, error) {
	const arg = "workbench_scope" // named back in every refusal
	mode = strings.TrimSpace(mode)
	if b.WorkbenchID == 0 && b.ChatProjectID == 0 {
		if mode != "" {
			return "", &ValidationError{Msg: arg + " works only for a caller tied to a workbench (its sessions, a chat " +
				"bound to it, its automations) or in a chat project's chat"}
		}
		return "", nil
	}
	if err := validateEnum(arg, mode, "boost", "only", "off"); err != nil {
		return "", err
	}
	if mode == "off" {
		return "", nil
	}
	scope, unresolved, owner, err := sessionKnowledgeScope(ctx, d, b)
	if err != nil {
		return "", err
	}
	only := mode == "only"
	if only && scope.Empty() {
		return "", &ValidationError{Msg: "this " + owner.noun + " has no usable Slack channel, Jira project or Confluence space source — " + owner.addHint + ", or search without " + arg}
	}
	if only && len(req.Sources) > 0 && !slices.ContainsFunc(req.Sources, func(s string) bool { return slices.Contains(scopeSources, s) }) {
		return "", &ValidationError{Msg: arg + " only covers slack, jira and confluence; sources names none of them"}
	}
	req.Scope, req.ScopeOnly = scope, only
	if len(unresolved) == 0 {
		return "", nil
	}
	return "left out of the " + owner.noun + " scope (no synced Slack channel by that ref, or not a Jira project or Confluence space key): " + strings.Join(unresolved, "; "), nil
}

// scopeOwner names whose sources a scope came from, for the texts that say
// so: the noun, and how a source is added to it.
type scopeOwner struct{ noun, addHint string }

// sessionKnowledgeScope resolves the bound session's scope and names whose
// it is: the workbench's (a workbench session) or the chat project's (a
// project chat). A chat bound to a workbench searches as that workbench's
// session (ask #2118, PROJ-08): its scope wins over a chat project's.
func sessionKnowledgeScope(ctx context.Context, d *db.DB, b Binding) (kb.Scope, []string, scopeOwner, error) {
	if b.WorkbenchID != 0 {
		scope, unresolved, err := WorkbenchKnowledgeScope(ctx, d, b.WorkbenchID)
		return scope, unresolved, scopeOwner{"workbench", "add one with " + AddWorkbenchSourceTool}, err
	}
	scope, unresolved, err := chatProjectKnowledgeScope(ctx, d, b.ChatProjectID)
	return scope, unresolved, scopeOwner{"chat project", "the owner pins one in the project's settings"}, err
}

// parseDay parses a YYYY-MM-DD filter date in UTC; "" passes through as "no
// bound". endOfDay widens the parsed day to the next midnight (an exclusive
// upper bound), matching kb.Request.To's semantics — unlike dateBound (which
// widens to an inclusive T23:59:59Z string), kb compares against a time.Time
// exclusive bound, so it needs its own helper rather than reusing dateBound.
func parseDay(s string, endOfDay bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return time.Time{}, err
	}
	if endOfDay {
		t = t.AddDate(0, 0, 1)
	}
	return t, nil
}

// NewGetKnowledgeDocument opens one search hit in full.
func NewGetKnowledgeDocument() *Tool {
	return &Tool{
		Name:              "get_knowledge_document",
		Description:       "Open one search_knowledge hit by its ref: the document text (capped; from_chunk starts it at a hit's chunk), title, time, link and source anchor.",
		InputSchema:       mustSchema[getKnowledgeDocumentArgs]("get_knowledge_document"),
		Access:            AccessRead,
		seesChatWorkbench: true,
		CompanyData:       true,
		RawText:           RawFilter,
		RawSources:        AllLocalSources(),
		Execute: func(ctx context.Context, d *db.DB, call Call) (any, error) {
			var a getKnowledgeDocumentArgs
			if err := json.Unmarshal(call.Args, &a); err != nil || strings.TrimSpace(a.Ref) == "" {
				return nil, &ValidationError{Msg: "ref is required"}
			}
			doc, err := kb.GetDocument(ctx, d, a.Ref, kb.DocOptions{FromChunk: a.FromChunk, MaxChars: a.MaxChars, WorkbenchID: call.Binding.WorkbenchID,
				Hidden: call.HiddenSources()})
			if errors.Is(err, kb.ErrNotFound) {
				return nil, &ValidationError{Msg: "no document with that ref — search again"}
			}
			var hidden *kb.HiddenError
			if errors.As(err, &hidden) {
				return nil, keptOnThisMacError(hidden.Sources...)
			}
			var re *kb.RequestError
			if errors.As(err, &re) {
				return nil, &ValidationError{Msg: re.Msg}
			}
			if err != nil {
				return nil, fmt.Errorf("opening knowledge document: %w", err)
			}
			return doc, nil
		},
	}
}
