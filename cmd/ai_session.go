package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/claude"
	"watchtower/internal/providers"
	"watchtower/internal/skills"
	"watchtower/internal/tools"
)

var (
	aiSessionFlagConversation int64
	aiSessionFlagModel        string
	aiSessionFlagSurface      string
	aiSessionFlagProjectID    int64
	aiSessionFlagResume       string
	aiSessionFlagDBPath       string
	aiSessionFlagListen       string
	// aiSessionFlagChatWorkbench is `--chat-workbench N`, passed on to the
	// session's MCP server and bound into runtime B (chatWorkbenchFunc).
	aiSessionFlagChatWorkbench int64
)

var aiSessionCmd = &cobra.Command{
	Use:   "session",
	Short: "Run a long-lived chat session (protocol v2 over stdin/stdout; used by the desktop app)",
	Long: `Runs one chat conversation as a long-lived process. Commands arrive on stdin
as JSON lines ({"type":"turn"|"cancel"|"close", ...}); protocol-v2 events go
to stdout as NDJSON. With the claude provider one warm claude process serves
every turn. The system prompt is built here and passed by file; message text
and attachment paths travel on stdin, never on argv.

--listen <socket> moves the same protocol from stdin/stdout onto a unix
socket (0600, its folder 0700) the chat engine connects to: the session then
outlives the daemon that started it, replays its current turn to the engine
that attaches next, and exits 10 minutes after its turn with no engine
attached. Only this team's watchtower CLI may connect.`,
	Args: cobra.NoArgs,
	RunE: runAISession,
}

func init() {
	aiCmd.AddCommand(aiSessionCmd)
	f := aiSessionCmd.Flags()
	f.Int64Var(&aiSessionFlagConversation, "conversation", 0, "chat conversation id (required)")
	f.StringVar(&aiSessionFlagModel, "model", "", "override the AI model (default: the provider's strong tier)")
	f.StringVar(&aiSessionFlagSurface, "surface", "main", "chat surface: main|target")
	f.Int64Var(&aiSessionFlagProjectID, "project-id", 0, "chat project whose instructions and files join the prompt")
	// No Claude session is stored any more (#604 G11): a new child replays
	// the history from the database. The flag stays accepted (an older
	// Desktop still passes it) and does nothing.
	f.StringVar(&aiSessionFlagResume, "resume", "", "ignored: chats replay their history instead of resuming")
	_ = f.MarkHidden("resume")
	f.StringVar(&aiSessionFlagDBPath, "db-path", "", "SQLite database path (overrides the workspace default)")
	f.StringVar(&aiSessionFlagListen, "listen", "", "serve the session on this unix socket instead of stdin/stdout (the chat engine's)")
	f.Int64Var(&aiSessionFlagChatWorkbench, chatWorkbenchFlag, 0, "workbench the chat's tools act in when its context names none")
}

func runAISession(cmd *cobra.Command, _ []string) error {
	out := chat.NewEventWriter(cmd.OutOrStdout())
	fail := func(code, msg string) error {
		_ = out.Emit(chat.Event{Type: chat.EventError, Code: code, Message: msg})
		return errors.New(msg)
	}
	if aiSessionFlagConversation <= 0 {
		return fail(chat.CodeInternal, "--conversation is required")
	}
	if aiSessionFlagSurface != "main" && aiSessionFlagSurface != "target" {
		return fail(chat.CodeInternal, "--surface must be main or target")
	}
	if err := checkChatWorkbenchFlag(aiSessionFlagChatWorkbench); err != nil {
		return fail(chat.CodeInternal, err.Error())
	}

	cfg, database, dbPath, conv, err := openAISessionConversation(aiSessionFlagConversation, aiSessionFlagDBPath)
	if err != nil {
		return fail(chat.CodeInternal, err.Error())
	}
	defer database.Close()
	if err := checkNarrowContext(database, aiSessionFlagSurface, conv.ID, conv.ContextID); err != nil {
		return fail(chat.CodeInternal, err.Error())
	}

	ctx := cmd.Context()
	if ctx == nil { // RunE called directly (tests)
		ctx = context.Background()
	}
	ctx, cancel := notifyShutdownContext(ctx, stderrLogf)
	defer cancel()

	turnFile, err := newTurnFile()
	if err != nil {
		return fail(chat.CodeInternal, fmt.Sprintf("creating the turn file: %v", err))
	}
	defer os.Remove(turnFile)

	project, chatProjectID, err := loadSessionProject(database, aiSessionFlagProjectID)
	if err != nil {
		return fail(chat.CodeInternal, err.Error())
	}
	mcpArgs := sessionMCPArgs(aiSessionFlagSurface, conv, turnFile, chatProjectID)

	backend, err := routedSessionBackend(cmd, cfg, database, dbPath, conv, turnFile, project, chatProjectID, mcpArgs, cancel)
	if err != nil {
		return fail(chat.CodeProviderUnavailable, err.Error())
	}
	waitSlackLive := attachSessionSlackLive(ctx, out, database, aiSessionFlagSurface, cfg.AI.Provider)
	defer waitSlackLive() // before the database closes
	s := chat.NewSession(backend, out)
	s.Provider = cfg.AI.Provider
	_, s.Model = providers.ResolveModelsFor(cfg, cfg.AI.Provider)

	s.TurnFile = turnFile
	if aiSessionFlagListen != "" {
		return chat.ServeListen(ctx, chat.ListenOptions{Path: aiSessionFlagListen}, s)
	}
	return s.Run(ctx, cmd.InOrStdin())
}

