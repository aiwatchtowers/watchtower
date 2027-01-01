package cmd

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/agentkind"
	"watchtower/internal/automations"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/connectmcp"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/fsutil"
	internalmcp "watchtower/internal/mcp"
	"watchtower/internal/orchestrator"
	"watchtower/internal/skills"
	"watchtower/internal/tools"
)

var mcpCmd = &cobra.Command{
	Use:   "mcp",
	Short: "Run a read-only MCP server exposing Watchtower data over stdio",
	Long: `Run a Model Context Protocol (MCP) server over stdio.

The server exposes Watchtower's product data (targets, briefings, digests,
people, tracks, calendar, Jira) as read-only tools so any MCP client
(Claude Code, Cursor, Codex, ...) can use it for work context.

Add it to Claude Code with:
  claude mcp add watchtower -- watchtower mcp

With --workbench N the server is bound to one Watchtower workbench: its
workbench tools (board, documents, comments) apply directly to that workbench
only, and nothing else becomes writable. 'watchtower integrate claude-code
--workbench N' registers this mode in the workbench folder; never register it
by hand for an unrelated client.

With --targets the server is for an agent managing the owner's personal
targets: the read tools above plus create_personal_targets,
update_personal_target, delete_personal_target and get_action. Each change
is only a proposal: it waits in the Inbox for the owner's Approve, and the
server writes nothing else. 'watchtower integrate claude-code' registers it
as watchtower-targets.

--connect <service> is the Watchtower app's connect assistant: it mounts only
that service's connect tools and works only inside a connect run the app
started.

--read-folder <path> adds folder_list, folder_search and folder_read for one
folder's files to the plain read tools; with --folder-only it serves those
three alone and needs no Watchtower config or database. A coding agent that
Watchtower starts gets its folder this way.`,
	PersistentPreRunE: mcpPreRun,
	RunE:              runMCP,
}

// mcpPreRun refuses a pre-rename registration (`mcp --project N`) before any
// config or schema work, so a broken or stale config can neither hide the
// Repair line nor be rewritten on the way to the refusal: no session is bound
// or served, and Claude Code shows the server failed with that line (ask
// #312). Any other mcp run gets the root's ensureSchemaFormat — cobra runs
// only the CLOSEST PersistentPreRunE (EnableTraverseRunHooks is unset), so
// declaring this one replaces the root's unless it calls it.
//
// The folder mode's flag check comes first: it refuses every other mode's
// flag by name, those two included.
func mcpPreRun(cmd *cobra.Command, args []string) error {
	if mcpFolderMode(cmd) {
		if err := checkMCPFolderFlags(cmd); err != nil {
			return err
		}
		if mcpFlagFolderOnly {
			return nil // reads no config, opens no database
		}
	}
	if cmd.Flags().Changed("project") {
		return errors.New(preRenameSetupLine(preRenameWorkbenchID([]string{"--project", mcpFlagPreRename})))
	}
	if cmd.Flags().Changed("connect") {
		// The connect mode opens no database and reads no config: no
		// schema hook either.
		return checkMCPConnectFlags(cmd)
	}
	return ensureSchemaFormat(cmd, args)
}

// checkMCPConnectFlags refuses every mcp flag next to --connect but
// --db-path, which both mount paths (ai.ChatMCPConfig,
// codex.WatchtowerServerTOML) append and the connect mode ignores.
func checkMCPConnectFlags(cmd *cobra.Command) error {
	if strings.TrimSpace(mcpFlagConnect) == "" {
		return errors.New("--connect needs a service")
	}
	var others []string
	cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && f.Name != "connect" && f.Name != "db-path" {
			others = append(others, "--"+f.Name)
		}
	})
	if len(others) > 0 {
		return fmt.Errorf("--connect runs alone: drop %s", strings.Join(others, ", "))
	}
	return nil
}

// runMCPConnect is `watchtower mcp --connect <service>` (agent connect spec
// §5.3): the connect tools of the service's playbooks, each call forwarded
// to the Desktop's run socket. The socket and the run token come from the
// environment (connectwire.SocketEnv, TokenEnv), never argv. No database is
// opened.
func runMCPConnect(ctx context.Context, service string, getenv func(string) string) error {
	pbs, err := connectplay.ForService(service, "")
	if err != nil {
		return fmt.Errorf("--connect: %w", err)
	}
	socket, token := getenv(connectwire.SocketEnv), getenv(connectwire.TokenEnv)
	if socket == "" || token == "" {
		return fmt.Errorf("--connect runs only inside a Watchtower connect run (%s and %s must be set)", connectwire.SocketEnv, connectwire.TokenEnv)
	}
	client, err := connectwire.Dial(ctx, socket, token, service)
	if err != nil {
		return fmt.Errorf("--connect %s: %w", service, err)
	}
	defer func() { _ = client.Close() }()
	return connectmcp.NewServer(client, pbs).ServeStdio(ctx)
}

