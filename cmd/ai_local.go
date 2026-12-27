package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/localsetup"
	"watchtower/internal/media"
	"watchtower/internal/netsec"
	"watchtower/internal/providers"
)

// The `ai local` verbs work while config.yaml's ai.local_only is damaged, which
// the schema-upgrade pre-run would refuse. They only read the database.
var aiLocalCmd = &cobra.Command{
	Use:               "local",
	Short:             "Process selected data on this Mac only",
	Long:              "Raw text of the sources chosen here goes only to a model on this Mac. While that model cannot run, the work waits, unless you allowed sending it to Claude or Codex.",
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

var (
	aiLocalFlagJSON bool
	// aiLocalTestModel is `test --model`, "" for the saved model.
	aiLocalTestModel string
)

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
	for _, c := range []*cobra.Command{aiLocalStatusCmd, aiLocalTestCmd, aiLocalSetCmd, aiLocalModelsCmd, aiLocalPullCmd, aiLocalSentCmd} {
		aiLocalCmd.AddCommand(c)
		c.Flags().BoolVar(&aiLocalFlagJSON, "json", false, "output JSON")
	}
	aiLocalTestCmd.Flags().StringVar(&aiLocalTestModel, "model", "", "test this model instead of the saved one; nothing is saved")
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
	// Download is the model download that runs, stopped or failed; null otherwise.
	Download *aiLocalDownload `json:"download"`
	// ModelNames are the tested models' names by tag, installed or not.
	ModelNames map[string]string `json:"model_names"`

	// WhenUnavailable is the saved choice, wait or cloud, also while it cannot
	// come true. CloudAllowed: the organization lets ticked data go to the main
	// provider. CloudCapable: the main provider takes it.
	WhenUnavailable string `json:"when_unavailable"`
	CloudAllowed    bool   `json:"cloud_allowed"`
	CloudCapable    bool   `json:"cloud_capable"`
	// HostWaits: this is an always-on host, or may be one, so ticked data is
	// never sent from here, whatever is saved.
	HostWaits bool `json:"host_waits"`
	// CloudFrom is when work may go to Claude or Codex, or began to: RFC 3339,
	// "" while it waits. Sending: a call was sent in this outage.
	CloudFrom string `json:"cloud_from"`
	Sending   bool   `json:"sending"`
	// SentWeek is the calls sent in the last 7 days, null when unreadable.
	SentWeek *int `json:"sent_week"`
}

// downloadStopped is a localsetup.PullRunning that no process works on.
const downloadStopped = "stopped"

// aiLocalDownload is a localsetup.PullState as the settings screen shows it.
type aiLocalDownload struct {
	ID        string `json:"id"`
	Model     string `json:"model"` // the tag
	Name      string `json:"name"`  // the tag too when the list has no such model
	State     string `json:"state"` // running, stopped or failed
	Done      int64  `json:"done"`  // bytes
	Total     int64  `json:"total"`
	Error     string `json:"error"`
	ErrorKind string `json:"error_kind"`
}

