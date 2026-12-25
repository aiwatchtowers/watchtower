package agentlog

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// AnalyticsPuller is a harness module whose conversations are not files on
// disk: it exports each one from the agent and maps it (spec
// 2026-12-13-opencode-harness-design, Analytics). Scan asks every registered
// module that has these methods; a module read from files has none of them.
type AnalyticsPuller interface {
	// SessionsToImport picks the conversations that have something to read:
	// idle ones whose idle is newer than the cursor's idle_at, and ones that
	// ended or were replaced since. One that waits only for a sub-agent still
	// at work (the cursor's waiting_at) is left alone for a while. live says
	// whether a row's program runs now; it is asked only when the answer
	// matters.
	SessionsToImport(rows []db.AgentConversation, cursors map[string]agentlogdb.AgentLogCursor, now time.Time, live func(rowID int64) bool) []ImportCandidate
	// Import exports one conversation, with the sub-agent conversations it
	// started, and maps what comes after their cursors. It opens no
	// transaction and writes nothing. Its errors are shown: they name no path
	// and none of the agent's output.
	Import(ctx context.Context, r ImportRequest) (*ImportResult, error)
}

// ImportCandidate is one conversation to read. Stamp is what its cursor's
// idle_at becomes when everything up to that moment is stored: the state time
// the choice was made on, never the time of the import, so an idle that comes
// while the export runs is newer and is read next.
type ImportCandidate struct {
	SessionID string
	RowID     int64
	Stamp     time.Time
	RunSince  time.Time // start of the row's last run; zero when unknown
}

// ImportRequest is one conversation to import.
type ImportRequest struct {
	ImportCandidate
	Env     harness.Env
	Main    *db.DB                               // watchtower.db, read only
	Cursors map[string]agentlogdb.AgentLogCursor // the workbench's cursors of the agent, by conversation id
	Folder  string                               // the workbench folder tool targets are relative to
	// Owns says whether a conversation that ran in dir belongs to the
	// workbench (AGENTLOG-04).
	Owns func(dir string) bool
	// Ended says whether the conversation's program no longer runs, so what is
	// unfinished stays unfinished.
	Ended func() bool
	// Stop says the scan is out of time; Import asks it between exports, never
	// during one.
	Stop func() bool
	Now  func() time.Time
	// MaxRows bounds one ImportedConversation, which is one transaction; 0 is
	// no bound. A single message with more rows is still stored whole.
	MaxRows int
}

// ImportResult is what one Import read.
type ImportResult struct {
	// Conversations are in the order to store: a sub-agent before the
	// conversation that started it, which comes last. A long one is several
	// in a row, cut between messages, each with its own cursor; only the last
	// of them moves idle_at.
	Conversations []ImportedConversation
	Unknown       map[string]int // message types the module does not know
	// Failures are the sub-agents whose export failed; what else was read is
	// still in Conversations.
	Failures   []ImportFailure
	Incomplete bool // Stop held back a sub-agent
}

// ImportFailure is one sub-agent conversation that could not be read.
type ImportFailure struct {
	SessionID string
	Err       error
}

// ImportedConversation is one conversation's rows and where its cursor goes.
// Next has the conversation's id, its last message, idle_at and waiting_at;
// Scan fills the rest. A batch without rows only moves the cursor.
type ImportedConversation struct {
	Next  agentlogdb.AgentLogCursor
	Batch agentlogdb.AgentLogBatch
}

// The definite answers of an Import: the conversation is not looked at again
// until its state is newer. Any other error is a passing failure.
var (
	ErrNoSuchSession = errors.New("no such session")
	ErrForeignFolder = errors.New("the session ran outside the workbench")
)

// pulledFailure is codexFailure for a pulled conversation: the agent, the
// conversation id and the error class, never a path or the agent's output.
type pulledFailure struct {
	agent, session string
	err            error
}

func (e *pulledFailure) Error() string {
	return "importing " + e.agent + " session " + e.session + ": " + failureClass(e.err)
}

func (e *pulledFailure) Unwrap() error { return e.err }