var (
	mcpFlagDBPath       string
	mcpFlagChat         bool
	mcpFlagSurface      string
	mcpFlagConversation int64
	mcpFlagTurn         string
	mcpFlagTurnFile     string
	mcpFlagContextType  string
	mcpFlagContextID    string
	mcpFlagChatProject  int64
	// mcpFlagChatWorkbench is `--chat-workbench N`: the workbench a chat with
	// no context names (the "New automation" chat's), the hint of
	// tools.ResolveChatWorkbench.
	mcpFlagChatWorkbench int64
	// mcpFlagChatBrowser is `--chat-browser`: the chat is the big one and
	// Claude's, which has the shell `watchtower browser` runs in
	// (claudeSessionOptions). Any other chat is not offered the tool.
	mcpFlagChatBrowser bool
	mcpFlagWorkbench   int64
	mcpFlagAgent       string
	// mcpFlagAutomationRun / mcpFlagAutomationTools bind `--chat --surface
	// automation` to one automation run's agent() call and the tools it asked
	// for (mcpAutomationOptions).
	mcpFlagAutomationRun   int64
	mcpFlagAutomationTools []string
	// mcpFlagAutomationReadyFile is touched once the automation server
	// accepted its binding and serves (the agent() runner's startup record).
	mcpFlagAutomationReadyFile string
	// mcpFlagReadyFile is created once a client has the server
	// (internalmcp.WithReadyFile), in any database mode and in the folder
	// mode. Unlike the one above it proves the MCP handshake, not only an
	// accepted start.
	mcpFlagReadyFile string
	// mcpFlagConnect is `--connect <service>`: the connect assistant's
	// tools only (runMCPConnect).
	mcpFlagConnect string
	// mcpFlagTargets is `--targets`: the plain read tools plus the personal
	// target proposals (mcpTargetsOptions).
	mcpFlagTargets bool
)

func init() {
	rootCmd.AddCommand(mcpCmd)
	mcpCmd.Flags().StringVar(&mcpFlagDBPath, "db-path", "", "SQLite database path (overrides the workspace default)")
	mcpCmd.Flags().BoolVar(&mcpFlagChat, "chat", false, "assistant chat mode: mount write tools as proposals (never for external clients)")
	mcpCmd.Flags().StringVar(&mcpFlagSurface, "surface", "main", "chat surface for --chat: "+strings.Join(tools.ChatSurfaces(), "|")+"|automation")
	mcpCmd.Flags().Int64Var(&mcpFlagConversation, "conversation", 0, "chat conversation id for --chat")
	mcpCmd.Flags().StringVar(&mcpFlagTurn, "turn", "", "turn id for --chat (proposals attach to it)")
	mcpCmd.Flags().StringVar(&mcpFlagTurnFile, "turn-file", "", "file holding the running turn id for --chat (a warm ai session); mutually exclusive with --turn")
	mcpCmd.Flags().StringVar(&mcpFlagContextType, "context-type", "", "chat context type for --chat (e.g. target)")
	mcpCmd.Flags().StringVar(&mcpFlagContextID, "context-id", "", "chat context id for --chat")
	mcpCmd.Flags().Int64Var(&mcpFlagChatProject, "chat-project", 0, "chat project for --chat: search_knowledge prefers its pinned sources")
	mcpCmd.Flags().Int64Var(&mcpFlagChatWorkbench, chatWorkbenchFlag, 0, "workbench for --chat when the chat's context names none (the New automation chat's): its workbench tools act there")
	mcpCmd.Flags().BoolVar(&mcpFlagChatBrowser, "chat-browser", false, "offer browser_request to --chat's big chat: --surface main without --context-type (a Claude chat)")
	mcpCmd.Flags().Int64Var(&mcpFlagAutomationRun, "automation-run", 0, "--surface automation: the running automation run whose agent() child this server serves")
	mcpCmd.Flags().StringVar(&mcpFlagAutomationReadyFile, "automation-ready-file", "", "--surface automation: a file created once the server accepted the run's binding and serves")
	mcpCmd.Flags().StringVar(&mcpFlagReadyFile, "ready-file", "", "a file created once an MCP client has finished the handshake with this server")
	mcpCmd.Flags().StringSliceVar(&mcpFlagAutomationTools, "automation-tools", nil, "--surface automation: the tools the agent() call asked for (comma-separated)")
	mcpCmd.Flags().StringVar(&mcpFlagAgent, "agent", "", "workbench mode: the coding agent of the session ("+agentkind.LaunchChoices("|")+"); labels its comments when no terminal session names it")
	mcpCmd.Flags().StringVar(&mcpFlagConnect, "connect", "", "connect assistant mode: only the connect tools of this service's playbooks, forwarded to the Watchtower app's connect run (never for external clients)")
	mcpCmd.Flags().BoolVar(&mcpFlagTargets, "targets", false, "personal targets mode: the read tools plus proposals to create, change or delete the owner's personal targets, each waiting for the owner's Approve (installed by 'integrate claude-code')")
	mcpCmd.Flags().Int64Var(&mcpFlagWorkbench, workbenchFlag, 0, "workbench mode: bind to workbench N and apply its workbench tools directly (installed by 'integrate claude-code --workbench N')")
}

// mcpTurnBinding resolves the turn a chat-mode proposal attaches to: a fixed
// --turn (one-shot `ai query`) or a --turn-file read at propose time (a warm
// `ai session`). Exactly one may be given, and only in chat mode.
func mcpTurnBinding(chatMode bool, turn, turnFile string) (string, func() string, error) {
	if turnFile == "" {
		return turn, nil, nil
	}
	if !chatMode {
		return "", nil, errors.New("--turn-file requires --chat")
	}
	if turn != "" {
		return "", nil, errors.New("--turn and --turn-file are mutually exclusive")
	}
	return "", chat.TurnFileReader(turnFile), nil
}

