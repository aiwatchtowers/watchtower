package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
	"watchtower/internal/media"
	"watchtower/internal/netsec"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// aiLocalSetCmd is the only writer of ai.local_only (`config set` refuses it),
// and the Desktop's way to change ai.ollama_url.
var aiLocalSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Change what stays on this Mac",
	Long: "Changes only what its flags name, at once. When turning this off or removing a source lets waiting work " +
		"go to Claude or Codex, nothing is written until --confirm-waiting names how much of it may go. " +
		"--when-unavailable cloud is saved without that question, and covers work that already waits.",
	Args: cobra.NoArgs,
	RunE: runAILocalSet,
}

var aiLocalSetFlags struct {
	enabled, onBattery bool
	add, remove        []string
	model, server      string
	whenUnavailable    string
	confirm            int
}

func init() {
	f := aiLocalSetCmd.Flags()
	f.BoolVar(&aiLocalSetFlags.enabled, "enabled", false, "turn the main switch on or off (--enabled=false)")
	f.StringSliceVar(&aiLocalSetFlags.add, "add-source", nil, "keep this source on this Mac: slack, email or meetings; repeatable")
	f.StringSliceVar(&aiLocalSetFlags.remove, "remove-source", nil, "stop keeping this source on this Mac; repeatable")
	f.StringVar(&aiLocalSetFlags.model, "model", "", "the local model")
	f.StringVar(&aiLocalSetFlags.server, "server", "", "the model server's address, shared with the Ollama provider (\"\" = the default)")
	f.BoolVar(&aiLocalSetFlags.onBattery, "on-battery", false, "let the local model run on battery power")
	f.StringVar(&aiLocalSetFlags.whenUnavailable, "when-unavailable", "", "what happens to ticked data while the local model is unavailable: wait, or cloud to send it to Claude or Codex after 30 minutes")
	f.IntVar(&aiLocalSetFlags.confirm, "confirm-waiting", 0, "let up to this many kinds of waiting work and held images go to Claude or Codex; the refused call names the number")
}

// localOnlyChange is what one `ai local set` changes; nil and empty fields are
// left as they are.
type localOnlyChange struct {
	enabled, onBattery *bool
	add, remove        []string
	model, server      *string
	whenUnavailable    *string
}

func (ch localOnlyChange) isEmpty() bool {
	return ch.enabled == nil && ch.onBattery == nil && len(ch.add)+len(ch.remove) == 0 && ch.model == nil && ch.server == nil &&
		ch.whenUnavailable == nil
}

// isTheMacs reports whether the change names a setting that the always-on host
// takes from the Mac (config.LocalOnlyCopy): the host's next tick would undo
// it. The choice to send is the Mac's too: that host always waits.
func (ch localOnlyChange) isTheMacs() bool {
	return ch.enabled != nil || len(ch.add)+len(ch.remove) > 0 || ch.model != nil || ch.whenUnavailable != nil
}

// allowsSending reports whether the change lets ticked data go to Claude or
// Codex while the local model is missing.
func (ch localOnlyChange) allowsSending() bool {
	return ch.whenUnavailable != nil && *ch.whenUnavailable == config.LocalOnlyCloud
}

var errChangeOnTheMac = errors.New("This computer is your always-on host. Change this setting on your Mac.") //nolint:staticcheck // ST1005: the owner's words

// onlyTurnsOff reports whether the change takes protection away and does
// nothing else: all that a policy forbidding local AI leaves to the owner. A
// change that allows sending gets its own refusal (sendingRefused).
func (ch localOnlyChange) onlyTurnsOff() bool {
	return (ch.enabled == nil || !*ch.enabled) && (ch.onBattery == nil || !*ch.onBattery) &&
		len(ch.add) == 0 && ch.model == nil && ch.server == nil
}

func (ch localOnlyChange) apply(c config.LocalOnlyConfig) config.LocalOnlyConfig {
	if ch.enabled != nil {
		c.Enabled = *ch.enabled
	}
	if ch.onBattery != nil {
		c.OnBattery = *ch.onBattery
	}
	if ch.model != nil {
		c.Model = *ch.model
	}
	if ch.whenUnavailable != nil {
		c.WhenUnavailable = *ch.whenUnavailable
	}
	before := c.Sources
	c.Sources = nil
	for _, id := range tools.AllLocalSources() {
		if (slices.Contains(before, id) || slices.Contains(ch.add, id)) && !slices.Contains(ch.remove, id) {
			c.Sources = append(c.Sources, id)
		}
	}
	return c
}

