package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/agentkind"
	"watchtower/internal/aiconsent"
	"watchtower/internal/chat"
	"watchtower/internal/chatdir"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/prompts"
	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
)

// terminalTitleGeneratorFactory is the seam tests override to inject a mock
// generator. The user message is the owner's own typed text, which the CLI
// generators always pass on stdin (CHAT-04: owner text is never on argv).
var terminalTitleGeneratorFactory = func(cfg *config.Config) digest.Generator {
	return cliGenerator(cfg)
}

// terminalClaudeDir is the seam tests point at a temp dir: Claude Code's
// config directory, under which transcripts live in projects/*/<id>.jsonl
// and the session registry the staleness probe reads (`workbench
// session-probe`, board #411) in sessions/<pid>.json.
var terminalClaudeDir = defaultTerminalClaudeDir

// defaultTerminalClaudeDir is always `~/.claude`, never `CLAUDE_CONFIG_DIR`:
// the same rule as the Desktop's `ClaudeTranscript.defaultConfigDir` (a dual
// path: move both at once), and the dir the session probe's registry read
// uses. An env override could point Watchtower at a
// TCC-protected folder, and the app's environment need not match the login
// shell the embedded claude runs in.
func defaultTerminalClaudeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// terminalCodexHome is the seam tests point at a temp dir: Codex's home,
// under which rollouts live in sessions/YYYY/MM/DD/rollout-*-<id>.jsonl.
var terminalCodexHome = defaultTerminalCodexHome

// defaultTerminalCodexHome is `$CODEX_HOME` when it is set to an absolute
// path, else `~/.codex` (Codex's own rule).
func defaultTerminalCodexHome() string {
	if dir := os.Getenv("CODEX_HOME"); filepath.IsAbs(dir) {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// agentSeamsEnv is the harness Env over cfg with each module's home and
// binary read through this package's test seams (terminalClaudeDir,
// claudeFindBinary, terminalCodexHome, codexFindBinary), at call time so a
// test's swap holds.
func agentSeamsEnv(cfg *config.Config) harness.Env {
	return harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{
		harness.ID(agentkind.Claude): {
			Home:   func() string { return terminalClaudeDir() },
			Binary: func() (string, error) { return claudeFindBinary(), nil },
		},
		harness.ID(agentkind.Codex): {
			Home:   func() string { return terminalCodexHome() },
			Binary: func() (string, error) { return codexFindBinary() },
		},
	}}
}

const terminalTitleOwnerChars = 2000

var terminalTitleFlagDBPath string

var terminalCmd = &cobra.Command{
	Use:   "terminal",
	Short: "Embedded terminal session helpers (used by the desktop app)",
}

var terminalTitleCmd = &cobra.Command{
	Use:   "title <session-id>",
	Short: "Name an embedded coding-agent session from the owner's first messages",
	Long: `Generates a short name for a coding agent's terminal session from the
owner's first messages in its transcript and stores it with title_source='ai'.
A shell session, an owner-chosen title or an earlier AI title is left alone,
and a session with no owner message yet (or a transcript in a format this
reader does not parse) makes no AI call: the command prints
{"title":"","written":false} and exits 0.`,
	Args: cobra.ExactArgs(1),
	RunE: runTerminalTitle,
}

func init() {
	rootCmd.AddCommand(terminalCmd)
	terminalCmd.AddCommand(terminalTitleCmd)
	terminalTitleCmd.Flags().StringVar(&terminalTitleFlagDBPath, "db-path", "", "SQLite database path (overrides the workspace default)")
	terminalTitleCmd.Flags().Bool("json", true, "Print the JSON envelope (always on; accepted for symmetry)")
}

type terminalTitleResult struct {
	Title   string `json:"title"`
	Written bool   `json:"written"`
}

func runTerminalTitle(cmd *cobra.Command, args []string) error {
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("invalid terminal session id %q", args[0])
	}
	cfg, database, err := openTerminalTitleDB()
	if err != nil {
		return err
	}
	defer database.Close()

	sess, err := sessionagent.LoadSession(database, id)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(cmd.OutOrStdout())
	kind, isAgent := agentkind.Parse(sess.Kind)
	if !isAgent || sess.TitleSource != "auto" || !sess.AgentSessionID.Valid {
		return enc.Encode(terminalTitleResult{Title: sess.Title, Written: false})
	}

	owner, err := terminalOwnerText(cmd, database, kind, sess)
	if err != nil {
		return err
	}
	if owner == "" {
		return enc.Encode(terminalTitleResult{})
	}
	ctx := cmd.Context()
	if ctx == nil { // RunE invoked directly (tests)
		ctx = context.Background()
	}
	title, err := generateTerminalTitle(ctx, cmd.ErrOrStderr(), database, terminalTitleGeneratorFactory(cfg), owner)
	if err != nil {
		return err
	}
	written, err := database.SetTerminalSessionAITitle(id, title)
	if err != nil {
		return err
	}
	return enc.Encode(terminalTitleResult{Title: title, Written: written})
}