// mcpModeOptions sets up project mode, chat mode (the write-tool registry),
// targets mode (the personal target proposals) or dev mode (the read-only
// fence) on the opened database.
func mcpModeOptions(cfg *config.Config, database *db.DB, turn string, turnFunc func() string) ([]internalmcp.ServerOption, error) {
	if err := checkMCPModeFlags(); err != nil {
		return nil, err
	}
	if mcpFlagWorkbench == 0 && !mcpFlagChat && !mcpFlagTargets {
		// The MCP surface is read-only; enforce it at the connection level so even
		// a buggy handler cannot write. Must run after Open (migrations need writes).
		if err := database.SetReadOnly(); err != nil {
			return nil, fmt.Errorf("enforcing read-only: %w", err)
		}
		return nil, nil
	}
	// The writable modes record owner-facing rows (a proposal, a board
	// write); give them the owner-click lock budget.
	if err := database.SetBusyTimeout(ownerWriteBusyTimeout); err != nil {
		return nil, err
	}
	if mcpFlagWorkbench != 0 {
		return mcpWorkbenchOptions(cfg, database, mcpFlagWorkbench)
	}
	if mcpFlagTargets {
		return mcpTargetsOptions(cfg, database)
	}
	// Chat mode: the connection stays writable ONLY so the registry can
	// record proposals (agent_actions) — the tools themselves still never
	// write domain data on propose (AGENT-01). Dev mode above keeps the
	// query_only fence (AGENT-02 / DEV-01).
	return mcpChatOptions(cfg, database, turn, turnFunc)
}

// checkMCPModeFlags refuses the flag combinations no mode accepts, before
// anything touches the database.
// checkChatWorkbenchFlag refuses a negative --chat-workbench: 0 is none,
// anything else a workbench id (mcp, ai query and ai session alike).
func checkChatWorkbenchFlag(id int64) error {
	if id < 0 {
		return fmt.Errorf("--%s must be a workbench id, got %d", chatWorkbenchFlag, id)
	}
	return nil
}

func checkMCPModeFlags() error {
	if err := checkMCPTargetsFlags(); err != nil {
		return err
	}
	if mcpFlagChatProject != 0 && !mcpFlagChat {
		return errors.New("--chat-project requires --chat")
	}
	if mcpFlagChatWorkbench != 0 && !mcpFlagChat {
		return errors.New("--" + chatWorkbenchFlag + " requires --chat")
	}
	if mcpFlagChatBrowser && !mcpFlagChat {
		return errors.New("--chat-browser requires --chat")
	}
	if err := checkChatWorkbenchFlag(mcpFlagChatWorkbench); err != nil {
		return err
	}
	if err := checkMCPAutomationFlags(); err != nil {
		return err
	}
	if mcpFlagAgent != "" && mcpFlagWorkbench == 0 {
		return errors.New("--agent requires --workbench")
	}
	if mcpFlagChatProject < 0 {
		return fmt.Errorf("--chat-project must be a chat project id, got %d", mcpFlagChatProject)
	}
	return nil
}

// checkMCPAutomationFlags refuses the automation flags outside `--chat
// --surface automation`.
func checkMCPAutomationFlags() error {
	if mcpFlagWorkbench != 0 && (mcpFlagSurface == tools.AutomationSurface || mcpFlagAutomationRun != 0 || mcpFlagAutomationTools != nil || mcpFlagAutomationReadyFile != "") {
		// Never a workbench DirectApply server for an automation's agent.
		return errors.New("--workbench and the automation flags (--surface automation, --automation-run, --automation-tools, --automation-ready-file) are mutually exclusive")
	}
	if mcpFlagAutomationReadyFile != "" && (!mcpFlagChat || mcpFlagSurface != tools.AutomationSurface) {
		return errors.New("--automation-ready-file requires --chat --surface automation")
	}
	if (mcpFlagAutomationRun != 0 || mcpFlagAutomationTools != nil) && !mcpFlagChat {
		return errors.New("--automation-run and --automation-tools require --chat --surface automation")
	}
	return nil
}

// checkMCPTargetsFlags refuses every mode flag next to --targets: the mode
// binds itself (mcpTargetsBinding) and takes no chat, workbench or
// automation binding. --connect refuses it on its own (checkMCPConnectFlags).
func checkMCPTargetsFlags() error {
	if !mcpFlagTargets {
		return nil
	}
	var others []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{"--chat", mcpFlagChat},
		{"--" + workbenchFlag, mcpFlagWorkbench != 0},
		{"--surface", mcpFlagSurface != "main"},
		{"--conversation", mcpFlagConversation != 0},
		{"--turn", mcpFlagTurn != ""},
		{"--turn-file", mcpFlagTurnFile != ""},
		{"--context-type", mcpFlagContextType != ""},
		{"--context-id", mcpFlagContextID != ""},
		{"--chat-project", mcpFlagChatProject != 0},
		{"--" + chatWorkbenchFlag, mcpFlagChatWorkbench != 0},
		{"--chat-browser", mcpFlagChatBrowser},
		{"--agent", mcpFlagAgent != ""},
		{"--automation-run", mcpFlagAutomationRun != 0},
		{"--automation-tools", mcpFlagAutomationTools != nil},
		{"--automation-ready-file", mcpFlagAutomationReadyFile != ""},
	} {
		if f.set {
			others = append(others, f.name)
		}
	}
	if len(others) > 0 {
		return fmt.Errorf("--targets runs alone: drop %s", strings.Join(others, ", "))
	}
	return nil
}

// targetsContextType is the context of every `mcp --targets` proposal; its
// context id is the server's connection id (mcpTargetsBinding).
const targetsContextType = tools.TargetsContextType

