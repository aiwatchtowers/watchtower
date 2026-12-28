package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/media"
	"watchtower/internal/netsec"
	"watchtower/internal/providers"
)

// The `ai local` verbs work while config.yaml's ai.local_only is damaged, which
// the schema-upgrade pre-run would refuse. They only read the database.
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

// aiLocalNow is the clock, whose zone is the owner's; tests set it.
var aiLocalNow = time.Now

var (
	// aiLocalLookLimit bounds all questions one command asks the server to
	// find out its state.
	aiLocalLookLimit = 5 * time.Second
	// aiLocalTestLimit bounds a whole test, loading the model included.
	aiLocalTestLimit = 5 * time.Minute
)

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
	localSlow     = "server_slow" // no answer in time; work may still run
	localManaged  = "managed"     // off, and the organization forbids turning it on
)

// aiLocalStatusJSON is `ai local status --json`, what the settings screen
// shows. Text is the whole status line.
type aiLocalStatusJSON struct {
	State        string `json:"state"`
	Text         string `json:"text"`
	WaitingSince string `json:"waiting_since"` // RFC 3339, "" when nothing waits
	// WaitingText is set only in the state "ready", when work has waited longer
	// than a daemon cycle: the model answers for itself, yet work does not get
	// through. It goes after Text.
	WaitingText string   `json:"waiting_text"`
	HeldImages  int      `json:"held_images"`
	SkippedWeek int      `json:"skipped_week"`
	Models      []string `json:"models"` // installed on this Mac, no cloud models
	Enabled     bool     `json:"enabled"`
	Sources     []string `json:"sources"`
	Model       string   `json:"model"`
	Server      string   `json:"server"`
	OnBattery   bool     `json:"on_battery"`
	Allowed     bool     `json:"allowed"`    // the organization allows local AI
	WorkError   string   `json:"work_error"` // why the waiting work could not be read
	// FileBroken: the switch is off, and Text says that config.yaml has to be
	// corrected.
	FileBroken bool `json:"file_broken"`
}

func runAILocalStatus(cmd *cobra.Command, _ []string) error {
	st := readLocalStatus(cmd.Context())
	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(st)
	}
	line := st.Text
	if line == "" {
		line = "Off"
	}
	if st.WaitingText != "" {
		line += " · " + st.WaitingText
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
	server := localserver.Registered()
	st := aiLocalStatusJSON{Models: []string{}, Allowed: providers.Allowed(string(server.ID())) == nil}
	_, refused := localOnlySettings() // the guard's own reading
	file, err := readLocalOnlyFile(localOnlyPath())
	unread := refused != nil || err != nil
	ai := config.AIConfig{}
	if file.cfg != nil {
		ai = file.cfg.AI
	}
	ai.LocalOnly = file.kept
	if unread {
		ai.LocalOnly.Enabled = true // the guard holds everything back
	}
	setting, address := ai.LocalOnly, server.ServerAddress(ai)
	st.Enabled, st.Model, st.Server, st.OnBattery = setting.Enabled, setting.Model, address, setting.OnBattery
	st.Sources = append([]string{}, setting.Sources...)
	since, lastReason, err := st.readWork(file.cfg, setting)
	if err != nil {
		st.WorkError = err.Error()
	}
	var seen localLook
	if st.Allowed && address != "" {
		seen = lookAtServer(ctx, ai)
		st.Models = append(st.Models, seen.models...)
	}

	noModels := ""
	if len(st.Models) == 0 {
		noModels = noModelsText(address, seen)
	}
	if unread {
		st.State = string(localonly.SettingsUnread)
		st.Text = file.unreadText(st.Allowed, noModels)
		return st
	}
	st.State, st.Text = localStateOf(ctx, ai, st.Allowed, seen)
	if st.State == localReady && lastReason == localonly.ModelNotLoaded {
		// The look does not load the model, so only the work can know.
		st.State, st.Text = string(lastReason), lastReason.Text()
	}
	switch st.State {
	case localOff:
		switch {
		case file.cfg == nil: // so the model and the server are not known
			st.Text = localonly.SettingsUnread.Text() + ". " + correctTheFile + "."
			st.FileBroken = true
		case setting.Model == "":
			st.Text = noModels
		}
	case localManaged, localNoSource, localSlow:
	case localReady:
		// Work of the running cycle may still be on its way.
		if !since.IsZero() && aiLocalNow().Sub(since) > daemonCycleLength(file.cfg) {
			st.WaitingText = "work has been waiting since " + sinceText(since, aiLocalNow())
		}
	default:
		if !since.IsZero() {
			st.Text += " · work has been waiting since " + sinceText(since, aiLocalNow())
		}
	}
	return st
}

// daemonCycleLength is how often the daemon goes through its work.
func daemonCycleLength(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Sync.PollInterval <= 0 {
		return config.DefaultPollInterval
	}
	return cfg.Sync.PollInterval
}

const localSlowText = "Local server is slow to answer"

// localLook is what the server said within aiLocalLookLimit.
type localLook struct {
	models []string
	state  localserver.State
	err    error
}