// openTerminalTitleDB loads the config and opens the workspace database (or
// --db-path).
func openTerminalTitleDB() (*config.Config, *db.DB, error) {
	cfg, err := config.Load(flagConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("loading config: %w", err)
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := applyProviderOverride(cfg); err != nil {
		return nil, nil, err
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		return nil, nil, err
	}
	dbPath := terminalTitleFlagDBPath
	if dbPath == "" {
		dbPath = cfg.DBPath()
	}
	database, err := db.Open(dbPath)
	if err != nil {
		return nil, nil, fmt.Errorf("opening database: %w", err)
	}
	return cfg, database, nil
}

// generateTerminalTitle asks gen (the light tier) for a title of the owner's
// messages; an empty answer, or one that replies instead of naming, is an
// error.
func generateTerminalTitle(ctx context.Context, stderr io.Writer, database *db.DB, gen digest.Generator, owner string) (string, error) {
	tmpl, _, err := prompts.Resolve(prompts.New(database, nil), prompts.TerminalTitle, "")
	if err != nil {
		fmt.Fprintf(stderr, "terminal title: using the default prompt: %v\n", err)
	}
	reply, _, _, err := gen.Generate(digest.WithSource(ctx, "terminal.title"), tmpl, owner, "")
	if err != nil {
		return "", fmt.Errorf("generating the title: %w", err)
	}
	title := chat.CleanTitle(reply)
	if title == "" {
		return "", fmt.Errorf("the model returned an empty title")
	}
	if n := len(strings.Fields(chat.TitleLine(reply))); n > terminalTitleMaxWords {
		return "", fmt.Errorf("the model answered instead of naming the session (%d words)", n)
	}
	return title, nil
}

// daemonTerminalTitleGenerator is the daemon's generator for the phone's
// session titles and Watchman goal drafts: the consent check runs per call (the daemon process is
// background), so the caller marks the call aiconsent.WithOwnerStarted.
var daemonTerminalTitleGenerator = func(cfg *config.Config) digest.Generator {
	return routedGenerator(cfg, checkedGenerator(cfg), nil, 0)
}

// daemonSessionTitle is the hub's Options.SessionTitle (#2720): it names a
// session the phone started without a target after the phone's brief — the
// owner's first message, so no transcript is read — only over the
// provisional title ('auto'): an owner rename and an earlier AI title (the
// Mac's poll, if it got there first) are kept. The start is the owner's
// gesture, so the call is an owner call in this background process.
func daemonSessionTitle(cfg *config.Config, database *db.DB) func(ctx context.Context, sessionID int64, brief string) error {
	return func(ctx context.Context, sessionID int64, brief string) error {
		brief = strings.TrimSpace(brief)
		if brief == "" {
			return nil
		}
		sess, err := sessionagent.LoadSession(database, sessionID)
		if err != nil {
			return err
		}
		if _, isAgent := agentkind.Parse(sess.Kind); !isAgent || sess.TitleSource != "auto" {
			return nil
		}
		// The Mac's path reads at most terminalTitleOwnerChars of the owner's
		// text; the phone's brief may be longer.
		if r := []rune(brief); len(r) > terminalTitleOwnerChars {
			brief = string(r[:terminalTitleOwnerChars])
		}
		title, err := generateTerminalTitle(aiconsent.WithOwnerStarted(ctx), io.Discard, database,
			daemonTerminalTitleGenerator(cfg), brief)
		if err != nil {
			return err
		}
		// A call the hub's close or the deadline cut writes nothing late.
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err = database.SetTerminalSessionAITitle(sessionID, title)
		return err
	}
}

// terminalTitleMaxWords bounds an accepted name: the prompt asks for 3 to 6
// words, and a longer title line is the model replying to the owner's
// message, not naming it. A backstop only: a short reply ("I cannot see the
// image") or one in a script written without spaces passes, and is left to
// the prompt's never-answer rule.
const terminalTitleMaxWords = 8

// terminalOwnerText reads the owner's typed messages from the session's
// transcript. A transcript the agent has not written yet, or one in a format
// the reader does not parse (a compressed Codex rollout), reads as empty: no
// title change.
func terminalOwnerText(cmd *cobra.Command, database *db.DB, kind agentkind.Kind, sess *db.TerminalSession) (string, error) {
	owner, err := readTerminalOwnerText(database, kind, sess)
	switch {
	case errors.Is(err, terminal.ErrNoTranscript):
		return "", nil
	case errors.Is(err, terminal.ErrUnsupportedTranscript):
		fmt.Fprintf(cmd.ErrOrStderr(), "terminal title: %v\n", err)
		return "", nil
	}
	return owner, err
}

func readTerminalOwnerText(database *db.DB, kind agentkind.Kind, sess *db.TerminalSession) (string, error) {
	a, ok := sessionagent.For(kind)
	if !ok {
		return "", fmt.Errorf("not an agent kind: %q", kind)
	}
	file, err := chatdir.DatabaseFile(database)
	if err != nil {
		return "", err
	}
	sessionID := sess.AgentSessionID.String
	row := sessionagent.Row{SessionID: sessionID, TranscriptPath: sess.TranscriptPath.String,
		Home: a.Home(sessionEnv(agentSeamsEnv(nil), database, sessionID)), Dir: harness.SessionDir(file, sess.ID),
		Briefed: sess.ParentSessionID.Valid || sess.AutomationRunID.Valid}
	return a.Transcript(row).OwnerText(terminalTitleOwnerChars)
}
