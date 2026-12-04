package cmd

import (
	"context"
	"fmt"
	"io"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// chatPlace is where a chat's Claude child runs (spec 2026-12-03 §3, D6):
// a read folder (a workbench code question), the bound workbench's home
// folder, the chat's own chat-work/<id>, or — a run with no conversation
// or no database file — the private neutral dir with no folder grant.
type chatPlace struct {
	cwd string
	// own: cwd is the chat's own folder, held (release) for the run so its
	// conversation's delete waits for the run (chat.RemoveChatWorkDir).
	own bool
	// folder: cwd is a folder the chat works in (the read folder or the
	// workbench's); false for own and for the temp dir.
	folder  bool
	release func() // never nil
}

// resolveChatPlace decides a chat run's folder: readFolder when set, else
// chat.ChatCwd for the conversation and the workbench its context (or
// hint) names, re-read at every run start, so a deleted workbench falls
// back to the chat's own folder on the next turn (a warm session keeps its
// folder for its life). The chat's own folder sits beside the database
// file the handle has open (chat.DatabaseFile: absolute, whatever path it
// was opened by). A run without a conversation, or on a database with no
// file (in memory), works in the private neutral dir (checked as the warm
// session checks it).
func resolveChatPlace(database *db.DB, conv int64, contextType, contextID string, hint int64,
	readFolder string, warn io.Writer) (chatPlace, error) {
	noop := func() {}
	if readFolder != "" {
		return chatPlace{cwd: readFolder, folder: true, release: noop}, nil
	}
	file := chat.DatabaseFile(database)
	if conv <= 0 || file == "" {
		dir, err := chat.PrepareNeutralWorkDir(warn)
		if err != nil {
			return chatPlace{}, err
		}
		return chatPlace{cwd: dir, release: noop}, nil
	}
	wb, err := tools.ResolveChatWorkbench(context.Background(), database, contextType, contextID, hint)
	if err != nil {
		return chatPlace{}, err
	}
	cwd, own, err := chat.ChatCwd(database, file, conv, wb)
	if err != nil {
		return chatPlace{}, err
	}
	if !own {
		return chatPlace{cwd: cwd, folder: true, release: noop}, nil
	}
	release, err := chat.HoldChatWorkDir(file, conv)
	if err != nil {
		return chatPlace{}, err
	}
	return chatPlace{cwd: cwd, own: true, release: release}, nil
}

// builtin is the gate's built-in context for the place: reads inside cwd
// need no card; edits inside the own folder need none either; a workbench
// or read folder is the one an edit card offers Allow always for.
func (p chatPlace) builtin() *connectorpolicy.BuiltinContext {
	switch {
	case p.own:
		return &connectorpolicy.BuiltinContext{Cwd: p.cwd, OwnWorkDir: p.cwd}
	case p.folder:
		return &connectorpolicy.BuiltinContext{Cwd: p.cwd, WorkbenchFolder: p.cwd}
	}
	return &connectorpolicy.BuiltinContext{}
}

// chatSandboxFor is the file sandbox of a chat child working in cwd: the
// session sandbox (aiSessionSandbox, the tests' seam) with cwd allowed
// again when it lies inside a protected folder.
func chatSandboxFor(cwd string) (*chat.ChildSandbox, error) {
	s, err := aiSessionSandbox()
	if err != nil {
		return nil, err
	}
	return s.WithCwd(cwd), nil
}

// warnSandboxless tells the log why a chat runs without built-ins (no log
// writer: nothing).
func warnSandboxless(warn io.Writer, err error) {
	if warn == nil {
		return
	}
	fmt.Fprintf(warn, "chat built-ins are off: the file sandbox is not available: %v\n", err)
}

// chatLeaseDirOf is the lease folder of the database the handle has open
// (chat.DatabaseFile); "" for a database with no file, which takes no
// lease — never a folder beside a relative ":memory:" path.
func chatLeaseDirOf(database *db.DB) string {
	file := chat.DatabaseFile(database)
	if file == "" {
		return ""
	}
	return chatLeaseDir(file)
}

// withoutBuiltins is a warm Claude session on a machine without the file
// sandbox: ToolSearch alone, nothing pre-allowed but the Quick Connections'
// allowed tools, every built-in hidden, and the first turn says so.
func withoutBuiltins(opts chat.ClaudeOptions, ext []ai.ExternalMCPServer) chat.ClaudeOptions {
	opts.Tools = ai.SandboxlessBuiltins.Tools
	opts.AllowedTools = ai.AllowedTools(ext)
	opts.DisallowedTools = ai.WithExternalDisallowed(ai.SandboxlessBuiltins.Disallowed, ext)
	opts.Notice = ai.SandboxlessNotice
	return opts
}

// sandboxlessQuerier is a one-shot chat run on a machine without the file
// sandbox: its reply starts with ai.SandboxlessNotice.
type sandboxlessQuerier struct{ ai.Provider }

func (q sandboxlessQuerier) Query(ctx context.Context, systemPrompt, userMessage, sessionID string) (<-chan ai.StreamChunk, <-chan error, <-chan string) {
	in, errc, sid := q.Provider.Query(ctx, systemPrompt, userMessage, sessionID)
	out := make(chan ai.StreamChunk, 1)
	out <- ai.StreamChunk{Text: ai.SandboxlessNotice + "\n\n"}
	go func() {
		defer close(out)
		for c := range in {
			select {
			case out <- c:
			case <-ctx.Done():
				// The reader is gone: drain the run's own channel so it ends.
				for range in {
				}
				return
			}
		}
	}()
	return out, errc, sid
}

func (q sandboxlessQuerier) QuerySync(ctx context.Context, systemPrompt, userMessage, sessionID string) (string, *ai.Usage, error) {
	text, u, err := q.Provider.QuerySync(ctx, systemPrompt, userMessage, sessionID)
	if err != nil {
		return text, u, err
	}
	return ai.SandboxlessNotice + "\n\n" + text, u, nil
}
