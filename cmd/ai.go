package cmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/config"
	"watchtower/internal/connectplay"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/ollama"
	"watchtower/internal/inboxtune"
	"watchtower/internal/instructions"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/orchestrator"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/providers/transport"
	"watchtower/internal/sessionagent"
	"watchtower/internal/specreview"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"

	"github.com/spf13/cobra"
)

var (
	aiFlagModel        string
	aiFlagSessionID    string
	aiFlagSystemPrompt string
	// aiFlagSystemPromptStdin reads the system prompt from stdin instead of
	// argv (the Desktop's chats: their prompt carries private context).
	aiFlagSystemPromptStdin bool
	// aiFlagPromptStdin reads the whole query — prompt and system prompt —
	// as one JSON object from stdin (the Desktop's chats: the owner's typed
	// message must not sit on this process's argv either).
	aiFlagPromptStdin bool
	// aiFlagOwnerInstructions appends the owner's chat instructions to the
	// resolved system prompt. A bare flag: the text is read from the
	// database, never carried on argv (CHAT-04, PROJ-22).
	aiFlagOwnerInstructions bool
	aiFlagDBPath            string
	aiFlagTools             string
	aiFlagSurface           string
	aiFlagConversation      int64
	aiFlagTurn              string
	aiFlagContextType       string
	aiFlagContextID         string
	aiFlagChatWorkbench     int64 // --chat-workbench: the hint of tools.ResolveChatWorkbench
	aiFlagEvents            string
	aiFlagReadFolder        string
	// aiFlagReadFolderAsk names a spec/plan review ask whose reviewer's
	// folder (specreview.ReadFolder) the run reads: a Discuss thread.
	aiFlagReadFolderAsk int64
	// aiFlagReadFolderRound names a diff review round whose folder
	// (review_rounds.folder_root) the run reads: the branch-review reviewer.
	aiFlagReadFolderRound int64
	// aiFlagPurpose records this query's LLM calls under its own purpose
	// in the usage ledger (one of queryPurposes; "" keeps the default).
	aiFlagPurpose string
	// aiFlagPersist saves the turn's rows in this process (an embedded
	// chat's database turn: chatstore.BeginEmbedded), with --events v2,
	// --conversation and --turn; the owner's text is --prompt-stdin's
	// owner_text (absent: a hidden prompt, no owner row).
	aiFlagPersist bool
	// aiQueryOwnerText is --prompt-stdin's owner_text (--persist only).
	aiQueryOwnerText *string
	// aiQueryLocalPrompt is --prompt-stdin's local_prompt; "" for none.
	aiQueryLocalPrompt string
	// aiQueryRetryWithoutText: --prompt-stdin's query is a Retry with an
	// empty prompt, the rerun of a Watchman message of files only; the
	// rerun owner message must have files (chatstore.WithRetryWithoutText).
	aiQueryRetryWithoutText bool
	// aiFlagAttachments are the chat_attachments rows (pending, of
	// --conversation) the owner's new message binds (--persist only). Ids
	// only: a file's path and bytes never ride argv (CHAT-04).
	aiFlagAttachments []int64
	// aiFlagEdit and aiFlagRegenerate make a Watchman chat's composed turn
	// an edit of that owner message (its new text is stdin's owner_text) or
	// a regenerate of that reply (no owner_text), as chatstore.TurnForm
	// (#3014 D4b). Ids only (CHAT-04).
	aiFlagEdit       int64
	aiFlagRegenerate int64
	// aiFlagConnectService and aiFlagConnectMode are --tools connect's
	// service (a connectplay service id) and mode (browser|words).
	aiFlagConnectService string
	aiFlagConnectMode    string
)

// queryPurposes are the --purpose values ai query accepts: embedded chats
// whose turns the usage ledger shows apart from the plain chat.
var queryPurposes = map[string]bool{"spec_review.discuss": true, "review.reviewer": true, "ask.explain": true,
	"decision.discuss": true, inboxtune.ChatPurpose: true, watchmangoal.CheckinPurpose: true}

var aiCmd = &cobra.Command{
	Use:   "ai",
	Short: "AI provider interface (used by desktop app)",
}

var aiQueryCmd = &cobra.Command{
	Use:   "query",
	Short: "Stream an AI query through the configured provider",
	Long:  "Sends a prompt to the configured AI provider (" + providers.Names(func(providers.Provider) bool { return true }) + ") and streams the response as JSON lines. Intended for programmatic use by the desktop app.",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runAIQuery,
}

var aiModelsFlagJSON bool
var aiTestCLIPath string

// aiTestFlagJSON is accepted because the Desktop's onboarding sends it
// (`ai test --json`); the output is one JSON object either way.
var aiTestFlagJSON bool

// aiWhichFlagJSON is accepted for the documented spelling; the output is one
// JSON line either way.
var aiWhichFlagJSON bool

// Catalog reads must not inherit the database/config schema upgrade hook:
// Settings uses saved file identity to confirm daemon application.
var aiModelsCmd = &cobra.Command{
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Use:               "models",
	Short:             "List AI providers and their models",
	Long:              "Prints the provider registry: default per-tier models, the resolved light/strong models per provider under the current config, and — for OpenAI-compatible providers — the live model list. The Desktop app consumes this via --json.",
	RunE:              runAIModels,
}

var aiTestCmd = &cobra.Command{
	Use:               "test",
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Short:             "Test AI provider connectivity",
	Long:              "Verifies that the configured AI provider is available and responds. Outputs JSON with status.",
	RunE:              runAITest,
}

// aiWhichCmd reports the agent executable Go's own lookup would run.
var aiWhichCmd = &cobra.Command{
	Use:               "which",
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	Short:             "Print the agent CLI binary watchtower would run",
	Long:              "Prints {\"provider\",\"path\",\"found\"} for --provider " + agentkind.Choices("or") + ": the configured agents.<id>.path (else the legacy claude_path/codex_path) when it is an executable file, else the same lookup every spawn uses. Read-only: no request, no auth read, no config write.",
	RunE:              runAIWhich,
}

// aiStreamEvent is a JSON line emitted by `watchtower ai query`.
// Maps 1:1 to Swift StreamEvent enum.
type aiStreamEvent struct {
	Type              string `json:"type"`
	Text              string `json:"text,omitempty"`
	SessionID         string `json:"session_id,omitempty"`
	Error             string `json:"error,omitempty"`
	Code              string `json:"code,omitempty"`
	Reason            string `json:"reason,omitempty"`
	Retryable         bool   `json:"retryable,omitempty"`
	Provider          string `json:"provider,omitempty"`
	Model             string `json:"model,omitempty"`
	PreferredProvider string `json:"preferred_provider,omitempty"`
	RoutingMode       string `json:"routing_mode,omitempty"`
}