// openAISessionConversation loads the config, opens the database and reads
// the conversation the session serves. The caller closes the database.
func openAISessionConversation(convID int64, dbPathFlag string) (*config.Config, *db.DB, string, *db.ChatConversation, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, nil, "", nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := applyProviderOverride(cfg); err != nil {
		return nil, nil, "", nil, err
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, nil, "", nil, fmt.Errorf("invalid config: %w", err)
	}
	dbPath := dbPathFlag
	if dbPath == "" {
		dbPath = cfg.DBPath()
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return nil, nil, "", nil, fmt.Errorf("opening database: %w", err)
	}
	conv, err := database.GetChatConversation(convID)
	if err == nil && conv == nil {
		err = fmt.Errorf("conversation %d not found", convID)
	}
	if err != nil {
		_ = database.Close()
		return nil, nil, "", nil, err
	}
	return cfg, database, dbPath, conv, nil
}

// loadSessionProject reads the --project-id chat project. The id comes back
// only when the project exists — a deleted one leaves the prompt without its
// block, and the tools must not be bound to it either.
func loadSessionProject(database *db.DB, projectID int64) (*db.ChatProjectContext, int64, error) {
	if projectID <= 0 {
		return nil, 0, nil
	}
	project, err := database.GetChatProjectContext(projectID)
	if err != nil {
		return nil, 0, fmt.Errorf("loading chat project %d: %w", projectID, err)
	}
	if project == nil {
		return nil, 0, nil
	}
	return project, projectID, nil
}

// sessionMCPArgs are the chat-mode MCP server's arguments: the running turn
// is read from turnFile at propose time (spec §1.2); a project chat passes
// its chat project on so search_knowledge prefers the pinned sources, and
// --chat-workbench its workbench hint. The server reads this process's config
// file (configScopeArgs).
func sessionMCPArgs(surface string, conv *db.ChatConversation, turnFile string, chatProjectID int64) []string {
	args := []string{"--chat", "--surface", surface,
		"--conversation", strconv.FormatInt(conv.ID, 10), "--turn-file", turnFile}
	if conv.ContextType != "" {
		args = append(args, "--context-type", conv.ContextType, "--context-id", conv.ContextID)
	}
	if chatProjectID > 0 {
		args = append(args, "--chat-project", strconv.FormatInt(chatProjectID, 10))
	}
	if aiSessionFlagChatWorkbench > 0 {
		args = append(args, "--"+chatWorkbenchFlag, strconv.FormatInt(aiSessionFlagChatWorkbench, 10))
	}
	return append(args, configScopeArgs()...)
}

// sessionPromptOptions selects the session's system-prompt blocks. The memory
// block follows the owner's memory.surfaces.chat gate (and memory.enabled);
// claudeAI is resolveClaudeAI's prompt side.
func sessionPromptOptions(cfg *config.Config, surface string, projectID int64, now time.Time, claudeAI chat.ClaudeAIPrompt, conv *db.ChatConversation) chat.PromptOptions {
	return chat.PromptOptions{
		Surface: surface, ProjectID: projectID, ToolsAvailable: true,
		Provider: cfg.AI.Provider, SkillsDir: skills.Dir(cfg.WorkspaceDir()), VaultDir: memoryVaultPath(cfg),
		MemoryChat: cfg.Memory.Enabled && cfg.Memory.Surfaces.Chat, Now: now,
		WebSearch: providers.CapsOf(cfg.AI.Provider).WebSearch, // the capability row
		ClaudeAI:  claudeAI,
		// A chat with a context type is refused by artifact_edit, so the
		// prompt does not offer it (nil conv = no context).
		ContextChat: conv != nil && conv.ContextType != "",
	}
}