// readDownload is nil when there is nothing to show: no download, one that is
// done or cancelled, or a damaged file.
func readDownload(dir string) *aiLocalDownload {
	pull, live, ok := localsetup.ReadPull(dir)
	if !ok || pull.State == localsetup.PullDone || pull.State == localsetup.PullCancelled {
		return nil
	}
	d := &aiLocalDownload{
		ID: pull.ID, Model: pull.Model, Name: pull.Model, State: pull.State,
		Done: pull.Done, Total: pull.Total, Error: pull.Error, ErrorKind: pull.ErrorKind,
	}
	if d.Total > 0 {
		d.Done = min(d.Done, d.Total)
	}
	if m, ok := localsetup.Find(pull.Model); ok {
		d.Name = m.Name
	}
	if pull.State == localsetup.PullRunning && !live {
		d.State = downloadStopped
	}
	return d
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
	st := aiLocalStatusJSON{
		Models: []string{}, Allowed: providers.Allowed(string(server.ID())) == nil,
		Download: readDownload(filepath.Dir(localOnlyPath())), ModelNames: map[string]string{},
	}
	for _, m := range localsetup.Models() {
		st.ModelNames[m.Tag] = m.Name
	}
	guarded, refused := localOnlySettings() // the guard's own reading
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
	st.readChoice(file, ai)
	work, err := st.readWork(file.cfg, setting)
	if err != nil {
		st.WorkError = err.Error()
	}
	since := work.since
	var seen localLook
	if st.Allowed && address != "" {
		seen = lookAtServer(ctx, ai)
		st.Models = append(st.Models, seen.models...)
	}
	st.spellModels()

	if unread {
		noModels := ""
		if len(st.Models) == 0 {
			noModels = noModelsText(address, seen)
		}
		st.State = string(localonly.SettingsUnread)
		st.Text = file.unreadText(st.Allowed, noModels)
		return st
	}
	var missing bool
	st.State, st.Text, missing = localStateOf(ctx, ai, st.Allowed, seen)
	sends := localonly.SendingAllowed(guarded) && !st.HostWaits
	if st.State == localReady && work.lastReason == localonly.ModelNotLoaded {
		// The look does not load the model, so only the work can know.
		st.State, st.Text = string(work.lastReason), work.lastReason.Text()
	}
	switch st.State {
	case localOff:
		switch {
		case file.cfg == nil: // so the model and the server are not known
			st.Text = localonly.SettingsUnread.Text() + ". " + correctTheFile + "."
			st.FileBroken = true
		case setting.Model != "":
		case len(st.Models) == 0:
			st.Text = "Set up a local model to turn this on"
		default:
			st.Text = "Choose a local model to turn this on"
		}
	case localManaged, localNoSource:
	case string(localonly.ServerSlow):
		// The guard waits longer for each answer than this look, so work may
		// still run. While sending is allowed the owner has to know that this
		// reason never leads to it.
		if sends {
			st.Text += workWaitsText(since)
		}
	case localReady:
		// Work of the running cycle may still be on its way.
		if !since.IsZero() && aiLocalNow().Sub(since) > daemonCycleLength(file.cfg) {
			st.WaitingText = "work has been waiting since " + sinceText(since, aiLocalNow())
		}
	default:
		switch {
		case sends && missing && work.outage.GoesOn(aiLocalNow(), localserver.Registered().ServerAddress(guarded), guarded.LocalOnly.Model):
			st.Text += st.goesToCloud(work, guarded)
		case sends && missing && work.unread:
			// The daemon may be sending with the database it holds open.
		case sends || !since.IsZero():
			st.Text += workWaitsText(since)
		}
	}
	return st
}

// spellModels writes each model the way our list has it, else the way the
// server does. To Ollama upper and lower case are the same; the app compares
// the names as text.
func (st *aiLocalStatusJSON) spellModels() {
	var known []string
	for _, m := range localsetup.Models() {
		known = append(known, m.Tag)
	}
	spell := func(name string) string {
		if i := slices.IndexFunc(known, func(k string) bool { return strings.EqualFold(k, name) }); i >= 0 {
			return known[i]
		}
		return name
	}
	for i, name := range st.Models {
		st.Models[i] = spell(name)
	}
	known = append(known, st.Models...)
	st.Model = spell(st.Model)
}

// readChoice fills in what the owner chose for a missing local model, and
// whether it can come true. Both the file and the environment have to allow
// it, as in localonly.SendingAllowed.
func (st *aiLocalStatusJSON) readChoice(file localOnlyFile, ai config.AIConfig) {
	st.HostWaits = localHostWaits()
	st.WhenUnavailable = config.LocalOnlyWait
	if ai.LocalOnly.SendsWhenUnavailable() {
		st.WhenUnavailable = config.LocalOnlyCloud
	}
	// An error leaves what could be read; the status names damage by itself.
	inFile, _ := config.AIRoutingInFile(file.raw)
	st.CloudAllowed = !localonly.SendingForbidden(ai) && !localonly.SendingForbidden(inFile)
	st.CloudCapable = providers.TakesTicked(ai.ConfiguredProviderID()) && providers.TakesTicked(inFile.ConfiguredProviderID())
}