func init() {
	rootCmd.AddCommand(aiCmd)
	aiCmd.AddCommand(aiQueryCmd)
	aiCmd.AddCommand(aiTestCmd)
	aiCmd.AddCommand(aiModelsCmd)
	aiCmd.AddCommand(aiWhichCmd)

	aiWhichCmd.Flags().BoolVar(&aiWhichFlagJSON, "json", false, "output JSON (always on)")
	aiModelsCmd.Flags().BoolVar(&aiModelsFlagJSON, "json", false, "output JSON")
	aiTestCmd.Flags().StringVar(&aiFlagModel, "model", "", "override AI model")
	aiTestCmd.Flags().StringVar(&aiTestCLIPath, "cli-path", "", "test this CLI path without saving it")
	aiTestCmd.Flags().BoolVar(&aiTestFlagJSON, "json", false, "output JSON (always on)")

	aiQueryCmd.Flags().StringVar(&aiFlagModel, "model", "", "override AI model")
	// Ignored since #604 G11 (no Claude session is stored); kept so an
	// older caller's flag still parses.
	aiQueryCmd.Flags().StringVar(&aiFlagSessionID, "session-id", "", "ignored: no session is stored")
	_ = aiQueryCmd.Flags().MarkHidden("session-id")
	aiQueryCmd.Flags().StringVar(&aiFlagSystemPrompt, "system-prompt", "", "system prompt")
	aiQueryCmd.Flags().BoolVar(&aiFlagSystemPromptStdin, "system-prompt-stdin", false,
		"read the system prompt from stdin (keeps it off argv: visible in ps, bounded by ARG_MAX)")
	aiQueryCmd.MarkFlagsMutuallyExclusive("system-prompt", "system-prompt-stdin")
	aiQueryCmd.Flags().BoolVar(&aiFlagPromptStdin, "prompt-stdin", false,
		`read the query from stdin as JSON {"prompt": "...", "system_prompt": "..."} instead of a positional prompt (keeps both off argv)`)
	aiQueryCmd.Flags().BoolVar(&aiFlagOwnerInstructions, "owner-instructions", false,
		"append the owner's instructions to the system prompt (a resumed turn, with no system prompt, gets none)")
	aiQueryCmd.MarkFlagsMutuallyExclusive("prompt-stdin", "system-prompt")
	aiQueryCmd.MarkFlagsMutuallyExclusive("prompt-stdin", "system-prompt-stdin")
	aiQueryCmd.Flags().StringVar(&aiFlagDBPath, "db-path", "", "SQLite database path for MCP (overrides default)")
	aiQueryCmd.Flags().StringVar(&aiFlagTools, "tools", "",
		"tool mode: chat = mount the assistant's write tools as proposals; connect = the connect assistant's tools (--connect-service, --connect-mode)")
	aiQueryCmd.Flags().StringVar(&aiFlagConnectService, "connect-service", "", "connect service for --tools connect (slack, google, company, …)")
	aiQueryCmd.Flags().StringVar(&aiFlagConnectMode, "connect-mode", "", "connect mode for --tools connect: browser|words|probe (probe = only list the connected browsers)")
	aiQueryCmd.Flags().StringVar(&aiFlagSurface, "surface", "main", "chat surface for --tools chat: "+strings.Join(tools.ChatSurfaces(), "|"))
	aiQueryCmd.Flags().Int64Var(&aiFlagConversation, "conversation", 0, "chat conversation id for --tools chat")
	aiQueryCmd.Flags().StringVar(&aiFlagTurn, "turn", "", "turn id for --tools chat")
	aiQueryCmd.Flags().StringVar(&aiFlagContextType, "context-type", "", "chat context type (e.g. target)")
	aiQueryCmd.Flags().StringVar(&aiFlagContextID, "context-id", "", "chat context id")
	aiQueryCmd.Flags().Int64Var(&aiFlagChatWorkbench, chatWorkbenchFlag, 0, "workbench for --tools chat when the chat's context names none (the New automation chat's)")
	aiQueryCmd.Flags().StringVar(&aiFlagEvents, "events", "v1", "output protocol: v1 (text/reset/session_id/done) or v2 (chat events)")
	aiQueryCmd.Flags().StringVar(&aiFlagReadFolder, "read-folder", "",
		"run in this workbench folder with read-only file tools, on a provider that can read folders; exit 2 if it is not a workbench folder")
	aiQueryCmd.Flags().Int64Var(&aiFlagReadFolderAsk, "read-folder-ask", 0,
		"run, like --read-folder, in the folder the reviewer of spec/plan review ask N read; exit 2 if it is no such ask")
	aiQueryCmd.Flags().Int64Var(&aiFlagReadFolderRound, "read-folder-round", 0,
		"run, like --read-folder, in the folder diff review round N was taken from; exit 2 if it is no such round")
	aiQueryCmd.Flags().BoolVar(&aiFlagPersist, "persist", false,
		"save the turn's rows here (an embedded chat): needs --events v2, --conversation and --turn; owner_text rides --prompt-stdin")
	aiQueryCmd.Flags().Int64SliceVar(&aiFlagAttachments, "attachment", nil,
		"with --persist: a pending chat attachment (its id) the owner's message carries; repeatable")
	aiQueryCmd.Flags().StringVar(&aiFlagCompose, "compose", "",
		"build the turn's prompts from the database ("+composeKindNames()+"; with --persist): stdin's prompt is the owner's text, and no system_prompt")
	aiQueryCmd.Flags().Int64Var(&aiFlagExpectReply, "expect-reply", 0,
		"with --compose: the reply this Retry reruns; refused (stale_retry, nothing written) when a newer reply is in the chat")
	aiQueryCmd.Flags().Int64Var(&aiFlagEdit, "edit", 0,
		"with --compose watchman_goal: the owner message this turn edits (stdin's owner_text is the new text); refused (stale_retry, nothing written) when it is off the chat's branch")
	aiQueryCmd.Flags().Int64Var(&aiFlagRegenerate, "regenerate", 0,
		"with --compose watchman_goal: the reply this turn regenerates (no owner_text); refused (stale_retry, nothing written) when it is off the chat's branch")
	aiQueryCmd.Flags().StringVar(&aiFlagPurpose, "purpose", "",
		"record this query's LLM calls under this usage purpose (spec_review.discuss, review.reviewer, ask.explain, decision.discuss, inbox_tune.chat, watchman.checkin); exit 2 on any other value")
	aiQueryCmd.Flags().StringVar(&aiFlagTurnOrigin, "turn-origin", "",
		"with --compose watchman_goal: where the owner typed the turn (mac | phone); any other value reads only. "+
			"watchman: a Watchman check-in, only with --checkin")
	aiQueryCmd.Flags().StringVar(&aiFlagTurnGrants, "turn-grants", "",
		"with --turn-origin phone: what this phone may do (a comma list of typing, start_sessions, permissions, or none)")
	aiQueryCmd.Flags().StringVar(&aiFlagTurnSentAt, "turn-sent-at", "",
		"with --turn-origin phone: when the phone sent the turn (RFC 3339); a turn older than 10 minutes reads only")
	aiQueryCmd.Flags().StringVar(&aiFlagCheckin, "checkin", "",
		"with --compose watchman_goal --turn-origin watchman: the turn is the Watchman check-in of this slot (RFC 3339); "+
			"stdin carries no owner_text, the turn writes the slot's trigger row or reruns it")
	aiQueryCmd.Flags().BoolVar(&aiFlagTaken, "taken", false,
		"with --compose watchman_goal: the turn is the phone message --turn that waits on this Mac; its row goes with the message's write")
	_ = aiQueryCmd.Flags().MarkHidden("taken")
}