// sessionWiring is what a provider backend needs from the command.
type sessionWiring struct {
	cfg      *config.Config
	database *db.DB
	dbPath   string // as configured: the Desktop's sidecar files sit beside it
	// mcpDBPath is the database file the handle has open, absolute, for the
	// MCP server of a child running in the chat's folder ("" = dbPath).
	mcpDBPath     string
	conv          *db.ChatConversation
	model         string
	prompt        string
	mcpArgs       []string
	turnFile      string
	project       *db.ChatProjectContext // nil = not a project chat
	chatProjectID int64                  // 0 = not a project chat; bound into the ollama registry
	warn          io.Writer              // skipped project files are named here
	claudeAI      claudeAISetup          // zero = claude.ai mode off
	codexSlack    []string               // read-only apps overrides of a codex chat with Live Slack; nil = apps off
	// onMounted hears the Quick Connections a warm Claude session mounts for
	// its whole life (the per-turn policy check, #608); nil = nobody.
	onMounted func([]ai.ExternalMCPServer)
}

// newSessionBackend is the configured provider's backend for `ai session`;
// also the tests' seam.
func newSessionBackend(w sessionWiring) (chat.Backend, error) {
	return wiringFor(w.cfg.AI.Provider).newChatBackend(w)
}

// sessionToolBinding is the in-process registry's binding (runtime B): the
// same conversation, context, chat project and chat workbench the MCP server
// gets on argv, the workbench re-resolved per call (chatWorkbenchFunc).
func sessionToolBinding(w sessionWiring) tools.Binding {
	return tools.Binding{
		Surface: aiSessionFlagSurface, ConversationID: w.conv.ID,
		ContextType: w.conv.ContextType, ContextID: w.conv.ContextID,
		TurnIDFunc: chat.TurnFileReader(w.turnFile), ChatProjectID: w.chatProjectID,
		WorkbenchIDFunc: chatWorkbenchFunc(w.database, w.conv.ContextType, w.conv.ContextID, aiSessionFlagChatWorkbench),
	}
}

// claudeSessionOptions is the warm claude session's wiring for the external
// servers ext: the same per-tool QC-02 allowlist as the one-shot client (plus
// web search), and every external tool QC-02 denies hidden outright.
func claudeSessionOptions(w sessionWiring, ext []ai.ExternalMCPServer) chat.ClaudeOptions {
	builtins := ai.SessionBuiltins(false)
	mcpArgs := w.mcpArgs
	// The big chat only, and the browser's verbs run in the chat's shell.
	if ai.ChatBuiltinsOn() && agentbrowser.BigChat(aiSessionFlagSurface, w.conv.ContextType) {
		// A copy: a Codex chat's server gets w.mcpArgs too.
		mcpArgs = append(slices.Clone(mcpArgs), "--chat-browser")
	}
	return chat.ClaudeOptions{
		Binary:          claude.FindBinary(w.cfg.ClaudePath),
		Model:           w.model,
		SystemPrompt:    ai.WithExternalDataRule(w.prompt, ext),
		ConversationID:  w.conv.ID,
		MCPConfig:       ai.ChatMCPConfig(cmp.Or(w.mcpDBPath, w.dbPath), mcpArgs, ext),
		Tools:           builtins.Tools,
		AllowedTools:    ai.AllowedTools(ext) + "," + builtins.PreAllowed,
		DisallowedTools: ai.WithExternalDisallowed(builtins.Disallowed, ext),
		ForwardHelpers:  aiSessionFlagSurface == "main",
		// Claude only: codex/ollama would reject an image/PDF as
		// attachment_unsupported; their prompt still lists the files.
		ProjectAttachments: chat.ProjectAttachments(w.project, w.warn),
		Warn:               w.warn,
		Replay: func(turnID string, current []chat.Attachment) (string, error) {
			return chat.ReplayFromDB(w.database, w.conv.ID, turnID, current)
		},
	}
}

// newTurnFile creates the empty 0600 file the session publishes turn ids in.
func newTurnFile() (string, error) {
	f, err := os.CreateTemp("", "wt-chat-turn-*.txt")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}
