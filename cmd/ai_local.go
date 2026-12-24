package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/media"
	"watchtower/internal/ollama"
	"watchtower/internal/providers"
)

// The `ai local` verbs work while config.yaml's ai.local_only is damaged, which
// the schema-upgrade pre-run would refuse; openLocalWork looks after the
// database itself.
var aiLocalCmd = &cobra.Command{
	Use:               "local",
	Short:             "Process selected data on this Mac only",
	Long:              "Raw text of the sources chosen here goes only to a model on this Mac. While that model cannot run, the work waits; it never goes to the cloud by itself.",
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
}

var aiLocalStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show what stays on this Mac and whether the local model can run",
	Args:  cobra.NoArgs,
	RunE:  runAILocalStatus,
}

var aiLocalTestCmd = &cobra.Command{
	Use:   "test",
	Short: "Run one short made-up prompt on the local model",
	Args:  cobra.NoArgs,
	RunE:  runAILocalTest,
}

var aiLocalFlagJSON bool

// aiLocalDeps are the checks of the status and the test; tests replace some.
var aiLocalDeps localonly.Deps

const chooseLocalModel = "Choose a local model first"

func init() {
	aiCmd.AddCommand(aiLocalCmd)
	aiLocalCmd.AddCommand(aiLocalStatusCmd, aiLocalTestCmd, aiLocalSetCmd)
	for _, c := range []*cobra.Command{aiLocalStatusCmd, aiLocalTestCmd, aiLocalSetCmd} {
		c.Flags().BoolVar(&aiLocalFlagJSON, "json", false, "output JSON")
	}
}

// The states that are no localonly.Reason.
const (
	localOff      = "off"
	localReady    = "ready"
	localNoSource = "no_source"
	localManaged  = "managed" // off, and the organization forbids turning it on
)

// aiLocalStatusJSON is `ai local status --json`, what the settings screen
// shows. Text is the whole status line.
type aiLocalStatusJSON struct {
	State        string   `json:"state"`
	Text         string   `json:"text"`
	WaitingSince string   `json:"waiting_since"` // RFC 3339, "" when nothing waits
	HeldImages   int      `json:"held_images"`
	SkippedWeek  int      `json:"skipped_week"`
	Models       []string `json:"models"` // installed on this Mac, no cloud models
	Enabled      bool     `json:"enabled"`
	Sources      []string `json:"sources"`
	Model        string   `json:"model"`
	Server       string   `json:"server"`
	OnBattery    bool     `json:"on_battery"`
	Allowed      bool     `json:"allowed"`    // the organization allows local AI
	WorkError    string   `json:"work_error"` // why the waiting work could not be read
}

func runAILocalStatus(cmd *cobra.Command, _ []string) error {
	st := readLocalStatus(cmd.Context())
	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(st)
	}
	line := st.Text
	if st.State == localOff {
		line = "Off"
	}
	if st.Enabled && st.SkippedWeek > 0 {
		line += fmt.Sprintf("\nSkipped this week: %d", st.SkippedWeek)
	}
	if st.WorkError != "" {
		line += "\nWaiting work can't be read: " + st.WorkError
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), line)
	return err
}

func readLocalStatus(ctx context.Context) aiLocalStatusJSON {
	st := aiLocalStatusJSON{Models: []string{}, Allowed: providers.Allowed("ollama") == nil}
	ai, unread := localOnlySettings()
	cfg, repairable := (*config.Config)(nil), false
	if unread != nil {
		cfg, repairable = repairedLocalOnly()
		if cfg != nil {
			ai = cfg.AI
		}
		ai.LocalOnly.Enabled = true // the guard holds everything back
	} else if loaded, err := config.Load(flagConfig); err == nil {
		cfg = loaded
	}
	setting := ai.LocalOnly
	st.Enabled, st.Model, st.Server, st.OnBattery = setting.Enabled, setting.Model, ai.OllamaURL, setting.OnBattery
	st.Sources = append([]string{}, setting.Sources...)
	if st.Allowed && ai.OllamaURL != "" {
		// A server that does not answer lists none; the state says so.
		if models, err := ollama.LocalModels(ctx, ai.OllamaURL); err == nil {
			st.Models = append(st.Models, models...)
		}
	}
	since, err := st.readWork(cfg, setting)
	if err != nil {
		st.WorkError = err.Error()
	}

	st.State, st.Text = localStateOf(ctx, ai, st.Allowed)
	if unread != nil {
		st.State = string(localonly.SettingsUnread)
		st.Text = localonly.SettingsUnread.Text() + ". "
		if repairable {
			st.Text += repairLocalOnlyHint
		} else {
			st.Text += "Open config.yaml and correct it."
		}
		return st
	}
	switch st.State {
	case localOff, localManaged, localReady, localNoSource:
	default:
		if !since.IsZero() {
			st.Text += " · work has been waiting since " + since.Local().Format("15:04")
		}
	}
	return st
}