// queryContext tags ctx with the --purpose value for the LLM usage ledger.
// "" returns ctx unchanged; a value outside queryPurposes is a usage error
// (exit 2).
func queryContext(ctx context.Context, purpose string) (context.Context, error) {
	if purpose == "" {
		return ctx, nil
	}
	if !queryPurposes[purpose] {
		return nil, usageError("unknown --purpose %q", purpose)
	}
	return llmusage.WithPurpose(ctx, purpose), nil
}

// withOwnerInstructions appends the owner's chat slot to a non-empty system
// prompt. An empty prompt (a resumed turn) and an empty slot leave it as is.
func withOwnerInstructions(d *db.DB, system string) (string, error) {
	if system == "" {
		return system, nil
	}
	g, err := d.GetOwnerInstructions()
	if err != nil {
		return "", err
	}
	slot := instructions.ChatSlot(g)
	if slot == "" {
		return system, nil
	}
	return system + "\n\n" + slot, nil
}

// maxStdinSystemPrompt bounds --system-prompt-stdin and --prompt-stdin; a chat prompt is tens of
// KB, so anything near this is a caller bug, not a prompt.
const maxStdinSystemPrompt = 16 << 20

// querySystemPrompt returns the system prompt from --system-prompt, or, with
// --system-prompt-stdin, everything on stdin.
func querySystemPrompt(stdin io.Reader) (string, error) {
	if !aiFlagSystemPromptStdin {
		return aiFlagSystemPrompt, nil
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxStdinSystemPrompt+1))
	if err != nil {
		return "", fmt.Errorf("reading the system prompt from stdin: %w", err)
	}
	if len(data) > maxStdinSystemPrompt {
		return "", fmt.Errorf("system prompt on stdin exceeds %d bytes", maxStdinSystemPrompt)
	}
	if len(data) == 0 {
		// The flag is passed only with a prompt to send: empty stdin means
		// the delivery failed, and a chat without its prompt must not run.
		return "", errors.New("--system-prompt-stdin: stdin was empty")
	}
	return string(data), nil
}

// stdinQuery is the --prompt-stdin payload.
type stdinQuery struct {
	Prompt       string `json:"prompt"`
	SystemPrompt string `json:"system_prompt"`
	// OwnerText is the owner's message as the chat stores it (--persist).
	OwnerText *string `json:"owner_text,omitempty"`
	// LocalPrompt is Prompt with the earlier answers of a local model, which
	// Prompt leaves out: for a model that decideQueryPrompt finds on this Mac.
	LocalPrompt string `json:"local_prompt,omitempty"`
}

// queryInput returns the prompt and system prompt: with --prompt-stdin both
// from the JSON object on stdin (no positional prompt allowed), otherwise
// the positional prompt and querySystemPrompt.
func queryInput(args []string, stdin io.Reader) (prompt, systemPrompt string, err error) {
	aiQueryLocalPrompt = ""
	if !aiFlagPromptStdin {
		if len(args) != 1 {
			return "", "", errors.New("a prompt is required: pass it as the argument or use --prompt-stdin")
		}
		aiQueryOwnerText, aiQueryRetryWithoutText = nil, false
		systemPrompt, err = querySystemPrompt(stdin)
		return args[0], systemPrompt, err
	}
	if len(args) != 0 {
		return "", "", errors.New("--prompt-stdin reads the prompt from stdin: pass no prompt argument")
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxStdinSystemPrompt+1))
	if err != nil {
		return "", "", fmt.Errorf("reading the query from stdin: %w", err)
	}
	if len(data) > maxStdinSystemPrompt {
		return "", "", fmt.Errorf("query on stdin exceeds %d bytes", maxStdinSystemPrompt)
	}
	var q stdinQuery
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return "", "", fmt.Errorf("--prompt-stdin: stdin is not a query object: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		// A second object or stray bytes: the writer is not the one we expect.
		return "", "", errors.New("--prompt-stdin: unexpected data after the query object")
	}
	if aiFlagCheckin != "" {
		// A check-in's text is its trigger row's (db.CheckinTriggerText):
		// stdin carries no owner text, and its prompt, if any, is not read.
		if q.OwnerText != nil {
			return "", "", errors.New("--prompt-stdin: --checkin takes no owner_text")
		}
		aiQueryOwnerText, aiQueryRetryWithoutText = nil, false
		return q.Prompt, q.SystemPrompt, nil
	}
	if q.Prompt == "" && !filesOnlyQuery(q.OwnerText) {
		// An empty prompt means the delivery failed: never run without it.
		// Only a Watchman message of files only, or its Retry, has none.
		return "", "", errors.New("--prompt-stdin: the query has no prompt")
	}
	if q.OwnerText != nil && !aiFlagPersist {
		return "", "", errors.New("--prompt-stdin: owner_text is read with --persist only")
	}
	if aiFlagEdit != 0 && q.OwnerText == nil {
		return "", "", errors.New("--prompt-stdin: --edit needs the message's new text in owner_text")
	}
	if aiFlagRegenerate != 0 && q.OwnerText != nil {
		return "", "", errors.New("--prompt-stdin: --regenerate takes no owner_text")
	}
	aiQueryOwnerText, aiQueryLocalPrompt = q.OwnerText, q.LocalPrompt
	aiQueryRetryWithoutText = q.Prompt == "" && q.OwnerText == nil
	return q.Prompt, q.SystemPrompt, nil
}

// filesOnlyQuery reports whether a --prompt-stdin query may have an empty
// prompt (#3014 B2): a persisted owner message of files only — it sends
// files (--attachment) and its text is blank, since a prompt lost on the way
// would otherwise save the owner's text the model never saw — or a
// persisted Retry of a chat that takes files, which must find files and no
// text on the message it reruns.
func filesOnlyQuery(ownerText *string) bool {
	if !aiFlagPersist {
		return false
	}
	if ownerText != nil {
		// An edit of a message with files may drop its text: the store
		// resends those files, or refuses an edit with nothing to send.
		return (len(aiFlagAttachments) > 0 || aiFlagEdit != 0) && strings.TrimSpace(*ownerText) == ""
	}
	return len(aiFlagAttachments) == 0 && chatstore.TakesFiles(aiFlagCompose)
}