// goesToCloud is the end of the status line in an outage that goes on: from
// when work goes to Claude or Codex, or, once the 30 minutes are over, since
// when it can. Whether any went is only in Sending: the line says the same
// before and after the first entry.
func (st *aiLocalStatusJSON) goesToCloud(work localWork, ai config.AIConfig) string {
	now, from := aiLocalNow(), work.outage.OpensAt()
	st.CloudFrom = from.UTC().Format(time.RFC3339)
	st.Sending = work.sent && work.outage.Open(now, localserver.Registered().ServerAddress(ai), ai.LocalOnly.Model)
	if now.Before(from) {
		return " · work goes to Claude or Codex from " + sinceText(from, now)
	}
	return " · since " + sinceText(from, now) + " work can go to Claude or Codex"
}

// workWaitsText is the end of the status line while work waits; since is zero
// when nothing does yet.
func workWaitsText(since time.Time) string {
	if since.IsZero() {
		return " · work waits"
	}
	return " · work has been waiting since " + sinceText(since, aiLocalNow())
}

// daemonCycleLength is how often the daemon goes through its work.
func daemonCycleLength(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Sync.PollInterval <= 0 {
		return config.DefaultPollInterval
	}
	return cfg.Sync.PollInterval
}

// localLook is what the server said within aiLocalLookLimit.
type localLook struct {
	models []string
	state  localserver.State
	err    error
}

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

// noModelsText says why there is no model to choose, for settings that only a
// chosen model repairs.
func noModelsText(server string, seen localLook) string {
	u, err := url.Parse(server)
	switch {
	case err == nil && !netsec.IsLoopbackHost(u.Hostname()):
		return localonly.NotThisMac.Text()
	case seen.err != nil:
		return localonly.ReasonOf(localserver.AnswerFrom(seen.state, seen.err)).Text()
	}
	return localonly.ModelMissing.Text()
}

// localDayAndTime is the Desktop's short form (TimeFormatting.shortDateTime).
const localDayAndTime = "Jan 2, 15:04"

// sinceText is the time in now's zone, with the day when it is another one.
func sinceText(since, now time.Time) string {
	since = since.In(now.Location())
	if since.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return since.Format("15:04")
	}
	return since.Format(localDayAndTime)
}

// localStateOf is the state and its text for settings that can be read.
// missing: the local model is, in the sense that may lead to sending
// (localonly.Waiting.Missing).
func localStateOf(ctx context.Context, ai config.AIConfig, allowed bool, seen localLook) (state, text string, missing bool) {
	switch {
	case !ai.LocalOnly.Enabled && !allowed:
		return localManaged, "Managed by your organization", false
	case !ai.LocalOnly.Enabled:
		return localOff, "", false
	case allowed && len(ai.LocalOnly.Sources) == 0:
		return localNoSource, "Choose at least one source: nothing is protected yet", false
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
		return localReady, "Ready", false
	case errors.As(err, &wait):
		return string(wait.Reason), wait.Reason.Text(), wait.Missing
	}
	return string(localonly.ServerDown), localonly.ServerDown.Text(), false // the look was cancelled
}

// localWork is what the database says about work for the local model.
type localWork struct {
	since      time.Time        // since when work waits; zero: nothing does
	lastReason localonly.Reason // why the last call that waited did not run; "": not known
	outage     localonly.Outage // zero: none, or unread
	sent       bool             // a call was sent because of outage
	unread     bool             // the outage or the list can't be read
}

