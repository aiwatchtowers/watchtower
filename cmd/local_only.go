package cmd

import (
	"fmt"
	"log"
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
// with the switch on, until it reads one that loads and says off. Till then a
// file that does not say otherwise is an error: a file caught while something writes it is missing, empty or cut, and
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

// localOnlySettings reads the AI settings from the config file as they are
// now (config.ReadLocalOnly).
func localOnlySettings() (config.AIConfig, error) {
	path := localOnlyPath()
	ai, said, err := config.ReadLocalOnly(path, localOnlyWasOn(path))
	if err != nil {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	if said && !ai.LocalOnly.Enabled {
		localOnlySeenOn.Delete(path)
	}
	noteLocalOnly(path, ai.LocalOnly)
	return ai, nil
}