// childDBPath is dbPath as a CLI child's MCP server is handed it: the
// child runs in another folder (codex in a neutral folder or the read
// folder, a chat in its own), where a relative path would open another
// database. A relative path — and a relative "file:" URI — is anchored to
// this process's folder by plain joining, never cleaned: "link/../wt.db"
// stays the file the OS resolves through the link, as this process opens
// it. ":memory:", an absolute path and an absolute URI are kept; so is
// the path when the folder cannot be read.
func childDBPath(dbPath string) string {
	path, uri := dbPath, strings.HasPrefix(dbPath, "file:")
	if uri {
		path = strings.TrimPrefix(dbPath, "file:")
	}
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "?") {
		return dbPath
	}
	cwd, err := os.Getwd()
	if err != nil {
		return dbPath
	}
	anchored := strings.TrimSuffix(cwd, "/") + "/" + path
	if uri {
		return "file:" + anchored
	}
	return anchored
}

// checkQueryNarrowContext is checkNarrowContext for the run's flags.
func checkQueryNarrowContext(dbPath string) error {
	database, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("opening the database: %w", err)
	}
	defer func() { _ = database.Close() }()
	return checkNarrowContext(database, aiFlagSurface, aiFlagConversation, aiFlagContextID)
}

func runAIQuery(cmd *cobra.Command, args []string) error {
	// `--compose orchestrator`: the project console chat and its turn path
	// are gone (#3058); a turn written into it would run with no tools and
	// no brief.
	if aiFlagCompose == db.OrchestratorContextType {
		return chatstore.ErrConsoleRetired
	}
	enc := json.NewEncoder(os.Stdout)
	if aiFlagEvents != "v1" && aiFlagEvents != "v2" {
		emitError(enc, fmt.Sprintf("--events must be v1 or v2, got %q", aiFlagEvents))
		return nil
	}
	// Before any config or provider work: a bad connect run or an unknown
	// surface never starts a model call or an MCP child. A connect run has
	// no chat surface.
	connectPlaybooks, err := checkConnectQuery(cmd)
	if err != nil {
		emitError(enc, err.Error())
		return nil
	}
	if aiFlagTools != toolsConnect && !tools.KnownChatSurface(aiFlagSurface) {
		emitError(enc, fmt.Sprintf("unknown chat surface %q", aiFlagSurface))
		return nil
	}
	if err := checkChatWorkbenchFlag(aiFlagChatWorkbench); err != nil {
		emitError(enc, err.Error())
		return nil
	}
	if aiFlagTools == "chat" {
		if err := checkComposedBinding(aiFlagSurface, aiFlagConversation, aiFlagContextType); err != nil {
			emitError(enc, err.Error())
			return nil
		}
	}
	// Before the config/DB work below, so a writer feeding a large prompt on
	// stdin is not kept waiting (the Desktop tolerates a CLI that exits
	// before reading — see WatchtowerAIService.feedStdin).
	if err := checkQueryPersistCompose(cmd); err != nil {
		emitError(enc, err.Error())
		return nil
	}
	if ownerTurnCompose(aiFlagCompose) {
		// The goal chat's session tools act without a card, so only the
		// owner starts its turn: never an agent's shell
		// (spec §6.2, Binding; 2026-12-13-watchman-chat-session-control §4).
		if err := refuseUnderAgent("start an owner's chat turn"); err != nil {
			return err
		}
	}
	prompt, systemPrompt, err := queryInput(args, os.Stdin)
	if err != nil {
		emitError(enc, err.Error())
		return nil
	}
	if aiFlagCompose != "" && systemPrompt != "" {
		emitError(enc, "--compose builds the system prompt: send none")
		return nil
	}

	cfg, err := config.Load(flagConfig)
	if err != nil {
		emitError(enc, fmt.Sprintf("loading config: %v", err))
		return nil
	}
	if err := applyFlagOverrides(cfg); err != nil {
		emitError(enc, err.Error())
		return nil
	}
	cfg = withCurrentLocalOnly(cfg) // a file that lost the setting is not off
	if err := cfg.ValidateWorkspace(); err != nil {
		emitError(enc, fmt.Sprintf("invalid config: %v", err))
		return nil
	}
	var queryOpts transport.Options
	if aiFlagTools == toolsConnect && connectProbing() {
		// The probe turn: no playbook prompt, no hosts (no navigation).
		if err := connectProbeCheck(cfg.AI.Provider); err != nil {
			return refuseQuery(enc, err)
		}
	} else if aiFlagTools == toolsConnect {
		// Refused before any model call: a provider whose agent cannot
		// guide a connection, or one the organization's policy blocks.
		mode, err := connectRunMode(cfg.AI.Provider)
		if err != nil {
			return refuseQuery(enc, err)
		}
		systemPrompt = connectplay.SystemPrompt(connectPlaybooks, mode, cfg.Digest.Language) + "\n\n" + systemPrompt
		queryOpts.BrowserHosts = connectplay.Hosts(connectPlaybooks)
	}

	// Determine database path
	dbPath := aiFlagDBPath
	if dbPath == "" {
		dbPath = cfg.DBPath()
	}

	if aiFlagTools == "chat" && aiFlagCompose == "" && aiFlagConversation > 0 {
		// beginCompose checks a composed turn, under its own error codes; a
		// narrow surface without a conversation was refused above.
		if err := checkQueryNarrowContext(dbPath); err != nil {
			emitError(enc, err.Error())
			return nil
		}
	}

	readFolder, err := resolveReadFolder(cmd, dbPath, cfg.AI.Provider)
	if err != nil {
		return err
	}

	// Before the prompts are composed: a Stop ends that too (it may wait for
	// the turn lock, git and transcripts).
	ctx, cancel := notifyShutdownContext(context.Background(), stderrLogf)
	defer cancel()

	// A composed turn's prompts are Go's; the owner's instructions are
	// appended to its system prompt below, once, as for every embedded
	// chat. Its turn lock is held to the process's end, after the persisted
	// turn's final write (defers run in reverse).
	if aiFlagCompose != "" {
		composeLive = func(ctx context.Context) (map[int64]bool, error) { return checkinRuns(ctx, cfg) }
		composeStarts = func(ctx context.Context) (map[int64]time.Time, error) { return checkinRunStarts(ctx, cfg) }
		composeReplies = sessionReplies
		ignoreSIGPIPE()
		composed, err := beginCompose(ctx, cfg, dbPath, prompt)
		if err != nil {
			emitComposeError(enc, err)
			return nil
		}
		defer composed.release()
		systemPrompt, prompt = composed.system, composed.prompt
		if composeBeforeStartHook != nil {
			composeBeforeStartHook()
		}
	}

	if aiFlagOwnerInstructions && systemPrompt != "" {
		database, err := db.Open(dbPath)
		if err != nil {
			emitError(enc, fmt.Sprintf("--owner-instructions: opening the database: %v", err))
			return nil
		}
		systemPrompt, err = withOwnerInstructions(database, systemPrompt)
		_ = database.Close()
		if err != nil {
			emitError(enc, fmt.Sprintf("--owner-instructions: %v", err))
			return nil
		}
	}

	queryOpts.ReadFolder, queryOpts.ToolEvents = readFolder, aiFlagEvents == "v2"
	if ownerTurnCompose(aiFlagCompose) && aiFlagTools == "chat" {
		// The goal chat's MCP child checks this turn and reads
		// its access from the turn's row (checkTurnBinding); only
		// the turn id rides the environment.
		if err := os.Setenv(orchestrator.TurnEnv, aiFlagTurn); err != nil {
			emitError(enc, fmt.Sprintf("setting %s: %v", orchestrator.TurnEnv, err))
			return nil
		}
		queryOpts.MCPEnvVars = []string{orchestrator.TurnEnv}
	}
	aiClient, cleanup, err := newQueryClient(cfg, dbPath, queryOpts)
	if err != nil {
		emitError(enc, fmt.Sprintf("preparing tools: %v", err))
		return nil
	}
	defer cleanup()
	if readFolder != "" && !toolRoutingEnabled(cfg, aiFlagModel) && !providers.ByID(cfg.AI.Provider).Caps.ReadsFolder() {
		// A provider with no file tools (ollama) would answer from the
		// prompt alone: refused before any model call, never a silent
		// answer (spec 2026-11-05 §3.3, read_folder none). A routed query
		// checks the provider it selects (toolRouteProvider).
		return refuseQuery(enc, providers.CapabilityError(cfg.AI.Provider, providers.ReviewReadonly,
			fmt.Errorf("--read-folder: the %s provider has no file tools, so it cannot read the folder; use %s for questions about code", cfg.AI.Provider,
				providers.Names(func(p providers.Provider) bool { return p.Caps.ReadsFolder() }))))
	}

	ctx, err = queryContext(ctx, aiFlagPurpose)
	if err != nil {
		return err
	}

	// A file the provider cannot take is refused before the turn is
	// written (spec G3): the owner's text and files stay in the draft.
	if err := precheckQueryFiles(ctx, dbPath, aiClient); err != nil {
		emitComposeError(enc, err)
		return nil
	}

	var persisted *queryPersist
	if aiFlagPersist {
		// The owner's row and the reply's placeholder are on disk before the
		// provider runs; a failed write sends nothing.
		if persisted, err = beginQueryPersist(ctx, cfg, dbPath, os.Stdout); err != nil {
			if aiFlagCompose != "" {
				// Deleted between compose and the start commit: not_found.
				emitComposeError(enc, composeNotFound(err))
				return nil
			}
			return failQueryStart(enc, err)
		}
		defer persisted.close()
	}

	// The owner's files go to the provider as it takes them (claude: content
	// blocks; codex: --image temp files; text files inline). The precheck
	// above refused a new message's file the provider cannot take; a Retry's
	// files, or a routed attempt's leaf, can still fail the written turn.
	textCh, errCh, sidCh, releaseFiles := sendQueryTurn(ctx, cfg, dbPath, aiClient, systemPrompt, prompt, persisted.files())
	defer releaseFiles()

	if aiFlagEvents == "v2" {
		streamQueryV2Observed(os.Stdout, v2TurnID(), textCh, errCh, sidCh, persisted.observer(ctx))
		return nil
	}
	streamQueryV1(enc, textCh, errCh, sidCh)
	return nil
}