// slow: the time ran out. The guard waits longer for each answer, so this does
// not say that work cannot run.
func (l localLook) slow() bool { return errors.Is(l.err, context.DeadlineExceeded) }

func lookAtServer(ctx context.Context, ai config.AIConfig) localLook {
	ctx, cancel := context.WithTimeout(ctx, aiLocalLookLimit)
	defer cancel()
	model := ai.LocalOnly.Model
	if !ai.LocalOnly.Enabled {
		model = "" // only the menu needs the server
	}
	var l localLook
	server := localserver.Registered()
	l.models, l.state, l.err = server.Look(ctx, server.ServerAddress(ai), model)
	return l
}

// noModelsText says why there is no model to choose, which leaves the switch
// impossible to turn on.
func noModelsText(server string, seen localLook) string {
	u, err := url.Parse(server)
	switch {
	case err == nil && !netsec.IsLoopbackHost(u.Hostname()):
		return localonly.NotThisMac.Text()
	case seen.slow():
		return localSlowText
	case seen.err != nil:
		return localonly.ServerDown.Text()
	}
	return localonly.ModelMissing.Text()
}

// sinceText is the time in now's zone, with the day when it is another one,
// in the Desktop's short form (TimeFormatting.shortDateTime).
func sinceText(since, now time.Time) string {
	since = since.In(now.Location())
	if since.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return since.Format("15:04")
	}
	return since.Format("Jan 2, 15:04")
}

// localStateOf is the state and its text for settings that can be read.
func localStateOf(ctx context.Context, ai config.AIConfig, allowed bool, seen localLook) (state, text string) {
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
	if deps.CheckLoaded == nil {
		deps.CheckLoaded = func(context.Context, string, string) (localserver.State, error) { return seen.state, seen.err }
	}
	err := localonly.Check(ctx, ai, deps)
	var wait *localonly.Waiting
	switch {
	case err == nil:
		return localReady, "Ready"
	case errors.As(err, &wait) && wait.Reason == localonly.ServerDown && seen.slow():
		return localSlow, localSlowText
	case errors.As(err, &wait):
		return string(wait.Reason), wait.Reason.Text()
	}
	return string(localonly.ServerDown), localonly.ServerDown.Text() // the look was cancelled
}

// readWork fills in what waits, is held or was skipped, and returns since when
// work waits (zero: nothing does) and why the last call that waited did not run
// ("": not known). Work that no source of setting keeps here does not wait: its
// row is a leftover.
func (st *aiLocalStatusJSON) readWork(cfg *config.Config, setting config.LocalOnlyConfig) (since time.Time, lastReason localonly.Reason, err error) {
	database, err := openLocalWork(cfg)
	if err != nil || database == nil {
		return time.Time{}, "", err
	}
	defer database.Close()
	waiting, err := database.LocalWaitingByTag()
	if err != nil {
		return time.Time{}, "", err
	}
	var last time.Time
	for tag, w := range waiting {
		if !tagHeld(tag, coveredBy(setting)) {
			continue
		}
		if since.IsZero() || w.Since.Before(since) {
			since = w.Since
		}
		if w.ReasonAt.After(last) {
			last, lastReason = w.ReasonAt, localonly.Reason(w.Reason)
		}
	}
	if !since.IsZero() {
		st.WaitingSince = since.UTC().Format(time.RFC3339)
	}
	if st.HeldImages, err = database.CountHeldMedia(media.HiddenKinds(coveredBy(setting))); err != nil {
		return since, lastReason, err
	}
	st.SkippedWeek, err = database.CountLocalSkipped(aiLocalNow().AddDate(0, 0, -7))
	return since, lastReason, err
}

func coveredBy(setting config.LocalOnlyConfig) func(digest.RawSource) bool {
	return func(s digest.RawSource) bool { return setting.Covers(string(s)) }
}

// tagHeld reports whether a covered source keeps the tag's work on this Mac.
func tagHeld(tag string, covered func(digest.RawSource) bool) bool {
	return slices.ContainsFunc(digest.RawSourcesFor(digest.WithSource(context.Background(), tag)), covered)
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
	// A cancel, not a deadline: a local call outlives its caller's deadline.
	errTooLong := errors.New("The test took too long and was stopped") //nolint:staticcheck // ST1005: shown on the settings screen
	limited, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	timer := time.AfterFunc(aiLocalTestLimit, func() { stop(errTooLong) })
	defer timer.Stop()
	run, shutdown := notifyShutdownContext(limited, stderrLogf)
	defer shutdown()
	tokens, err := localonly.Test(aiconsent.WithOwnerStarted(run), cfg, ai, aiLocalDeps)
	if err != nil && errors.Is(context.Cause(limited), errTooLong) {
		err = errTooLong
	}
	if err != nil {
		return aiLocalTestJSON{Text: err.Error(), ContextTokens: tokens}
	}
	forgetFailedLoad(cfg)
	return aiLocalTestJSON{OK: true, Text: "Ready", ContextTokens: tokens}
}