// readWork fills in what waits, is held, was skipped or was sent. Work that no
// source of setting keeps here does not wait: its row is a leftover.
func (st *aiLocalStatusJSON) readWork(cfg *config.Config, setting config.LocalOnlyConfig) (work localWork, err error) {
	database, err := openLocalWork(cfg)
	if err != nil {
		work.unread = true
		return work, err
	}
	if database == nil {
		st.SentWeek = new(int)
		return work, nil
	}
	defer database.Close()
	// Not a WorkError: the waiting work can be read. The app leaves out the
	// line with the count, and Show with it; only stderr says why.
	if err := st.readSent(database, &work); err != nil {
		work.unread = true
		stderrLogf("%v", err)
	}
	waiting, err := database.LocalWaitingByTag()
	if err != nil {
		return work, err
	}
	var last time.Time
	for tag, w := range waiting {
		if !tagHeld(tag, coveredBy(setting)) {
			continue
		}
		if work.since.IsZero() || w.Since.Before(work.since) {
			work.since = w.Since
		}
		if w.ReasonAt.After(last) {
			last, work.lastReason = w.ReasonAt, localonly.Reason(w.Reason)
		}
	}
	if !work.since.IsZero() {
		st.WaitingSince = work.since.UTC().Format(time.RFC3339)
	}
	if st.HeldImages, err = database.CountHeldMedia(media.HiddenKinds(coveredBy(setting))); err != nil {
		return work, err
	}
	st.SkippedWeek, err = database.CountLocalSkipped(aiLocalNow().AddDate(0, 0, -7))
	return work, err
}

// readSent fills in how much was sent this week, and the outage with whether
// anything was sent in it. A missing table is no error: the app is newer than
// the daemon, which makes the tables, and without them nothing is sent.
func (st *aiLocalStatusJSON) readSent(database *db.DB, work *localWork) error {
	if ok, err := database.HasTable("ai_local_sent"); err != nil || !ok {
		return err
	}
	week, err := database.CountLocalSent(aiLocalNow().AddDate(0, 0, -7))
	if err != nil {
		return err
	}
	st.SentWeek = &week
	if ok, err := database.HasTable("ai_local_outage"); err != nil || !ok {
		return err
	}
	outage, ok, err := database.LocalOutage()
	if err != nil || !ok {
		return err
	}
	sent, err := database.SentInOutage(outage)
	if err != nil {
		return err
	}
	work.outage, work.sent = localonly.Outage(outage), sent
	return nil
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
	Reason        string `json:"reason"`         // localonly.FailureReason
}

func runAILocalTest(cmd *cobra.Command, _ []string) error {
	aiLocalTestModel = strings.TrimSpace(aiLocalTestModel)
	got := aiLocalTestJSON{Text: chooseLocalModel}
	if aiLocalTestModel != "" || !cmd.Flags().Changed("model") {
		got = aiLocalTest(cmd.Context())
	}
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
		return aiLocalTestJSON{Text: localonly.SettingsUnread.Text(), Reason: string(localonly.SettingsUnread)}
	}
	chosen := ai.LocalOnly.Model
	if aiLocalTestModel != "" {
		ai.LocalOnly.Model = aiLocalTestModel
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
	reason := localonly.FailureReason(err)
	if err != nil && errors.Is(context.Cause(limited), errTooLong) && reason != string(localonly.Busy) {
		return aiLocalTestJSON{Text: errTooLong.Error(), ContextTokens: tokens, Reason: string(localonly.TimedOut)}
	}
	if err != nil {
		return aiLocalTestJSON{Text: err.Error(), ContextTokens: tokens, Reason: reason}
	}
	if aiLocalTestModel == "" || localserver.Registered().SameModel(aiLocalTestModel, chosen) {
		forgetFailedLoad(cfg)
	}
	return aiLocalTestJSON{OK: true, Text: "Ready", ContextTokens: tokens}
}
