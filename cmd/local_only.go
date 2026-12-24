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
// switch off in cfg it is cloud itself.
func localGuard(cfg *config.Config, cloud digest.Generator) digest.Generator {
	return localonly.Wrap(cfg, cloud, localonly.Deps{
		Settings: func() (config.AIConfig, error) { return localOnlySettings(cfg) },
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

// localOnlySettings reads the AI settings from the config file as they are
// now. started is the config the process runs with: when it has the switch on,
// a file that is gone is an error, not the defaults, which would let raw text
// out.
func localOnlySettings(started *config.Config) (config.AIConfig, error) {
	path := flagConfig
	if path == "" {
		path = defaultConfigPath()
	}
	if _, err := os.Stat(path); err != nil && (started.AI.LocalOnly.Enabled || !os.IsNotExist(err)) {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return config.AIConfig{}, fmt.Errorf("reading the On This Mac Only setting: %w", err)
	}
	return cfg.AI, nil
}
