package cmd

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/localonly"
	"watchtower/internal/tools"
)

// correctTheFile is the only way out of damage outside ai.local_only.
const correctTheFile = "Open config.yaml and correct it"

// localOnlyFile is what config.yaml says about On This Mac Only, also when it
// says it in a way config.Load refuses.
type localOnlyFile struct {
	raw []byte
	// cfg is the config with what can be read of ai.local_only; nil when the
	// damage is elsewhere in the file.
	cfg *config.Config
	// kept are the settings a change starts from.
	kept config.LocalOnlyConfig
	// said: the file says whether the switch is on.
	said bool
	// refused: config.Load does not take the file.
	refused bool
	// unclear: the file is damaged and does not say whether the switch is on.
	// Only a call that says it may change such settings.
	unclear bool
	// lost: a part of the settings is gone. The file does not say whether the
	// switch is on, yet the marker beside it says that it was; or it says on and
	// has no list of sources. Every process holds everything.
	lost bool
}

func readLocalOnlyFile(path string) (localOnlyFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return localOnlyFile{}, fmt.Errorf("reading config: %w", err)
	}
	f := localOnlyFile{raw: raw}
	kept, said, clean := config.SalvageLocalOnly(raw)
	f.kept, f.said = kept, said
	if cfg, err := config.LoadBytes(raw); err == nil {
		f.cfg, f.kept = cfg, cfg.AI.LocalOnly
	} else {
		f.refused, f.unclear = true, !clean
		off := kept
		off.Enabled = false // on without a model is refused too
		if repaired, err := config.RewriteLocalOnly(raw, off, true, nil); err == nil {
			if cfg, err := config.LoadBytes(repaired); err == nil {
				f.cfg = cfg
			}
		}
	}
	if !said && config.LocalOnlyMarked(path) {
		f.lost, f.unclear = true, true
	}
	if _, listed := config.LocalOnlySpelled(raw); kept.Enabled && !listed {
		f.lost = true
	}
	if f.lost && len(f.kept.Sources) == 0 {
		f.kept.Sources = everythingHeld().Sources
	}
	if f.refused || f.lost {
		f.kept.WhenUnavailable = "" // it sent nothing, and a repair must not start that
	}
	return f, nil
}

// everythingHeld is what a guard keeps here while it cannot read the settings.
func everythingHeld() config.LocalOnlyConfig {
	return config.LocalOnlyConfig{Enabled: true, Sources: tools.AllLocalSources()}
}

// heldBefore is what may be kept here before a change that says enabled (nil:
// it does not say). A file that says neither on nor off may be read by a
// daemon that remembers the switch being on.
func (f localOnlyFile) heldBefore(enabled *bool) config.LocalOnlyConfig {
	switch {
	case f.refused || f.lost:
		return everythingHeld()
	case !f.said && enabled != nil && !*enabled:
		return everythingHeld()
	}
	return f.kept
}

// unreadText is the status line of settings that cannot be read, with what
// the owner can do on the settings screen. Turning the switch off is never the
// first advice: it lets the waiting work go to the cloud. allowed: the
// organization allows local AI; otherwise off is all that can be changed.
// noModels: why there is no model to choose, "" when there is one.
func (f localOnlyFile) unreadText(allowed bool, noModels string) string {
	hint := "Change any setting below the switch to repair them." // each goes with --enabled=true
	switch {
	case f.cfg == nil:
		hint = correctTheFile + "."
	case !allowed:
		hint = localonly.Policy.Text() + "."
	case f.kept.Model == "":
		hint = "Choose a model to repair them, or turn the switch off."
		if noModels != "" {
			hint += " " + noModels + "."
		}
	}
	return localonly.SettingsUnread.Text() + ". " + hint + " All sources stay on this Mac."
}

// refusal is the answer to a call that does not say on or off.
func (f localOnlyFile) refusal() string {
	hint := "Add --enabled=true to repair them, or --enabled=false to turn the switch off"
	if f.cfg == nil {
		hint = correctTheFile
	}
	return localonly.SettingsUnread.Text() + ". " + hint
}

// localWorkBusy is how long a look at the waiting work waits for another
// process's database lock.
const localWorkBusy = 2 * time.Second

// openLocalWork opens the workspace's database to count the waiting work; nil
// when the workspace has none yet. It never migrates: the daemon may be at
// work, and a database too old for the question only fails it.
func openLocalWork(cfg *config.Config) (*db.DB, error) {
	return openLocalDB(cfg, db.OpenExisting)
}

// openLocalDB is openLocalWork with the opener given.
func openLocalDB(cfg *config.Config, open func(path string, busy time.Duration) (*db.DB, error)) (*db.DB, error) {
	if cfg == nil {
		return nil, errors.New("the workspace is not known: config.yaml can't be read")
	}
	if flagWorkspace != "" {
		cfg.ActiveWorkspace = flagWorkspace
	}
	if err := cfg.ValidateWorkspace(); errors.Is(err, config.ErrNoWorkspace) {
		return nil, nil // looked up: no workspace holds a database
	} else if err != nil {
		return nil, err
	}
	if _, err := os.Stat(cfg.DBPath()); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	database, err := open(cfg.DBPath(), localWorkBusy)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	return database, nil
}

// forgetFailedLoad drops what the waiting work says about a model that did not
// load: another model or server is set now, or this one has just answered. The
// line is all that hangs on it, so a failure is only logged.
func forgetFailedLoad(cfg *config.Config) {
	database, err := openLocalDB(cfg, db.OpenExistingRW)
	if err == nil && database != nil {
		defer database.Close()
		err = database.ForgetLocalReason(string(localonly.ModelNotLoaded), time.Now())
	}
	if err != nil {
		stderrLogf("clearing the model's failed load: %v", err)
	}
}