// pulledScan is one Scan's step over the modules whose conversations are
// pulled.
type pulledScan struct {
	st             store
	wb             *db.Workbench
	folders, roots []string
	stop           func() bool
	o              Options
	res            *Result

	live      map[int64]bool // the rows whose program runs; nil: not known, so any may
	liveAsked bool
}

// run imports what each module says is new, the conversations tried least
// recently first, so one that always fails never holds the others back. Every
// module gets at least one import per scan, also when the files before it used
// the budget up: a long backfill of one agent never stops another's.
func (p *pulledScan) run(ctx context.Context) error {
	for _, h := range harness.With[AnalyticsPuller]() {
		if ctx.Err() != nil {
			p.res.Incomplete = true
			return nil //nolint:nilerr // a stopped scan is incomplete, not failed
		}
		if err := p.module(ctx, h); err != nil {
			return err
		}
	}
	return nil
}

func (p *pulledScan) module(ctx context.Context, h harness.Harness) error {
	agent := string(h.ID())
	rows, err := p.st.main.WorkbenchAgentConversations(p.wb.ID, agent)
	if err != nil || len(rows) == 0 {
		return err
	}
	cursors, err := p.st.al.AgentLogCursors(agent, p.wb.FolderPath)
	if err != nil {
		return err
	}
	puller, _ := harness.As[AnalyticsPuller](h)
	live := func(rowID int64) bool { return p.isLive(ctx, rowID) }
	todo := puller.SessionsToImport(rows, cursors, p.o.Now(), live)
	sort.SliceStable(todo, func(i, j int) bool {
		return cursors[todo[i].SessionID].ImportedAt < cursors[todo[j].SessionID].ImportedAt
	})
	for i, c := range todo {
		if ctx.Err() != nil || (i > 0 && p.stop()) {
			p.res.Incomplete = true
			break
		}
		if err := p.conversation(ctx, puller, agent, c, cursors); err != nil {
			return err
		}
	}
	return p.countSessions(agent, rows)
}

// conversation imports one candidate. Only a failure of agentlog.db's own
// bookkeeping is returned; everything else is counted and the scan goes on.
func (p *pulledScan) conversation(ctx context.Context, puller AnalyticsPuller, agent string, c ImportCandidate,
	cursors map[string]agentlogdb.AgentLogCursor) error {
	owns, err := p.owns(c.SessionID)
	if err != nil {
		return err
	}
	got, err := puller.Import(ctx, ImportRequest{ImportCandidate: c, Env: p.o.Env, Main: p.st.main, Cursors: cursors,
		Folder: p.wb.FolderPath, Owns: owns, Ended: func() bool { return !p.isLive(ctx, c.RowID) },
		Stop: p.stop, Now: p.o.Now, MaxRows: batchRows})
	if ctx.Err() != nil {
		p.res.Incomplete = true
		return nil //nolint:nilerr // the scan was stopped, the conversation did not fail
	}
	if errors.Is(err, ErrNoSuchSession) || errors.Is(err, ErrForeignFolder) {
		next := agentlogdb.AgentLogCursor{SessionID: c.SessionID, LastMessageID: cursors[c.SessionID].LastMessageID,
			IdleAt: agentlogdb.CursorStamp(c.Stamp)}
		got, err = &ImportResult{Conversations: []ImportedConversation{{Next: next}}}, nil
	}
	if err != nil {
		p.res.fail(&pulledFailure{agent: agent, session: c.SessionID, err: err})
		return p.touch(agent, c.SessionID, cursors)
	}
	for _, f := range got.Failures {
		p.res.fail(&pulledFailure{agent: agent, session: f.SessionID, err: f.Err})
		if err := p.touch(agent, f.SessionID, cursors); err != nil {
			return err
		}
	}
	p.res.Incomplete = p.res.Incomplete || got.Incomplete
	for kind, n := range got.Unknown {
		p.res.UnknownRecords[agent+":"+safeKind(kind)] += n
	}
	for _, conv := range got.Conversations {
		if ctx.Err() != nil {
			p.res.Incomplete = true
			return nil //nolint:nilerr // what is stored stands, the next scan goes on from it
		}
		stored, err := p.apply(agent, c, conv, cursors)
		if err != nil {
			p.res.fail(&pulledFailure{agent: agent, session: conv.Next.SessionID, err: err})
			return p.touch(agent, c.SessionID, cursors)
		}
		if !stored {
			return nil // another scan read it meanwhile: its rows and its cursor stand
		}
	}
	return nil
}