// mcpTargetsOptions is `watchtower mcp --targets` (spec
// 2026-12-20-personal-target-hierarchy, ask #1308): the connection stays
// writable ONLY so the registry can record agent_actions proposals of the
// three personal target tools, which are AlwaysAsk — every change waits for
// the owner's Approve and the tools write no target on propose. It mounts
// exactly the plain surface's read tools, those three tools and get_action
// (tools.TargetsModeTool); the registry's other tools are never listed nor
// callable.
func mcpTargetsOptions(cfg *config.Config, database *db.DB) ([]internalmcp.ServerOption, error) {
	binding, err := mcpTargetsBinding()
	if err != nil {
		return nil, err
	}
	return []internalmcp.ServerOption{
		internalmcp.WithRegistry(buildToolRegistry(cfg, database), binding),
		// Asked per tool at mount time: the memory and skill tools join the
		// registry inside NewServer, after these options are built.
		internalmcp.WithToolFilter(tools.TargetsModeTool),
	}, nil
}

// mcpTargetsBinding binds one `mcp --targets` process: the targets surface,
// no conversation, and a random connection id as the context id, so the
// Inbox groups one agent's proposals under one Approve all (ask #1311). A
// restarted agent is a new process and so a new group. The MCP client's name
// is filled per call from the connection's `initialize`.
func mcpTargetsBinding() (tools.Binding, error) {
	id, err := newConnectionID()
	if err != nil {
		return tools.Binding{}, fmt.Errorf("making the --targets connection id: %w", err)
	}
	return tools.Binding{Surface: tools.TargetsSurface, ContextType: targetsContextType, ContextID: id}, nil
}

// newConnectionID is a random (version 4) UUID.
func newConnectionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// mcpChatOptions is `watchtower mcp --chat`: the write-tool registry bound to
// the chat surface, conversation, turn and context the flags name.
func mcpChatOptions(cfg *config.Config, database *db.DB, turn string, turnFunc func() string) ([]internalmcp.ServerOption, error) {
	if mcpFlagSurface == tools.AutomationSurface || mcpFlagAutomationRun != 0 || mcpFlagAutomationTools != nil {
		return mcpAutomationOptions(cfg, database)
	}
	checkinGateRuns = func(ctx context.Context) (map[int64]time.Time, error) { return checkinRunStarts(ctx, cfg) }
	binding, err := checkedChatBinding(database, turn, turnFunc)
	if err != nil {
		return nil, err
	}
	browser := mcpFlagChatBrowser && agentbrowser.BigChat(binding.Surface, binding.ContextType)
	return []internalmcp.ServerOption{internalmcp.WithRegistry(buildToolRegistryFor(cfg, database, browser), binding)}, nil
}

// checkedChatBinding is the chat binding the flags name, checked against the
// stored conversation, with the goal chat turn's write gate.
func checkedChatBinding(database *db.DB, turn string, turnFunc func() string) (tools.Binding, error) {
	binding, err := mcpChatBinding(turn, turnFunc)
	if err != nil {
		return tools.Binding{}, err
	}
	if err := checkNarrowContext(database, binding.Surface, binding.ConversationID, binding.ContextID); err != nil {
		return tools.Binding{}, err
	}
	switch binding.Surface {
	case tools.SurfaceWatchman:
		// A goal chat's tools write inside the owner's running turn and by
		// its access (spec
		// 2026-12-13-watchman-chat-session-control §4; its three watchman_*
		// tools too since ask #2543). A turn that fails the checks still
		// mounts its tools, which then only read.
		origin, grants := "", ""
		if access, err := checkTurnBinding(database, binding.Surface, binding.ConversationID, turn, os.Getenv); err != nil {
			fmt.Fprintf(mcpStderr, "watchtower: %v; this turn's session tools only read\n", err)
		} else {
			origin, grants = ownerTurnOrigin(database, binding.ConversationID, turn, access), access.Grants
		}
		access := orchestrator.ParseAccess(origin, grants)
		if access.Origin == orchestrator.OriginWatchman {
			access.StartTurn = startTurnWrites(database, binding.ContextID)
		}
		binding.TurnGate = orchestrator.WatchmanTurnGate(access)
		if access.Origin == orchestrator.OriginWatchman {
			// A check-in acts inside its bounds (spec
			// 2026-12-29-watchman-manager §2.2): its list and budget (read
			// again as each write's row is inserted), some tools as cards,
			// no knowledge reads, armed sessions only, none with an
			// owner's line its prompt does not show.
			owner := checkinOwner(database, binding.ConversationID, turn, grants)
			binding.TurnGate = orchestrator.CheckinGate(access, database, binding.ConversationID, turn, owner)
			binding.SessionGate = owner.SessionGate(database)
			binding.AdmitTx = orchestrator.CheckinAdmit(binding.ConversationID, turn)
			binding.CardOnly, binding.ReadGate = orchestrator.CheckinCardOnly(access), orchestrator.CheckinReadGate(access)
			binding.Unattended = true
			binding.StartTurn = startTurnMovesGroups(database, binding.ContextID)
		}
		surface, conversation := binding.Surface, binding.ConversationID
		binding.TurnRunning = func() error {
			if _, err := checkTurnBinding(database, surface, conversation, turn, os.Getenv); err != nil {
				return err
			}
			return checkTurnHoldsLock(database, conversation, turn)
		}
	}
	binding.WorkbenchIDFunc = chatWorkbenchFunc(database, binding.ContextType, binding.ContextID, mcpFlagChatWorkbench)
	return binding, nil
}

// startTurnMovesGroups reports whether a check-in of goal (its context id) is
// the goal's start turn, which moves a clean group of tasks under the goal with
// no card (tools.Binding.StartTurn). Unlike startTurnWrites it stays yes once
// the goal was rewritten. An unreadable answer is no: the move then files a
// card.
func startTurnMovesGroups(database *db.DB, goal string) bool {
	id, err := strconv.ParseInt(goal, 10, 64)
	if err != nil {
		return false
	}
	pending, err := database.WatchmanStartPending(context.Background(), id)
	if err != nil {
		fmt.Fprintf(mcpStderr, "watchtower: goal %d: whether this is its start turn is not known (%s); a group of tasks moves with a card\n",
			id, diagnostics.ErrorClass(err.Error()))
		return false
	}
	return pending
}