// streamQueryV1 writes the v1 protocol (text/reset/session_id/error/done).
func streamQueryV1(enc *json.Encoder, textCh <-chan ai.StreamChunk, errCh <-chan error, sidCh <-chan string) {
	// Drain text channel (main stream). A tool-boundary chunk becomes a "reset"
	// event so the desktop drops the pre-tool preamble and renders only the
	// answer that follows the tool call.
	for chunk := range textCh {
		if route := chunk.Routing; route != nil {
			_ = enc.Encode(aiStreamEvent{Type: "routing", Provider: route.Provider, Model: route.Model,
				PreferredProvider: route.PreferredProvider, RoutingMode: route.Mode, Reason: route.Reason})
			continue
		}
		if chunk.ToolBoundary {
			_ = enc.Encode(aiStreamEvent{Type: "reset"})
			continue
		}
		_ = enc.Encode(aiStreamEvent{Type: "text", Text: chunk.Text})
	}

	// Drain session ID (at most one value)
	for sid := range sidCh {
		if sid != "" {
			_ = enc.Encode(aiStreamEvent{Type: "session_id", SessionID: sid})
		}
	}

	// Check for errors
	for err := range errCh {
		if err != nil {
			code, reason, retry := queryErrorClass(err)
			_ = enc.Encode(aiStreamEvent{Type: "error", Error: logredact.Full(err), Code: code, Retryable: retry, Reason: reason})
		}
	}

	_ = enc.Encode(aiStreamEvent{Type: "done"})
}

func runAITest(_ *cobra.Command, _ []string) error {
	enc := json.NewEncoder(os.Stdout)

	cfg, err := config.Load(flagConfig)
	if err != nil {
		return enc.Encode(map[string]any{
			"ok":    false,
			"error": "Could not read provider configuration",
		})
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if applyProviderOverride(cfg) != nil {
		// The Desktop's onboarding parses this probe's JSON: an unknown
		// --provider keeps its "Unknown AI provider" answer below.
		cfg.AI.Provider = flagProvider
	}
	wireLLMUsage(cfg)

	_, model := providers.ResolveModelsFor(cfg, cfg.AI.Provider)
	if aiFlagModel != "" {
		model = aiFlagModel
	}

	// Explicit single-provider probe: never enter the fallback router or mount
	// chat tools. The same canonical batch leaves enforce startup isolation.
	if _, known := providers.CapsFor(cfg.AI.Provider); !known {
		return enc.Encode(map[string]any{"ok": false, "error": "Unknown AI provider", "provider": cfg.AI.Provider, "model": model})
	}
	leafCfg := *cfg
	if aiTestCLIPath != "" {
		if !providers.RunsChild(cfg.AI.Provider) {
			return enc.Encode(map[string]any{"ok": false, "error": "CLI path is unavailable for HTTP providers", "provider": cfg.AI.Provider, "model": model})
		}
		leafCfg.ClaudePath, leafCfg.CodexPath = aiTestCLIPath, aiTestCLIPath
		// A map of its own: cfg's is shared.
		leafCfg.Agents = map[string]config.AgentConfig{cfg.AI.Provider: {Path: aiTestCLIPath}}
	}
	// Consent and the policy per call (BGAI-02): the owner's own test runs;
	// a background child of this command is refused while paused.
	gen := policyCheckedGenerator{
		inner:    transport.For(cfg.AI.Provider).NewGenerator(transport.Options{Config: &leafCfg, Model: model, IsolatedChild: true, ConnectionTest: true}),
		provider: cfg.AI.Provider,
	}
	ctx, shutdown := notifyShutdownContext(context.Background(), stderrLogf)
	defer shutdown()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	err = providers.Allowed(cfg.AI.Provider)
	if err == nil && aiTestCLIPath != "" {
		err = checkTestCLIPath(ctx, &leafCfg)
	}
	var answered string
	if err == nil {
		answered, err = runConnectionProbe(ctx, cfg.AI.Provider, gen)
	}
	if err != nil {
		return enc.Encode(map[string]any{"ok": false, "error": connectionTestError(err), "error_code": connectionTestCode(err), "provider": cfg.AI.Provider, "model": model})
	}

	// With no model asked for, the CLI chose: name the one that answered.
	return enc.Encode(map[string]any{
		"ok":       true,
		"provider": cfg.AI.Provider,
		"model":    cmp.Or(model, answered),
	})
}

// errTestCLIPath is a --cli-path that the provider's module will not run.
var errTestCLIPath = errors.New("the CLI at this path cannot be used")

// checkTestCLIPath refuses a --cli-path that a module building its own clients
// would replace with the CLI its finder knows (a missing file, an old
// version, for OpenCode a relative path): the test would pass on another binary
// than the one named.
// The claude and codex transports run the path as it is. It can run the CLI's
// version check, so it comes behind the policy and the consent. The finder is
// off here: no other binary runs.
func checkTestCLIPath(ctx context.Context, cfg *config.Config) error {
	if err := aiconsent.Check(ctx); err != nil {
		return err
	}
	h, _ := harness.Lookup(harness.ID(cfg.AI.Provider))
	if h == nil {
		return nil // no module: nothing to find
	}
	if _, builds := harness.As[llmclient.Builder](h); !builds || h.Setup() == nil {
		return nil
	}
	noFinder := func() (string, error) { return "", errTestCLIPath }
	env := harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{h.ID(): {Binary: noFinder}}}
	// A module may answer a relative path as the absolute one of the same file.
	asked, err := filepath.Abs(aiTestCLIPath)
	if bin, _ := h.Setup().Binary(env); err != nil || bin == "" || filepath.Clean(bin) != asked {
		return providers.WithFailure(cfg.AI.Provider, providers.Transport, errTestCLIPath)
	}
	return nil
}

