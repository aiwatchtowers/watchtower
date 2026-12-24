package cmd

import (
	"log"

	"watchtower/internal/config"
	"watchtower/internal/tools"
)

// keptRawSources returns the sources whose raw text the owner keeps on this
// Mac (Settings → AI → On This Mac Only) as the config file says right now:
// tool servers and chat sessions live for hours, and a tick must hold for
// their next call. A config that cannot be read keeps every source.
func keptRawSources() []string {
	path := flagConfig
	if path == "" {
		path = defaultConfigPath()
	}
	cfg, err := config.Load(path)
	if err != nil {
		log.Printf("on this Mac only: the config could not be read, so every source counts as kept on this Mac: %v", err)
		return tools.AllLocalSources()
	}
	return tickedSources(cfg)
}

// tickedSources are the sources cfg keeps on this Mac.
func tickedSources(cfg *config.Config) []string {
	var ticked []string
	for _, s := range tools.AllLocalSources() {
		if cfg.AI.LocalOnly.Covers(s) {
			ticked = append(ticked, s)
		}
	}
	return ticked
}