// startTurnWrites reports whether a check-in of goal (its context id) may
// write the goal at once: it is the start turn and none wrote it before. An
// unreadable answer is no: the write then files a card.
func startTurnWrites(database *db.DB, goal string) bool {
	id, err := strconv.ParseInt(goal, 10, 64)
	if err != nil {
		return false
	}
	pending, err := database.WatchmanStartPending(context.Background(), id)
	if err == nil && pending {
		pending, err = db.WatchmanStartMayWriteGoal(context.Background(), database, id)
	}
	if err != nil {
		fmt.Fprintf(mcpStderr, "watchtower: goal %d: whether this is its start turn is not known (%s); a new goal is filed as a card\n",
			id, diagnostics.ErrorClass(err.Error()))
		return false
	}
	return pending
}

// ownerTurnOrigin is the origin a checked owner turn writes with: the
// access stored with its key (a phone turn's grants; a phone turn sent over
// ten minutes before its turn was composed reads only — the clock its
// prompt was composed on), never the environment. An unreadable time reads
// only, with one diagnostic line.
func ownerTurnOrigin(database *db.DB, conversation int64, turn string, access db.OrchestratorTurnAccess) string {
	switch at, found, err := db.OrchestratorTurnRecordedAt(database, conversation, turn); {
	case err != nil:
		fmt.Fprintf(mcpStderr, "watchtower: reading when turn %s was composed: %v; this turn only reads\n", turn, err)
	case !found:
		fmt.Fprintf(mcpStderr, "watchtower: turn %s has no recorded compose time; this turn only reads\n", turn)
	default:
		return orchestrator.TurnOrigin(access.Origin, access.SentAt, at)
	}
	return ""
}

// chatWorkbenchFlag is the chat workbench hint's flag on `mcp --chat`, `ai
// query` and `ai session`.
const chatWorkbenchFlag = "chat-workbench"

// chatWorkbenchFunc is a chat binding's Binding.WorkbenchIDFunc: the
// workbench the chat's context (or, with none, hint) names, re-read on every
// registry call, so a workbench deleted mid-chat stops binding the next call
// and the chat keeps its other tools. A failed read is an error, which fails
// the call (Binding.WorkbenchIDFunc): never an unbound chat by accident.
func chatWorkbenchFunc(database *db.DB, contextType, contextID string, hint int64) func() (int64, error) {
	return func() (int64, error) {
		return tools.ResolveChatWorkbench(context.Background(), database, contextType, contextID, hint)
	}
}

// mcpChatBinding is the binding `mcp --chat` gives one of
// tools.ChatSurfaces: bound to the chat's conversation (so READ-01's session
// key is conversation:<id>), never DirectApply, so a write tool only files a
// proposal the owner presses.
func mcpChatBinding(turn string, turnFunc func() string) (tools.Binding, error) {
	if !tools.KnownChatSurface(mcpFlagSurface) {
		return tools.Binding{}, fmt.Errorf("--surface must be one of %s (or %s for an automation run's agent)",
			strings.Join(tools.ChatSurfaces(), ", "), tools.AutomationSurface)
	}
	if mcpFlagContextType == tools.AutomationContextType {
		// Only the automations executor binds a run (Binding.AutomationRunID);
		// a chat must not record rows that read as a run's proposals.
		return tools.Binding{}, fmt.Errorf("--context-type %s is reserved for automation runs", tools.AutomationContextType)
	}
	if mcpFlagContextType == tools.TargetsContextType {
		// Only `mcp --targets` binds it (mcpTargetsBinding): a chat's rows
		// under it would read as one agent's Approve all group (AGENT-08).
		return tools.Binding{}, fmt.Errorf("--context-type %s is reserved for `watchtower mcp --targets`", tools.TargetsContextType)
	}
	b := tools.Binding{
		Surface: mcpFlagSurface, ConversationID: mcpFlagConversation, TurnID: turn, TurnIDFunc: turnFunc,
		ContextType: mcpFlagContextType, ContextID: mcpFlagContextID, ChatProjectID: mcpFlagChatProject,
	}
	if err := checkComposedBinding(mcpFlagSurface, mcpFlagConversation, mcpFlagContextType); err != nil {
		return tools.Binding{}, err
	}
	return b, nil
}

// composedSurface is the composed chat that owns a tool surface, with its
// context type; ok is false for the surface of no composed chat.
func composedSurface(surface string) (contextType string, kind composeKind, ok bool) {
	for contextType, kind := range composeKinds {
		if kind.Surface == surface {
			return contextType, kind, true
		}
	}
	return "", composeKind{}, false
}

// checkComposedBinding is what a composed chat (the Inbox's Tune chat, the
// Watchman chat) must name on its surface: its conversation and its context
// type. `ai query` checks it too, so a turn missing either fails before the
// provider starts instead of running without its MCP child. Other surfaces
// pass.
func checkComposedBinding(surface string, conversation int64, contextType string) error {
	want, _, ok := composedSurface(surface)
	if !ok {
		return nil
	}
	if conversation <= 0 {
		return fmt.Errorf("--surface %s needs --conversation N", surface)
	}
	if contextType != want {
		return fmt.Errorf("--surface %s needs --context-type %s", surface, want)
	}
	return nil
}