// The Desktop boundary contains classifications, never arbitrary child stderr,
// owner paths, tokens or managed-configuration contents.
func connectionTestCode(err error) providers.ErrorCategory {
	var failure *providers.Failure
	if errors.As(err, &failure) {
		return failure.Category
	}
	return providers.Unknown
}

func connectionTestError(err error) string {
	if errors.Is(err, aiconsent.ErrPaused) {
		return aiconsent.ErrPaused.Error() + "."
	}
	if errors.Is(err, errProbeNonceMissing) { // error_code stays invalid_output
		return "Codex answered but ignored Watchtower's instructions. Update the Codex CLI, or check its config, and test again."
	}
	if errors.Is(err, errTestCLIPath) {
		return "The CLI at this path cannot be used. Give the full path of a supported version, or clear it to find the CLI automatically."
	}
	var failure *providers.Failure
	if errors.As(err, &failure) {
		return "Provider request failed (" + string(failure.Category) + ")."
	}
	return "Provider request failed. Check the CLI installation and sign-in in Terminal."
}

// aiModelsProvider is one provider entry in the `ai models` output.
type aiModelsProvider struct {
	providers.Provider
	ResolvedLight  string   `json:"resolved_light"`
	ResolvedStrong string   `json:"resolved_strong"`
	Models         []string `json:"models,omitempty"`
	Error          string   `json:"error,omitempty"`
	// Subscription is the registry's plan facts (providers.Subscription)
	// for a provider that runs on the owner's own plan: the Desktop's
	// background AI consent copy reads them from here, never from a Swift
	// copy keyed by provider name (LLMTRANSPORT-01).
	Subscription *aiModelsSubscription `json:"subscription,omitempty"`
}

// aiModelsSubscription is providers.Subscription on the wire.
type aiModelsSubscription struct {
	AgentName string `json:"agent_name"`
	Plan      string `json:"plan"`
	Usage     string `json:"usage"`
	Limit     string `json:"limit"`
}

// aiModelsOutput is the JSON envelope of `ai models --json`.
type aiModelsOutput struct {
	ActiveProvider string             `json:"active_provider"`
	Providers      []aiModelsProvider `json:"providers"`
}

func runAIModels(cmd *cobra.Command, _ []string) error {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := applyFlagOverrides(cfg); err != nil {
		return err
	}

	ctx, cancel := notifyShutdownContext(context.Background(), stderrLogf)
	defer cancel()

	out := aiModelsOutput{ActiveProvider: providers.ByID(cfg.AI.Provider).ID}
	for _, p := range providers.All() {
		entry := aiModelsProvider{Provider: p}
		// The Desktop's reserve picker reads capabilities.reserve_peer:
		// derived from the effective fallback list, never the table's.
		entry.Caps.ReservePeer = providers.CatalogPeer(p.ID, cfg, providers.Wired)
		entry.ResolvedLight, entry.ResolvedStrong = providers.ResolveModelsFor(cfg, p.ID)
		entry.Models = p.KnownModels
		if sub := p.Subscription; sub != (providers.Subscription{}) {
			entry.Subscription = &aiModelsSubscription{AgentName: sub.AgentName, Plan: sub.Plan, Usage: sub.Usage, Limit: sub.Limit}
		}
		if p.LiveModels {
			// Best-effort: an unreachable server yields an empty list plus an
			// error string, never a failing command.
			models, err := ollama.ListModels(ctx, cfg.AI.OllamaURL)
			if err != nil {
				entry.Error = logredact.Full(err)
			} else {
				entry.Models = models
			}
		}
		out.Providers = append(out.Providers, entry)
	}

	w := cmd.OutOrStdout()
	if aiModelsFlagJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	for _, p := range out.Providers {
		active := " "
		if p.ID == out.ActiveProvider {
			active = "*"
		}
		fmt.Fprintf(w, "%s %s (%s)\n", active, p.DisplayName, p.ID)
		fmt.Fprintf(w, "    light:  %s\n", modelOrHint(p, p.ResolvedLight))
		fmt.Fprintf(w, "    strong: %s\n", modelOrHint(p, p.ResolvedStrong))
		if p.LiveModels {
			switch {
			case p.Error != "":
				fmt.Fprintf(w, "    models: unavailable (%s)\n", p.Error)
			case len(p.Models) == 0:
				fmt.Fprintf(w, "    models: none installed\n")
			default:
				fmt.Fprintf(w, "    models: %s\n", strings.Join(p.Models, ", "))
			}
		}
	}
	return nil
}

// modelOrHint renders an empty model of p instead of a blank: a local server
// has no default, so there it is an instruction; a CLI picks one itself.
func modelOrHint(p aiModelsProvider, model string) string {
	if model == "" {
		if !p.LiveModels {
			return "(provider default)"
		}
		return "(not set — pick a model, e.g. via ai.models.strong)"
	}
	return model
}

func emitError(enc *json.Encoder, msg string) {
	if aiFlagEvents == "v2" {
		_ = enc.Encode(chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: chat.CodeInternal, Message: msg, Retryable: true})
		return
	}
	_ = enc.Encode(aiStreamEvent{Type: "error", Error: msg})
	_ = enc.Encode(aiStreamEvent{Type: "done"})
}

// v2TurnID is the turn id `ai query --events v2` stamps on its events: the
// --turn flag when given (tool-bearing chats pass one), else "query".
func v2TurnID() string {
	if aiFlagTurn != "" {
		return aiFlagTurn
	}
	return "query"
}