const repairLocalOnlyHint = "Turn the switch off, then on again to repair them."

// localStateOf is the state and its text for settings that can be read.
func localStateOf(ctx context.Context, ai config.AIConfig, allowed bool) (state, text string) {
	switch {
	case !ai.LocalOnly.Enabled && !allowed:
		return localManaged, "Managed by your organization"
	case !ai.LocalOnly.Enabled:
		return localOff, ""
	case allowed && len(ai.LocalOnly.Sources) == 0:
		return localNoSource, "Choose at least one source: nothing is protected yet"
	}
	deps := aiLocalDeps
	deps.Logf = func(string, ...any) {} // a look at the state is no waiting call
	err := localonly.Check(ctx, ai, deps)
	var wait *localonly.Waiting
	switch {
	case err == nil:
		return localReady, "Ready"
	case errors.As(err, &wait):
		return string(wait.Reason), wait.Reason.Text()
	}
	return string(localonly.ServerDown), localonly.ServerDown.Text() // the look was cancelled
}

// repairedLocalOnly is the config with what can be saved of a damaged
// ai.local_only; false when the damage is elsewhere in the file.
func repairedLocalOnly() (*config.Config, bool) {
	raw, err := os.ReadFile(localOnlyPath())
	if err != nil {
		return nil, false
	}
	kept, _ := config.SalvageLocalOnly(raw)
	off := kept
	off.Enabled = false
	repaired, err := config.RewriteLocalOnly(raw, off, nil)
	if err != nil {
		return nil, false
	}
	cfg, err := config.LoadBytes(repaired)
	if err != nil {
		return nil, false
	}
	return cfg, true
}

// readWork fills in what waits, is held or was skipped, and returns since when
// work waits (zero: nothing does).
func (st *aiLocalStatusJSON) readWork(cfg *config.Config, setting config.LocalOnlyConfig) (time.Time, error) {
	database, err := openLocalWork(cfg)
	if err != nil || database == nil {
		return time.Time{}, err
	}
	defer database.Close()
	since, waits, err := database.LocalWaitingSince()
	if err != nil {
		return time.Time{}, err
	}
	if waits {
		st.WaitingSince = since.UTC().Format(time.RFC3339)
	}
	if st.HeldImages, err = database.CountHeldMedia(media.HiddenKinds(coveredBy(setting))); err != nil {
		return since, err
	}
	st.SkippedWeek, err = database.CountLocalSkipped(time.Now().AddDate(0, 0, -7))
	return since, err
}

func coveredBy(setting config.LocalOnlyConfig) func(digest.RawSource) bool {
	return func(s digest.RawSource) bool { return setting.Covers(string(s)) }
}

// openLocalWork opens the workspace's database, nil when there is none that
// could hold waiting work: no workspace yet, no file, or one from before the
// tables existed. It creates and upgrades nothing.
func openLocalWork(cfg *config.Config) (*db.DB, error) {
	if cfg == nil {
		return nil, errors.New("the workspace is not known: config.yaml can't be read")
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); err != nil {
		if errors.Is(err, config.ErrNoWorkspace) {
			return nil, nil
		}
		return nil, err
	}
	if _, err := os.Stat(cfg.DBPath()); errors.Is(err, os.ErrNotExist) || cfg.DB.SchemaFormat < db.CurrentSchemaFormat {
		return nil, nil
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	return database, nil
}

// aiLocalTestJSON is `ai local test --json`. A failed test exits 0 with OK
// false and the reason.
type aiLocalTestJSON struct {
	OK            bool   `json:"ok"`
	Text          string `json:"text"`
	ContextTokens int    `json:"context_tokens"` // 0 when not found out
}

func runAILocalTest(cmd *cobra.Command, _ []string) error {
	got := aiLocalTest(cmd.Context())
	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(got)
	}
	line := got.Text
	if got.ContextTokens > 0 {
		line += fmt.Sprintf(" (context: %d tokens)", got.ContextTokens)
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), line)
	return err
}

func aiLocalTest(ctx context.Context) aiLocalTestJSON {
	ai, err := localOnlySettings()
	if err != nil {
		return aiLocalTestJSON{Text: localonly.SettingsUnread.Text()}
	}
	if ai.LocalOnly.Model == "" {
		return aiLocalTestJSON{Text: chooseLocalModel}
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return aiLocalTestJSON{Text: err.Error()}
	}
	wireLLMUsage(cfg)
	ctx, shutdown := notifyShutdownContext(ctx, stderrLogf)
	defer shutdown()
	tokens, err := localonly.Test(aiconsent.WithOwnerStarted(ctx), cfg, ai, aiLocalDeps)
	if err != nil {
		return aiLocalTestJSON{Text: err.Error(), ContextTokens: tokens}
	}
	return aiLocalTestJSON{OK: true, Text: "Ready", ContextTokens: tokens}
}