// checkTurnBinding is who may write with a Watchman goal chat's tools
// (checkNarrowContext checks the chat's kind first): turn is the
// conversation's newest turn the owner started (the newest
// orchestrator_turns row, whose owner message has role user), its reply is
// still in flight (`partial`) and it is running (its turn lock is held); env
// carries that turn in WATCHTOWER_ORCHESTRATOR_TURN, which only `ai query
// --compose watchman_goal` sets on its own child; and env carries no
// terminal session's or automation run's marker. The provider CLI's own
// markers (CLAUDECODE, CODEX_*) are not checked here: the claude CLI sets
// CLAUDECODE on every MCP server it starts, and `ai query` refused to start
// the turn under any of them. It answers the turn's stored access.
func checkTurnBinding(database *db.DB, surface string, conversation int64, turn string, env func(string) string) (db.OrchestratorTurnAccess, error) {
	refuse := func(format string, a ...any) (db.OrchestratorTurnAccess, error) {
		return db.OrchestratorTurnAccess{}, fmt.Errorf("--surface %s: "+format, append([]any{surface}, a...)...)
	}
	ctx := context.Background()
	if conversation <= 0 {
		return refuse("needs --conversation N")
	}
	if turn == "" || env(orchestrator.TurnEnv) != turn {
		return refuse("serves only the child of its own turn (%s=<--turn>)", orchestrator.TurnEnv)
	}
	for _, name := range []string{terminalSessionEnv, automations.RunEnvMarker} {
		if env(name) != "" {
			return refuse("refused under an agent (%s is set)", name)
		}
	}
	rec, found, err := db.OrchestratorTurn(database, conversation, turn)
	if err != nil {
		return refuse("%w", err)
	}
	if !found {
		return refuse("turn %q is not a turn the owner started in conversation %d", turn, conversation)
	}
	newest, err := db.NewestOrchestratorTurn(database, conversation)
	if err != nil {
		return refuse("%w", err)
	}
	if newest != turn {
		return refuse("turn %q is not the conversation's newest turn", turn)
	}
	var role string
	err = database.QueryRowContext(ctx, `SELECT role FROM chat_messages WHERE id = ? AND conversation_id = ?`,
		rec.OwnerMessageID, conversation).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && role != "user") {
		return refuse("turn %q has no owner message", turn)
	}
	if err != nil {
		return refuse("reading the turn's owner message: %w", err)
	}
	var inFlight bool
	if err := database.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_messages WHERE conversation_id = ?
		AND turn_id = ? AND role = 'assistant' AND status = 'partial')`, conversation, turn).Scan(&inFlight); err != nil {
		return refuse("reading the turn's reply: %w", err)
	}
	if !inFlight {
		return refuse("turn %q has no reply in flight", turn)
	}
	lockPath, err := turnLockPath(ctx, database, conversation)
	if err != nil {
		return refuse("%w", err)
	}
	held, err := fsutil.ProbeLockFile(lockPath)
	if err != nil {
		return refuse("probing the turn lock: %w", err)
	}
	if !held {
		return refuse("turn %q is not running", turn)
	}
	return rec.Access, nil
}

// turnLockPath is the turn lock file of conversation in database's folder.
func turnLockPath(ctx context.Context, database *db.DB, conversation int64) (string, error) {
	var file string
	if err := database.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return "", fmt.Errorf("reading the database file: %w", err)
	}
	return chatstore.TurnLockPathFor(file, conversation)
}

// checkTurnHoldsLock refuses unless the turn lock names turn as its holder.
// checkTurnBinding sees only that the lock is held: a child left by a crashed
// turn passes it while the next turn holds the lock and has no row yet. A
// live turn always passes: `ai query` writes the name before it starts the
// provider, whose child this is (beginCompose).
func checkTurnHoldsLock(database *db.DB, conversation int64, turn string) error {
	lockPath, err := turnLockPath(context.Background(), database, conversation)
	if err != nil {
		return err
	}
	holder, err := chatstore.TurnLockHolder(lockPath)
	if err != nil {
		return err
	}
	if holder != turn {
		return fmt.Errorf("turn %q does not hold the turn lock", turn)
	}
	return nil
}

// checkNarrowContext checks a chat binding against the stored conversation.
// The chat of a narrow surface opens on that surface only: any other one
// would give its turn the other surface's tools. On a narrow surface the
// conversation is also the chat of that very context (for the Watchman chat,
// of that target).
func checkNarrowContext(database *db.DB, surface string, conversation int64, contextID string) error {
	for _, kind := range composeKinds {
		if conversation <= 0 || kind.Surface == surface || !tools.NarrowSurface(kind.Surface) {
			continue
		}
		_, err := kind.ContextID(context.Background(), database, conversation)
		if err == nil {
			return fmt.Errorf("--surface %s: conversation %d opens only on --surface %s", surface, conversation, kind.Surface)
		}
		if !errors.Is(err, kind.NotThisKind) {
			return fmt.Errorf("--surface %s: %w", surface, err)
		}
	}
	_, kind, ok := composedSurface(surface)
	if !ok || !tools.NarrowSurface(surface) {
		return nil
	}
	got, err := kind.ContextID(context.Background(), database, conversation)
	if err != nil {
		return fmt.Errorf("--surface %s: %w", surface, err)
	}
	if got != contextID {
		return fmt.Errorf("--surface %s: --context-id %q is not the conversation's", surface, contextID)
	}
	return nil
}

// mcpAutomationOptions is `watchtower mcp --chat --surface automation
// --automation-run N --automation-tools a,b,c` (spec 2026-10-14 §6.5): the
// server an automation's agent() claude/codex child talks to. It starts only
// in that run's own child (RunEnvMarker = N, never a borrowed binding, and
// no WATCHTOWER_TERMINAL_SESSION_ID) while run N is running. It mounts
// EffectiveAgentTools — the flag's tools ∩ what the run's manifest admits ∩
// the automation surface, no writes in a dry run — plus get_action, shows get_action only the run's own rows, and passes
// every call through GateAgentCall and every result through
// CheckAgentResult. A write is a proposal stamped with the run, always
// pending (AutomationAgent). The chat flags (--conversation, --turn,
// --context-*) do not apply here.
func mcpAutomationOptions(cfg *config.Config, database *db.DB) ([]internalmcp.ServerOption, error) {
	runID := mcpFlagAutomationRun
	switch {
	case mcpFlagSurface != tools.AutomationSurface:
		return nil, errors.New("--automation-run and --automation-tools require --surface automation")
	case runID <= 0:
		return nil, errors.New("--surface automation requires --automation-run N")
	case os.Getenv(automations.RunEnvMarker) != strconv.FormatInt(runID, 10):
		return nil, fmt.Errorf("--automation-run %d serves only that run's own agent (%s=%d)", runID, automations.RunEnvMarker, runID)
	case os.Getenv(terminalSessionEnv) != "":
		// agent() children get an allowlisted env that never carries it; a
		// Desktop terminal session's agent does, marker copied or not.
		return nil, fmt.Errorf("--automation-run %d is refused inside a terminal session (%s is set)", runID, terminalSessionEnv)
	}
	run, err := database.GetAutomationRun(runID)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: %w", runID, err)
	}
	if run.Status != db.RunRunning {
		return nil, fmt.Errorf("automation run %d is %s, not running", runID, run.Status)
	}
	a, err := database.GetAutomation(run.AutomationID)
	if err != nil {
		return nil, fmt.Errorf("reading the automation of run %d: %w", runID, err)
	}
	r, err := automations.ParseRecipe(a.Slug, []byte(run.RecipeSnapshot), automations.ScopeOf(*a))
	if err != nil {
		return nil, fmt.Errorf("automation run %d: the recipe does not parse: %w", runID, err)
	}
	m, err := automations.ParseManifest(r.Permissions, r.Outputs, r.Scope)
	if err != nil {
		return nil, fmt.Errorf("automation run %d: the permission manifest does not parse: %w", runID, err)
	}
	requested := []string{}
	for _, name := range mcpFlagAutomationTools {
		if name != "" {
			requested = append(requested, name)
		}
	}
	dryRun := run.Trigger == db.TriggerDryRun
	reg := buildToolRegistry(cfg, database)
	binding := tools.Binding{
		Surface: tools.AutomationSurface, ContextType: tools.AutomationContextType, ContextID: strconv.FormatInt(runID, 10),
		AutomationRunID: runID, WorkbenchID: a.ProjectID, AutomationAgent: true,
	}
	if ready := mcpFlagAutomationReadyFile; ready != "" {
		binding.OnRawRead = func(sources []string) error { return noteAgentRawRead(ready, sources) }
	}
	return []internalmcp.ServerOption{
		internalmcp.WithRegistry(reg, binding),
		// Computed per tool at mount time: the memory and skill tools join the
		// registry inside NewServer, after these options are built.
		internalmcp.WithToolFilter(func(t *tools.Tool) bool {
			return slices.Contains(automations.EffectiveAgentTools(reg, m, requested, dryRun), t.Name)
		}),
		internalmcp.WithCallGate(func(ctx context.Context, t *tools.Tool, args json.RawMessage) (json.RawMessage, error) {
			return automations.GateAgentCall(ctx, database, m, runID, t, args)
		}),
		internalmcp.WithResultCheck(automations.CheckAgentResult),
	}, nil
}