// changeFromFlags reads and checks the flags.
func changeFromFlags(cmd *cobra.Command) (localOnlyChange, error) {
	var ch localOnlyChange
	set, f := cmd.Flags().Changed, aiLocalSetFlags
	if set("enabled") {
		ch.enabled = &f.enabled
	}
	if set("on-battery") {
		ch.onBattery = &f.onBattery
	}
	ch.add, ch.remove = f.add, f.remove
	for _, id := range slices.Concat(ch.add, ch.remove) {
		if !slices.Contains(tools.AllLocalSources(), id) {
			return ch, fmt.Errorf("unknown source %q: use slack, email or meetings; nothing was written", id)
		}
	}
	if set("model") {
		model := strings.TrimSpace(f.model)
		ch.model = &model
	}
	if set("server") {
		server := strings.TrimSpace(f.server)
		if err := localserver.Registered().CheckAddress(server); err != nil {
			return ch, err
		}
		ch.server = &server
	}
	if set("when-unavailable") {
		if f.whenUnavailable != config.LocalOnlyWait && f.whenUnavailable != config.LocalOnlyCloud {
			return ch, fmt.Errorf("unknown choice %q: use wait or cloud; nothing was written", f.whenUnavailable)
		}
		ch.whenUnavailable = &f.whenUnavailable
	}
	if ch.isEmpty() {
		return ch, errors.New("nothing to change: name at least one setting")
	}
	return ch, nil
}

// aiLocalSetJSON is `ai local set --json`. NeedsConfirmation: nothing was
// written, because work would go to Claude or Codex; the same call with
// --confirm-waiting <Waiting> lets it. Waiting counts kinds of work and held
// images, so it is no size of the backlog.
type aiLocalSetJSON struct {
	Saved             bool `json:"saved"`
	NeedsConfirmation bool `json:"needs_confirmation"`
	Waiting           int  `json:"waiting"`
	// note is what the terminal says below "Saved."; "" says nothing.
	note string
}

func runAILocalSet(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("change what stays on this Mac"); err != nil {
		return err
	}
	ch, err := changeFromFlags(cmd)
	if err != nil {
		return err
	}
	if ch.isTheMacs() && aohOnAlwaysOnHost() {
		return errChangeOnTheMac
	}
	got, err := setLocalOnly(cmd.Context(), ch, aiLocalSetFlags.confirm)
	if err != nil {
		return err
	}
	if aiLocalFlagJSON {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(got)
	}
	if got.NeedsConfirmation {
		return fmt.Errorf("Waiting work will go to Claude or Codex. Nothing was written; run again with --confirm-waiting %d to allow it", got.Waiting) //nolint:staticcheck // ST1005: the settings screen's words
	}
	text := "Saved."
	if got.note != "" {
		text += "\n" + got.note
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), text)
	return err
}

// sendingRefused refuses a choice to send that cannot come true
// (localonly.SendingForbidden).
func sendingRefused(ai config.AIConfig) error {
	if localonly.SendingForbidden(ai) {
		return errors.New("Managed by your organization") //nolint:staticcheck // ST1005: the settings screen's words
	}
	return nil
}

// sendingNote says what a saved choice to send means: the text of the settings
// screen's orange line, or that one of the main providers gets no ticked data.
func sendingNote(sources []string, mainProviders ...string) string {
	for _, id := range mainProviders {
		if !providers.TakesTicked(id) {
			return "Sending needs Claude or Codex as your AI provider."
		}
	}
	var names []string
	for _, id := range sources {
		names = append(names, localSourceName(id))
	}
	if len(names) == 0 {
		return ""
	}
	list, last := strings.Join(names[:len(names)-1], ", "), names[len(names)-1]
	if list != "" {
		list += " and "
	}
	return fmt.Sprintf("Ticked data can leave this Mac: raw text from %s%s goes to Claude or Codex when the local model has been missing for 30 minutes.", list, last)
}

