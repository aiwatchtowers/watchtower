package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// localGuard puts the guard of On This Mac Only before cloud. With the main
// switch off the guard passes every call through.
func localGuard(cfg *config.Config, cloud digest.Generator) digest.Generator {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	return localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings: localOnlySettings,
		Schema:   func(tag string) *jsonschema.Schema { return localCallSchemas()[tag] },
	})
}

// localCallSchemas is localReplySchemas without the reaction command: its
// fixed schema takes any tool's arguments, so the call brings the schema of
// the tool it offers (digest.WithReplySchema), and is refused without one.
var localCallSchemas = sync.OnceValue(func() map[string]*jsonschema.Schema {
	schemas := localReplySchemas()
	delete(schemas, prompts.ReactionCommand)
	return schemas
})

// localOnlySeenOn holds the paths of the config files this process has read
// with the switch on. From then on a file that does not say otherwise is an
// error: a file caught while something writes it is missing, empty or cut, and
// reads as the switch being off. The marker (config.LocalOnlyMarked) says the
// same to the processes that start later.
var localOnlySeenOn sync.Map

// localOnlyMarkerFailed holds the paths whose marker could not be written; it
// is logged once.
var localOnlyMarkerFailed sync.Map

func noteLocalOnly(path string, setting config.LocalOnlyConfig) {
	if !setting.Enabled {
		return
	}
	localOnlySeenOn.Store(path, true)
	if err := config.KeepLocalOnlyMarker(path); err != nil {
		if _, logged := localOnlyMarkerFailed.LoadOrStore(path, true); !logged {
			log.Printf("on this Mac only: %v", err)
		}
	}
}

func localOnlyWasOn(path string) bool {
	_, seen := localOnlySeenOn.Load(path)
	return seen || config.LocalOnlyMarked(path)
}

func localOnlyPath() string {
	if flagConfig != "" {
		return flagConfig
	}
	return defaultConfigPath()
}

var (
	errLocalOnlyNotSaid = errors.New("the config file does not say whether it is on")
	// "sources: []" is nothing ticked; no list at all is a damaged file.
	errLocalOnlyNoSources = errors.New("the config file says it is on and names no sources")
)

// localOnlySettings reads the AI settings from the config file as they are
// now. Everything is judged by one read of the file.
func localOnlySettings() (config.AIConfig, error) {
	path := localOnlyPath()
	ai, err := readLocalOnly(path)
	if err != nil {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	noteLocalOnly(path, ai.LocalOnly)
	return ai, nil
}

func readLocalOnly(path string) (config.AIConfig, error) {
	seenOn := localOnlyWasOn(path)
	raw, err := os.ReadFile(path)
	if err != nil {
		if !seenOn && errors.Is(err, fs.ErrNotExist) {
			return config.AIConfig{}, nil // no config file: the switch was never on
		}
		return config.AIConfig{}, err
	}
	cfg, err := config.LoadBytes(raw)
	if err != nil {
		if !seenOn && !bytes.Contains(bytes.ToLower(raw), []byte("local_only")) {
			return config.AIConfig{}, nil // broken elsewhere: this feature holds nothing up
		}
		return config.AIConfig{}, err
	}
	enabled, sources := config.LocalOnlySpelled(raw)
	switch {
	case seenOn && !enabled:
		return config.AIConfig{}, errLocalOnlyNotSaid
	case cfg.AI.LocalOnly.Enabled && !sources:
		return config.AIConfig{}, errLocalOnlyNoSources
	}
	return cfg.AI, nil
}