// streamQueryV2 renders a one-shot query as protocol-v2 events: turn_start,
// text_delta per chunk (a tool boundary never wipes text), tool_start/
// tool_end and usage from a provider with the chat events on
// (transport.Options.ToolEvents), then turn_done —
// or, on failure, one classified turn error in its place.
func streamQueryV2(w io.Writer, turnID string, textCh <-chan ai.StreamChunk, errCh <-chan error, sidCh <-chan string) {
	streamQueryV2Observed(w, turnID, textCh, errCh, sidCh, nil)
}

// streamQueryV2Observed is streamQueryV2 with observe (when set) hearing
// every event after it is written — the --persist writer.
func streamQueryV2Observed(w io.Writer, turnID string, textCh <-chan ai.StreamChunk, errCh <-chan error, sidCh <-chan string,
	observe func(chat.Event)) {
	out := chat.NewEventWriter(w)
	out.Observe = observe
	_ = out.Emit(chat.Event{Type: chat.EventTurnStart, TurnID: turnID})
	for chunk := range textCh {
		for _, e := range chat.ChunkEvents(turnID, chunk) {
			_ = out.Emit(e)
		}
	}
	sid := ""
	for s := range sidCh {
		if s != "" {
			sid = s
		}
	}
	for err := range errCh {
		if err != nil {
			code, reason, retry := queryErrorClass(err)
			_ = out.Emit(chat.Event{Reason: reason, Type: chat.EventError, TurnID: turnID, Code: code, Message: logredact.Full(err), Retryable: retry})
			return
		}
	}
	_ = out.Emit(chat.Event{Type: chat.EventTurnDone, TurnID: turnID, Status: chat.StatusComplete, SessionID: sid})
}

// queryErrorClass is a failed query's code, reason and retry hint: the
// router's deferral is "quota_wait", a refused file attachment_unsupported,
// anything else chat.ClassifyFailure (a typed failure first, the Claude text
// matcher only for an untyped error).
func queryErrorClass(err error) (code, reason string, retryable bool) {
	var refused *chat.AttachmentError
	if errors.As(err, &refused) {
		return chat.CodeAttachmentUnsupported, "", false // a file this provider cannot take: retrying the same turn fails again
	}
	if errors.Is(err, chatstore.ErrConsoleRetired) {
		return chat.CodeInternal, "", false // an old console chat takes no turn, now or on a retry (#3058)
	}
	code, reason, retryable = chat.ClassifyFailure(err)
	if errors.Is(err, providerrouting.ErrDeferred) {
		return code, "quota_wait", false
	}
	return code, reason, retryable
}

// checkQueryPersistCompose runs the persist check, then the compose check.
func checkQueryPersistCompose(cmd *cobra.Command) error {
	if err := checkQueryPersist(); err != nil {
		return err
	}
	return checkQueryCompose(cmd)
}

// failQueryStart reports a failed persist start: a retired console chat is a
// refused (failed) command, anything else a setup error (exit 0).
func failQueryStart(enc *json.Encoder, err error) error {
	if errors.Is(err, chatstore.ErrConsoleRetired) {
		return refuseQuery(enc, err)
	}
	emitError(enc, err.Error())
	return nil
}

// refuseQuery ends a query refused before any model call: the error as the
// requested protocol's event (v2: one classified error; v1: error + done),
// and a failed exit carrying err for stderr. Unlike emitError's setup
// errors (exit 0), a refused capability is a failed command: a caller that
// skipped its own capability check must not read the run as answered.
func refuseQuery(enc *json.Encoder, err error) error {
	code, reason, retry := queryErrorClass(err)
	if aiFlagEvents == "v2" {
		_ = enc.Encode(chat.Event{Type: chat.EventError, TurnID: v2TurnID(), Code: code, Reason: reason,
			Message: logredact.Full(err), Retryable: retry})
	} else {
		_ = enc.Encode(aiStreamEvent{Type: "error", Error: logredact.Full(err), Code: code, Reason: reason, Retryable: retry})
		_ = enc.Encode(aiStreamEvent{Type: "done"})
	}
	return &exitCodeError{code: 1, err: err}
}