// localSourceName is the settings screen's name of a source.
func localSourceName(id string) string {
	if id == "" {
		return ""
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// errWaitingWork stops a write that would send waiting work to the cloud.
var errWaitingWork = errors.New("waiting work would go to the cloud")

// setLocalOnly applies ch to the file it reads, or writes nothing. The waiting
// work is counted under the config's write lock, right before the write.
func setLocalOnly(ctx context.Context, ch localOnlyChange, confirmed int) (aiLocalSetJSON, error) {
	if providers.Allowed(string(localserver.Registered().ID())) != nil && !ch.onlyTurnsOff() {
		return aiLocalSetJSON{}, errors.New(localonly.Policy.Text())
	}
	path := localOnlyPath()
	file, err := readLocalOnlyFile(path)
	if err != nil {
		stderrLogf("%v", err)
		return aiLocalSetJSON{}, errLocalNotSaved
	}
	if file.unclear && ch.enabled == nil {
		if aohOnAlwaysOnHost() { // it cannot take the --enabled the refusal asks for
			return aiLocalSetJSON{}, errChangeOnTheMac
		}
		return aiLocalSetJSON{}, errors.New(file.refusal())
	}
	// A call that does not say on or off writes neither into a file without
	// it, so nothing is let go either.
	say, held := file.said || ch.enabled != nil, config.LocalOnlyConfig{}
	if say {
		held = file.heldBefore(ch.enabled)
	}
	kept := file.kept
	after := ch.apply(kept)
	next, err := config.RewriteLocalOnly(file.raw, after, say, ch.server)
	if err != nil {
		return aiLocalSetJSON{}, err
	}
	cfg, loadErr := config.LoadBytes(next)
	if after.Enabled {
		if after.Model == "" {
			return aiLocalSetJSON{}, errors.New(chooseLocalModel) //nolint:staticcheck // ST1005: shown on the settings screen
		}
		if loadErr != nil {
			return aiLocalSetJSON{}, fmt.Errorf("loading config: %w", loadErr)
		}
		if !kept.Enabled || ch.model != nil || ch.server != nil {
			if err := checkOnThisMac(ctx, cfg.AI, ch.server); err != nil {
				return aiLocalSetJSON{}, err
			}
		}
	}
	result := aiLocalSetJSON{}
	if ch.allowsSending() {
		if loadErr != nil { // nothing says to which provider
			return aiLocalSetJSON{}, fmt.Errorf("loading config: %w", loadErr)
		}
		inFile, err := config.AIRoutingInFile(next)
		if err != nil {
			return aiLocalSetJSON{}, fmt.Errorf("loading config: %w", err)
		}
		// Both: the environment may name another provider than the file.
		if err := cmp.Or(sendingRefused(inFile), sendingRefused(cfg.AI)); err != nil {
			return aiLocalSetJSON{}, err
		}
		result.note = sendingNote(after.Sources, inFile.ConfiguredProviderID(), cfg.AI.ConfiguredProviderID())
	}

	// Before the save: with an old count left, a choice to send would hold at
	// once. A save that then fails only makes the count longer.
	if err := restartOutage(ctx, cfg); err != nil {
		stderrLogf("ending the count of the local model's outage: %v", err)
		if ch.allowsSending() {
			return aiLocalSetJSON{}, errLocalNotSaved
		}
	}

	count, done := workLetGo(cfg, held, after)
	defer done()
	err = config.SaveLocalOnly(path, file.raw, next, func() error {
		if result.Waiting = count(); result.Waiting > confirmed {
			return errWaitingWork
		}
		return nil
	})
	if errors.Is(err, errWaitingWork) {
		result.NeedsConfirmation = true
		return result, nil
	}
	if errors.Is(err, config.ErrConfigChanged) {
		return aiLocalSetJSON{}, err
	}
	if err != nil {
		stderrLogf("%v", err)
		notWritable := errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
		turnsOn := after.Enabled && !kept.Enabled && !file.refused && !file.lost // a damaged setting shows as on
		switch {
		case notWritable && turnsOn:
			return aiLocalSetJSON{}, errors.New("Couldn't turn this on: Watchtower can't write to its settings folder.") //nolint:staticcheck // ST1005: shown on the settings screen
		case notWritable:
			return aiLocalSetJSON{}, errors.New("Couldn't save this: Watchtower can't write to its settings folder.") //nolint:staticcheck // ST1005: shown on the settings screen
		}
		return aiLocalSetJSON{}, errLocalNotSaved
	}
	if after.Model != kept.Model || ch.server != nil {
		forgetFailedLoad(cfg)
	}
	return aiLocalSetJSON{Saved: true, note: result.note}, nil
}

// restartOutage makes the daemon count anew how long the local model has been
// missing. The daemon looks once a minute, so it would miss a choice that is
// taken back and made again in between. A database without the table, older than
// this program, has no count.
func restartOutage(ctx context.Context, cfg *config.Config) error {
	database, err := openLocalDB(cfg, db.OpenExistingRW)
	if err != nil || database == nil {
		return err
	}
	ok, err := database.HasTable("ai_local_outage")
	if ok {
		err = database.ClearLocalOutage(ctx)
	}
	return errors.Join(err, database.Close())
}

// errLocalNotSaved is a failed save whose cause is only in stderr.
var errLocalNotSaved = errors.New("Couldn't save this setting.") //nolint:staticcheck // ST1005: shown on the settings screen

// checkOnThisMac refuses a server or a model that is known to be elsewhere.
// One that cannot be asked now is saved: the guard checks again before each
// call. server is the address being saved, nil when it stays.
func checkOnThisMac(ctx context.Context, ai config.AIConfig, server *string) error {
	local := localserver.Registered()
	current := local.ServerAddress(ai)
	// Both: the environment may name another address than the file.
	for _, address := range []*string{&current, server} {
		if address == nil || *address == "" {
			continue
		}
		if u, err := url.Parse(*address); err != nil || !netsec.IsLoopbackHost(u.Hostname()) {
			return fmt.Errorf("The server %s isn't on this Mac, so it can't be used while data must stay here", *address) //nolint:staticcheck // ST1005: shown on the settings screen
		}
	}
	model := ai.LocalOnly.Model
	check := local.CheckOnThisMac
	if aiLocalDeps.CheckOnThisMac != nil {
		check = aiLocalDeps.CheckOnThisMac
	}
	ctx, cancel := context.WithTimeout(ctx, aiLocalLookLimit)
	defer cancel()
	st, err := check(ctx, current, model)
	if local.HasCloudName(model) || (err == nil && st.Installed && !st.OnThisMac) {
		return fmt.Errorf("The model %s isn't on this Mac: it runs in the cloud", model) //nolint:staticcheck // ST1005: shown on the settings screen
	}
	return nil
}

// workLetGo returns a function that counts the kinds of waiting work and the
// held images that go to the cloud once before becomes after, and one that
// ends its use. A kind counts once, whatever its backlog. Work another ticked
// source still keeps here is not counted. When it cannot be counted, the
// answer is 1, so the owner is asked.
func workLetGo(cfg *config.Config, before, after config.LocalOnlyConfig) (count func() int, done func()) {
	wasHeld, isHeld := coveredBy(before), coveredBy(after)
	if !slices.ContainsFunc(tools.AllLocalSources(), func(id string) bool {
		return before.Covers(id) && !after.Covers(id)
	}) {
		return func() int { return 0 }, func() {}
	}
	database, err := openLocalWork(cfg)
	if err != nil {
		stderrLogf("counting the work that waits: %v", err)
		return func() int { return 1 }, func() {}
	}
	if database == nil {
		return func() int { return 0 }, func() {}
	}
	return func() int {
		n, err := countLetGo(database, wasHeld, isHeld)
		if err != nil {
			stderrLogf("counting the work that waits: %v", err)
			return max(n, 1)
		}
		return n
	}, func() { _ = database.Close() }
}

func countLetGo(database *db.DB, wasHeld, isHeld func(digest.RawSource) bool) (int, error) {
	waiting, err := database.LocalWaitingByTag()
	if err != nil {
		return 0, err
	}
	n := 0
	for tag, w := range waiting {
		if tagHeld(tag, wasHeld) && !tagHeld(tag, isHeld) {
			n += w.Rows
		}
	}
	hidden := media.HiddenKinds(isHeld)
	images, err := database.CountHeldMedia(slices.DeleteFunc(media.HiddenKinds(wasHeld), func(kind string) bool {
		return slices.Contains(hidden, kind)
	}))
	return n + images, err
}
