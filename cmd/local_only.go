package cmd

import (
	"fmt"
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
	path := localOnlyPath()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		configFilesSeen.Store(path, true)
	}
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

// configFilesSeen holds the config file's path once this process has seen the
// file. From then on a missing file is an error and not the defaults, which
// have the switch off and would let raw text out.
var configFilesSeen sync.Map

func localOnlyPath() string {
	if flagConfig != "" {
		return flagConfig
	}
	return defaultConfigPath()
}

// localOnlySettings reads the AI settings from the config file as they are
// now.
func localOnlySettings() (config.AIConfig, error) {
	path := localOnlyPath()
	cfg, err := config.Load(path)
	if err != nil {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	// Load gives the defaults for a missing file, so whether it is there is
	// asked after: a file that goes away in between is then missing too.
	_, err = os.Stat(path)
	if err == nil {
		configFilesSeen.Store(path, true)
		return cfg.AI, nil
	}
	if _, seen := configFilesSeen.Load(path); !seen && os.IsNotExist(err) {
		return cfg.AI, nil
	}
	return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
}