// resolveReadFolder resolves --read-folder to the folder of a workbench in
// the database at dbPath: absolute, symlinks resolved, an existing directory
// bound to a workbench (a subfolder is not). "" without the flag. Any
// refusal is a usage error (exit 2), as is combining it with --tools other
// than `--tools chat` on a provider with the chat gate (readFolderToolsErr).
// --read-folder-ask N instead names the folder by a spec/plan review ask
// (resolveReviewReadFolder), and --read-folder-round N by a diff review
// round (resolveRoundReadFolder); each excludes the other two, and takes
// --tools the same way.
func resolveReadFolder(cmd *cobra.Command, dbPath, provider string) (string, error) {
	// An explicit id flag is a request even at 0: refused, never ignored.
	roundGiven := cmd.Flags().Changed("read-folder-round")
	askGiven := cmd.Flags().Changed("read-folder-ask")
	if roundGiven {
		if aiFlagReadFolder != "" || askGiven {
			return "", usageError("give one of --read-folder, --read-folder-ask or --read-folder-round")
		}
		if err := readFolderToolsErr("--read-folder-round", provider); err != nil {
			return "", err
		}
		return resolveRoundReadFolder(dbPath, aiFlagReadFolderRound)
	}
	if askGiven {
		if aiFlagReadFolder != "" {
			return "", usageError("give --read-folder or --read-folder-ask, not both")
		}
		if err := readFolderToolsErr("--read-folder-ask", provider); err != nil {
			return "", err
		}
		return resolveReviewReadFolder(dbPath, aiFlagReadFolderAsk)
	}
	if aiFlagReadFolder == "" {
		return "", nil
	}
	if err := readFolderToolsErr("--read-folder", provider); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(aiFlagReadFolder)
	if err != nil {
		return "", usageError("--read-folder %s: %v", aiFlagReadFolder, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", usageError("--read-folder %s: %v", aiFlagReadFolder, err)
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", usageError("--read-folder %s: not a directory", aiFlagReadFolder)
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return "", usageError("--read-folder: opening the database: %v", err)
	}
	defer func() { _ = database.Close() }()
	// Any live folder of any bench, not only a home folder (multi-folder
	// workbench, spec 2026-11-18 §6.1): the folder itself, as stored.
	f, err := database.LiveFolderByPath(cmdContext(cmd), database, resolved)
	if err != nil {
		if errors.Is(err, db.ErrWorkbenchNotFound) {
			return "", usageError("--read-folder %s: not a workbench folder", aiFlagReadFolder)
		}
		return "", usageError("--read-folder %s: %v", aiFlagReadFolder, err)
	}
	return f.FolderPath, nil
}

// readFolderToolsErr refuses --tools on a read-folder run (flag names the
// folder flag), except `--tools chat` on a provider whose capability row has
// the chat gate (chat workbench parity spec 2026-12-03, §1): there every
// tool call of the run can be held for the owner. A provider without it
// (codex, whose shell reads anything under its read-only sandbox) keeps the
// folder run tool-free, so no write tool or Quick Connection is a way out
// for what it read. A routed run checks the provider it selects
// (toolRouteProvider.checkLeaf).
func readFolderToolsErr(flag, provider string) error {
	switch {
	case aiFlagTools == "":
		return nil
	case aiFlagTools == "chat" && providers.CapsOf(provider).ChatGate:
		return nil
	case aiFlagTools == "chat":
		return usageError("%s with --tools chat needs a provider with the chat gate; the %s provider runs it without --tools", flag, provider)
	default:
		return usageError("%s runs without --tools (or with --tools chat on a provider with the chat gate)", flag)
	}
}

// resolveReviewReadFolder is --read-folder-ask's folder: the one the reviewer
// of spec/plan review ask askID read, computed by the reviewer's own
// specreview.ReadFolder (the session's recorded working directory when it is
// still a directory, else the workbench folder), then symlink-resolved and
// checked to be a directory. The reviewer reads that same path, so a recorded
// folder that is now a symlink leads both to its target. Any failure is a
// usage error (exit 2).
func resolveReviewReadFolder(dbPath string, askID int64) (string, error) {
	if askID <= 0 {
		return "", usageError("--read-folder-ask %d: not an ask id", askID)
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return "", usageError("--read-folder-ask: opening the database: %v", err)
	}
	defer func() { _ = database.Close() }()
	ask, err := database.GetOwnerAskByID(askID)
	if err != nil {
		return "", usageError("--read-folder-ask %d: %v", askID, err)
	}
	if t := specreview.DocType(ask.DocType); ask.Kind != "review" || (t != specreview.Spec && t != specreview.Plan) {
		return "", usageError("--read-folder-ask %d: not a spec or plan review", askID)
	}
	dir, err := specreview.ReadFolder(context.Background(), database, ask)
	if err != nil {
		return "", usageError("--read-folder-ask %d: %v", askID, err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", usageError("--read-folder-ask %d: %v", askID, err)
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", usageError("--read-folder-ask %d: not a directory", askID)
	}
	return resolved, nil
}

// resolveRoundReadFolder is --read-folder-round's folder: the one diff review
// round roundID was taken from (review_rounds.folder_root — the session's
// worktree, or the workbench's folder inside it for a workbench bound to a
// repository subfolder; a branch-tip round's folder too), symlink-resolved and
// checked to be a directory. Owner, ask #611: the branch-review reviewer names
// its folder by the round, so --read-folder stays workbench folders only. Any
// failure is a usage error (exit 2); there is no fallback to the workbench
// folder.
func resolveRoundReadFolder(dbPath string, roundID int64) (string, error) {
	if roundID <= 0 {
		return "", usageError("--read-folder-round %d: not a review round id", roundID)
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return "", usageError("--read-folder-round: opening the database: %v", err)
	}
	defer func() { _ = database.Close() }()
	round, err := database.ReviewRoundByID(roundID)
	if err != nil {
		return "", usageError("--read-folder-round %d: %v", roundID, err)
	}
	if round == nil {
		return "", usageError("--read-folder-round %d: no such review round", roundID)
	}
	// EvalSymlinks("") is ".", the CLI's own cwd: an empty or relative
	// recorded folder is refused, never read relative to the process.
	if !filepath.IsAbs(round.FolderRoot) {
		return "", usageError("--read-folder-round %d: the round records no absolute folder", roundID)
	}
	resolved, err := filepath.EvalSymlinks(round.FolderRoot)
	if err != nil {
		return "", usageError("--read-folder-round %d: %v", roundID, err)
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return "", usageError("--read-folder-round %d: not a directory", roundID)
	}
	return resolved, nil
}

func chatMCPArgs() []string {
	args := []string{"--chat", "--surface", aiFlagSurface, "--conversation", strconv.FormatInt(aiFlagConversation, 10), "--turn", aiFlagTurn}
	if aiFlagContextType != "" {
		args = append(args, "--context-type", aiFlagContextType, "--context-id", aiFlagContextID)
	}
	if aiFlagChatWorkbench > 0 {
		args = append(args, "--"+chatWorkbenchFlag, strconv.FormatInt(aiFlagChatWorkbench, 10))
	}
	return append(args, configScopeArgs()...)
}

// configScopeArgs hands this process's --config and --workspace to a child
// `watchtower` (an agent's MCP server, a chat session), so it reads the same
// workspace's database and judges by the same On This Mac Only setting; a file
// the child finds by itself is left out. One named by WATCHTOWER_CONFIG_PATH goes
// too: codex starts MCP servers with a filtered environment. --workspace is a
// name, not a path.
func configScopeArgs() []string {
	var args []string
	if path := otherConfigPath(); path != "" {
		args = append(args, "--config", path)
	}
	if flagWorkspace != "" {
		args = append(args, "--workspace", flagWorkspace)
	}
	return args
}

// configScopeEnv hands the config file on in the environment, for a child
// whose command line is not ours: a workbench session, whose stored hooks and
// MCP registration name no config, and a recipe's shell command. nil = the child
// finds the file by itself.
func configScopeEnv() []string {
	if path := otherConfigPath(); path != "" {
		return []string{configPathEnv + "=" + path}
	}
	return nil
}

// otherConfigPath is this process's config file, "" when a child comes to the
// same one by itself: the built-in default, and no WATCHTOWER_CONFIG_PATH in
// the environment it inherits that names another. The child may start in
// another folder, so a relative path is joined to this process's working
// folder; an absolute one goes as given (never cleaned: through a symlink,
// "a/link/.." is not "a").
func otherConfigPath() string {
	if flagConfig == "" || flagConfig == builtinConfigPath() && flagConfig == defaultConfigPath() {
		return ""
	}
	return ownConfigPath()
}

// ownConfigPath is this process's config file, absolute (localOnlyPath: an
// empty --config counts as not given).
func ownConfigPath() string {
	path := localOnlyPath()
	if path != "" && !filepath.IsAbs(path) {
		if cwd, err := os.Getwd(); err == nil {
			return filepath.Join(cwd, path)
		}
	}
	return path
}

// isExecutableFile reports whether p is a regular file with an execute bit.
func isExecutableFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// runAIWhich prints the agent binary Go would run. found is false when the
// lookup returned the bare fallback name, nothing, an error, or a path that
// is not an executable file — a configured override that is not executable
// included, since Go would run it rather than fall back; path is then "".
func runAIWhich(cmd *cobra.Command, _ []string) error {
	kind, ok := agentkind.Parse(flagProvider)
	if !ok {
		return &exitCodeError{code: 2, err: fmt.Errorf("ai which: --provider must be %s, got %q", agentkind.Choices("or"), flagProvider)}
	}
	provider := string(kind)
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	path, bare := sessionagent.MustFor(kind).Binary(agentSeamsEnv(cfg))
	if path == bare || !isExecutableFile(path) {
		path = ""
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"provider": provider, "path": path, "found": path != ""})
}
