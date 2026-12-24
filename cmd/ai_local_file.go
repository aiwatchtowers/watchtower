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
)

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
	// lost: the file does not say it, yet work waits for the local model. The
	// switch was on, and a daemon that saw it on still holds everything.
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
	if !said && localWorkWaits(f.cfg) {
		f.lost, f.unclear = true, true
		if len(f.kept.Sources) == 0 {
			f.kept.Sources = everythingHeld().Sources
		}
	}
	return f, nil
}

// everythingHeld is what a guard keeps here while it cannot read the settings.
func everythingHeld() config.LocalOnlyConfig {
	held := config.LocalOnlyConfig{Enabled: true}
	for _, s := range localOnlySources {
		held.Sources = append(held.Sources, s.id)
	}
	return held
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
func (f localOnlyFile) unreadText(allowed bool) string {
	hint := "Change any setting here to repair them." // each goes with --enabled=true
	switch {
	case f.cfg == nil:
		hint = "Open config.yaml and correct it."
	case !allowed:
		hint = localonly.Policy.Text() + "."
	case f.kept.Model == "":
		hint = "Choose a model to repair them, or turn the switch off."
	}
	return localonly.SettingsUnread.Text() + ". " + hint
}

// refusal is the answer to a call that does not say on or off.
func (f localOnlyFile) refusal() string {
	hint := "Add --enabled=true to repair them, or --enabled=false to turn the switch off"
	if f.cfg == nil {
		hint = "Open config.yaml and correct it"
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
	database, err := db.OpenExisting(cfg.DBPath(), localWorkBusy)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	return database, nil
}

// localWorkWaits reports whether work is known to wait for the local model.
func localWorkWaits(cfg *config.Config) bool {
	database, err := openLocalWork(cfg)
	if err != nil || database == nil {
		return false
	}
	defer database.Close()
	_, waits, err := database.LocalWaitingSince()
	return err == nil && waits
}