// touch records a failed attempt.
func (p *pulledScan) touch(agent, session string, cursors map[string]agentlogdb.AgentLogCursor) error {
	at := agentlogdb.CursorStamp(p.o.Now())
	if err := p.st.al.TouchAgentLogCursor(agent, session, p.wb.FolderPath, at); err != nil {
		return err
	}
	c := cursors[session]
	c.Agent, c.SessionID, c.Folder, c.ImportedAt, c.WaitingAt = agent, session, p.wb.FolderPath, at, ""
	c.Revision++
	cursors[session] = c
	return nil
}

// apply stores one conversation's rows together with its cursor.
func (p *pulledScan) apply(agent string, c ImportCandidate, conv ImportedConversation, cursors map[string]agentlogdb.AgentLogCursor) (bool, error) {
	next, old := conv.Next, cursors[conv.Next.SessionID]
	next.Agent, next.Folder, next.ImportedAt = agent, p.wb.FolderPath, agentlogdb.CursorStamp(p.o.Now())
	next.Revision = old.Revision + 1
	for i := range conv.Batch.Sessions {
		s := &conv.Batch.Sessions[i]
		s.Agent, s.FolderPath, s.ProjectID, s.TerminalSessionID = agent, p.wb.FolderPath, &p.wb.ID, &c.RowID
	}
	stored, err := p.st.al.ApplyPulledBatch(conv.Batch, old, next)
	if err != nil || !stored {
		return false, err
	}
	cursors[next.SessionID] = next
	p.res.EventsWritten += len(conv.Batch.Events)
	return true, nil
}

// owns is ownsSession for a pulled conversation: a stored one stays with the
// folder it was matched to, a new one is matched by the folder it ran in.
func (p *pulledScan) owns(session string) (func(dir string) bool, error) {
	stored, ok, err := p.st.al.AgentLogSessionFolder(session)
	if err != nil {
		return nil, err
	}
	return func(dir string) bool {
		if ok {
			return equalFold(stored, p.wb.FolderPath)
		}
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			dir = r
		}
		return dir != "" && OwnerFolder(dir, p.folders, p.wb.FolderPath, p.roots) != ""
	}, nil
}

// liveRowsTimeout bounds the question to the session host, which answers from
// memory: one that takes the connection and stays silent must not stop the
// daemon's phase.
const liveRowsTimeout = 10 * time.Second

// boundLiveRows is a variable so that a test need not wait for the timeout.
var boundLiveRows = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, liveRowsTimeout)
}

// isLive asks the session host once per scan. When it cannot say, or not in
// time, every row counts as running: nothing is taken for ended by mistake.
func (p *pulledScan) isLive(ctx context.Context, rowID int64) bool {
	if !p.liveAsked && p.o.LiveRows != nil {
		asking, cancel := boundLiveRows(ctx)
		live, err := p.o.LiveRows(asking)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			p.res.fail(errLiveRows)
		case err == nil && live == nil:
			live = map[int64]bool{}
		}
		p.live = live
	}
	p.liveAsked = true
	return p.live == nil || p.live[rowID]
}

// errLiveRows carries no cause: the host's error names its socket's path.
var errLiveRows = errors.New("the session host does not say which sessions run")

// countSessions adds the conversations stored for this workbench.
func (p *pulledScan) countSessions(agent string, rows []db.AgentConversation) error {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.SessionID
	}
	folders, err := p.st.al.AgentLogSessionFolders(agent, ids)
	if err != nil {
		return err
	}
	for _, r := range rows {
		folder, ok := folders[r.SessionID]
		delete(folders, r.SessionID) // a conversation of two rows counts once
		if ok && equalFold(folder, p.wb.FolderPath) {
			p.res.Sessions++
		}
	}
	return nil
}

var kindRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// safeKind is a record type as the result may name it: the agent wrote it.
func safeKind(kind string) string {
	if kindRe.MatchString(kind) {
		return kind
	}
	return "other"
}