// mcpWorkbenchOptions is `watchtower mcp --workbench N` (DEV-06): the connection
// stays writable, the registry is bound to workbench N on the "project" surface,
// and its tools apply directly (DirectApply) with an agent_actions audit row —
// never an External tool inline: the one propose-only External tool
// (send_slack_message) is recorded pending for the owner's Approve (DEV-06).
// The workbench must exist when the server starts; if it is deleted later,
// every tool answers "workbench N no longer exists".
func mcpWorkbenchOptions(cfg *config.Config, database *db.DB, workbenchID int64) ([]internalmcp.ServerOption, error) {
	if mcpFlagChat {
		return nil, errors.New("--workbench and --chat are mutually exclusive")
	}
	if workbenchID < 0 {
		return nil, fmt.Errorf("--workbench must be a workbench id, got %d", workbenchID)
	}
	agent, err := mcpAgent(mcpFlagAgent)
	if err != nil {
		return nil, err
	}
	if _, err := database.GetWorkbench(workbenchID); err != nil {
		return nil, fmt.Errorf("workbench %d: %w", workbenchID, err)
	}
	return []internalmcp.ServerOption{internalmcp.WithRegistry(buildToolRegistry(cfg, database),
		mcpWorkbenchBinding(database, workbenchID, agent, os.Getenv))}, nil
}

// mcpStderr is where the workbench server writes its start diagnostics; a
// var so a test can read them.
var mcpStderr io.Writer = os.Stderr

// mcpWorkbenchBinding is the workbench server's binding. A failed read of
// the terminal session is one diagnostic line and no session (0): the
// server still starts, so the session keeps every Watchtower tool and only
// its proposals go without the session's evidence ref.
func mcpWorkbenchBinding(database *db.DB, workbenchID int64, agent agentkind.Kind, getenv func(string) string) tools.Binding {
	sessionID, err := terminalSessionID(database, workbenchID, getenv)
	if err != nil {
		fmt.Fprintf(mcpStderr, "watchtower: reading terminal session %s: %v; proposals will not cite the session\n",
			strings.TrimSpace(getenv(terminalSessionEnv)), err)
	}
	return tools.Binding{
		Surface: tools.WorkbenchSurface, WorkbenchID: workbenchID, DirectApply: true, Agent: agent,
		TerminalSessionID: sessionID,
	}
}

