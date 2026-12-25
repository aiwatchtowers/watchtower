package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// The states of a LocalOnlyCopy.
const (
	LocalOnlyOn  = "on"
	LocalOnlyOff = "off"
	// LocalOnlyUnread: the setting is damaged or lost where it was read, so
	// nothing says what may leave the owner's hosts.
	LocalOnlyUnread = "unread"
)

// LocalOnlyCopy is On This Mac Only as the primary gives it to the always-on
// host. on_battery is not in it: that is about the power of the machine it
// stands on, so each host keeps its own. Nor is when_unavailable: the always-on
// host always waits.
type LocalOnlyCopy struct {
	State   string   `json:"state"`
	Sources []string `json:"sources,omitempty"`
	Model   string   `json:"model,omitempty"`
}

const (
	localOnlyEnabledPath = "ai.local_only.enabled"
	localOnlySourcesPath = "ai.local_only.sources"
	localOnlyModelPath   = "ai.local_only.model"
)

// ReadLocalOnlyCopy reads the setting of the config file; nil when the switch
// was never used here.
func ReadLocalOnlyCopy(configPath string) *LocalOnlyCopy {
	ai, said, err := ReadLocalOnly(configPath, LocalOnlyMarked(configPath))
	switch {
	case err != nil:
		return &LocalOnlyCopy{State: LocalOnlyUnread}
	case !said:
		return nil
	}
	c := &LocalOnlyCopy{State: LocalOnlyOff, Sources: ai.LocalOnly.Sources, Model: ai.LocalOnly.Model}
	if ai.LocalOnly.Enabled {
		c.State = LocalOnlyOn
	}
	return c
}

// localOnlyNotWritten holds the config files that could not take an "on" or an
// "unread" and may still say off. ReadLocalOnly refuses them in this process,
// the one that does the host's work, until a write succeeds or
// ReleaseLocalOnly.
var localOnlyNotWritten sync.Map

// ReleaseLocalOnly forgets a failed WriteLocalOnlyCopy: there is no copy of a
// primary any more, and the file decides again.
func ReleaseLocalOnly(configPath string) { localOnlyNotWritten.Delete(writeLockKey(configPath)) }

var errLocalOnlyNotWritten = errors.New("the primary host's setting could not be written to the config file")

// WriteLocalOnlyCopy makes the config file and its marker say what c says; nil
// changes nothing, since silence never lowers the protection. An unread copy
// keeps an "on" and takes an "off" away: with the marker and without "enabled"
// everything is held (ReadLocalOnly). It writes only on a difference, so a
// caller may repeat it at any time.
func WriteLocalOnlyCopy(configPath string, c *LocalOnlyCopy) (changed bool, err error) {
	if c == nil {
		return false, nil
	}
	want, key := c.writable(), writeLockKey(configPath)
	if !want.inStep(configPath) {
		err = WithWriteLock(configPath, func(lk *WriteLock) error {
			changed, err = want.write(lk, configPath)
			return err
		})
	}
	if err == nil {
		localOnlyNotWritten.Delete(key)
		return changed, nil
	}
	if want.State != LocalOnlyOff {
		localOnlyNotWritten.Store(key, true)
		// For a file that says neither, also in the processes that start later.
		// Without the write lock, which may be what failed: beside an "off" the
		// marker holds nothing.
		err = errors.Join(err, createLocalOnlyMarker(localOnlyMarker(configPath)))
	}
	return false, fmt.Errorf("writing the On This Mac Only setting: %w", err)
}

// writable is c, or unread for what a newer primary says and LoadBytes here
// would refuse: a daemon does not start with such a file.
func (c LocalOnlyCopy) writable() LocalOnlyCopy {
	unknown := func(id string) bool { return !slices.Contains(localOnlySourceIDs, id) }
	switch {
	case c.State == LocalOnlyOff:
		c.Sources = slices.DeleteFunc(slices.Clone(c.Sources), unknown)
		return c
	case c.State == LocalOnlyOn && c.Model != "" && !slices.ContainsFunc(c.Sources, unknown):
		return c
	}
	return LocalOnlyCopy{State: LocalOnlyUnread}
}

// inStep reports whether the file and the marker already say c.
func (c LocalOnlyCopy) inStep(configPath string) bool {
	marked := LocalOnlyMarked(configPath)
	ai, said, err := readLocalOnly(configPath, marked)
	if c.State == LocalOnlyUnread {
		return marked && (err != nil || ai.LocalOnly.Enabled)
	}
	on := c.State == LocalOnlyOn
	return err == nil && said && marked == on && ai.LocalOnly.Enabled == on &&
		ai.LocalOnly.Model == c.Model && slices.Equal(ai.LocalOnly.Sources, c.Sources)
}

func (c LocalOnlyCopy) write(lk *WriteLock, configPath string) (changed bool, err error) {
	if c.State == LocalOnlyUnread {
		return holdLocalOnly(lk, configPath)
	}
	values := map[string]*yaml.Node{}
	for path, value := range map[string]any{
		localOnlyEnabledPath: c.State == LocalOnlyOn,
		localOnlySourcesPath: append([]string{}, c.Sources...),
		localOnlyModelPath:   c.Model,
	} {
		values[path] = &yaml.Node{}
		if err := values[path].Encode(value); err != nil {
			return false, fmt.Errorf("encoding %s: %w", path, err)
		}
	}
	paths := []string{localOnlyEnabledPath, localOnlySourcesPath, localOnlyModelPath}
	if changed, err = writeKeysLocked(lk, configPath, paths, values); err != nil || changed {
		return changed, err
	}
	// The file said so already; the marker may not.
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return false, err
	}
	return false, withLocalOnlyMarker(configPath, raw, func() error { return nil })
}

// holdLocalOnly leaves the marker and no "off". The marker comes first: a file
// that says nothing and has none reads as the switch never used.
func holdLocalOnly(lk *WriteLock, configPath string) (changed bool, err error) {
	if !LocalOnlyMarked(configPath) {
		if err := createLocalOnlyMarker(localOnlyMarker(configPath)); err != nil {
			return false, err
		}
		changed = true
	}
	raw, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return changed, err
	}
	if s, said, _ := SalvageLocalOnly(raw); !said || s.Enabled {
		return changed, nil
	}
	dropped, err := writeKeysLocked(lk, configPath, []string{localOnlyEnabledPath}, nil)
	return changed || dropped, err
}