// mcpProcessSessionKey is this server process's read-budget session:
// "terminal:<id>" inside a Desktop terminal session (one per agent session),
// else "pid:<pid>".
func mcpProcessSessionKey(getenv func(string) string, pid int) string {
	if id := strings.TrimSpace(getenv(terminalSessionEnv)); id != "" {
		return "terminal:" + id
	}
	return "pid:" + strconv.Itoa(pid)
}

// terminalSessionID is the terminal session the environment names, when it is
// a terminal_sessions row of workbench workbenchID; unset, garbage, a gone row
// or another workbench's session is 0, with no error. A failed read is 0
// and the error, for the caller to report (mcpWorkbenchBinding).
func terminalSessionID(d *db.DB, workbenchID int64, getenv func(string) string) (int64, error) {
	id, perr := strconv.ParseInt(strings.TrimSpace(getenv(terminalSessionEnv)), 10, 64)
	if perr != nil || id <= 0 {
		return 0, nil //nolint:nilerr // garbage in the environment names no session
	}
	s, err := d.GetTerminalSession(id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if s.WorkbenchID.Int64 != workbenchID {
		return 0, nil
	}
	return id, nil
}

// mcpAgent reads --agent: empty is "not given" (the comment label falls back
// to claude-code), anything but an agent kind is refused.
func mcpAgent(raw string) (agentkind.Kind, error) {
	if raw == "" {
		return "", nil
	}
	k, err := agentkind.ParseLaunchable(raw)
	if err != nil {
		return "", agentkind.LaunchRefusal("--agent", raw, err)
	}
	return k, nil
}

func runMCP(cmd *cobra.Command, args []string) error {
	if cmd.Flags().Changed("connect") {
		// On Changed, not the value: `--connect ""` must never fall into a
		// database mode (the schema hook was skipped for it).
		if err := checkMCPConnectFlags(cmd); err != nil {
			return err
		}
		return runMCPConnect(cmd.Context(), mcpFlagConnect, os.Getenv)
	}
	var folderOpts []internalmcp.ServerOption
	if mcpFolderMode(cmd) {
		folder, err := openMCPFolder()
		if err != nil {
			return err
		}
		defer func() { _ = folder.Close() }() // read-only: nothing to lose
		if mcpFlagFolderOnly {
			return serveMCP(cmd, internalmcp.NewFolderServer(folder, internalmcp.WithReadyFile(mcpFlagReadyFile), internalmcp.WithReadyLock()))
		}
		folderOpts = []internalmcp.ServerOption{internalmcp.WithFolder(folder), internalmcp.WithReadyLock()}
	}
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}

	turn, turnFunc, err := mcpTurnBinding(mcpFlagChat, mcpFlagTurn, mcpFlagTurnFile)
	if err != nil {
		return err
	}

	dbPath := mcpDBPath(cfg)
	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()

	opts := []internalmcp.ServerOption{
		internalmcp.WithSkillsDir(skills.Dir(cfg.WorkspaceDir())),
		// One read budget per agent session (READ-01): chat and automation
		// bindings key on their conversation or run, everything else here.
		internalmcp.WithReadSession(mcpProcessSessionKey(os.Getenv, os.Getpid())),
		internalmcp.WithHiddenSources(hiddenSourcesFor(cfg)),
		internalmcp.WithRecipeSources(recipeSourcesFor(cfg, database)),
		internalmcp.WithReadyFile(mcpFlagReadyFile),
	}
	modeOpts, err := mcpModeOptions(cfg, database, turn, turnFunc)
	if err != nil {
		return err
	}
	opts = append(append(opts, modeOpts...), folderOpts...)
	if cfg.Memory.Enabled {
		opts = append(opts, internalmcp.WithMemoryVault(memoryVaultPath(cfg)))
		// An automation's reads write nothing: no recall shadow row (D23).
		if cfg.Memory.Retrieve.RecallCompare && mcpFlagAutomationRun == 0 {
			shadowDB, err := db.Open(dbPath)
			if err != nil {
				return fmt.Errorf("opening retrieve-compare shadow handle: %w", err)
			}
			defer shadowDB.Close()
			opts = append(opts, internalmcp.WithMemoryRetrieveCompare(shadowDB))
		}
	}
	srv := internalmcp.NewServer(database, opts...)
	if err := writeAutomationReadyFile(); err != nil {
		return err
	}
	return serveMCP(cmd, srv)
}

// writeAutomationReadyFile writes --automation-ready-file, when given, once
// the server is built: mcpAutomationOptions accepted the binding (the run's
// own marker, the run running), so record the start for the agent() runner,
// which fails a child whose server never got here.
func writeAutomationReadyFile() error {
	if mcpFlagAutomationReadyFile == "" {
		return nil
	}
	if err := os.WriteFile(mcpFlagAutomationReadyFile, nil, 0o600); err != nil {
		return fmt.Errorf("writing the automation ready file: %w", err)
	}
	return nil
}

// mcpDBPath is the database path `mcp` opens: --db-path, else the
// workspace's. Tools that need a file beside it (the tuning reports'
// agentlog.db) derive it from this same logical path.
func mcpDBPath(cfg *config.Config) string {
	if mcpFlagDBPath != "" {
		return mcpFlagDBPath
	}
	return cfg.DBPath()
}
