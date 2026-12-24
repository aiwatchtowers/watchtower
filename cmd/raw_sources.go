package cmd

import (
	"log"

	"watchtower/internal/config"
	"watchtower/internal/tools"
)

// keptRawSources returns the sources whose raw text the owner keeps on this
// Mac (Settings → AI → On This Mac Only) as the config file says right now:
// tool servers and chat sessions live for hours, and a tick must hold for
// their next call. A setting that cannot be read (localOnlySettings has the
// rule) keeps every source.
func keptRawSources() []string {
	ai, err := localOnlySettings()
	if err != nil {
		log.Printf("on this Mac only: every source counts as kept on this Mac: %v", err)
		return tools.AllLocalSources()
	}
	var ticked []string
	for _, s := range tools.AllLocalSources() {
		if ai.LocalOnly.Covers(s) {
			ticked = append(ticked, s)
		}
	}
	return ticked
}

// hiddenSourcesFor is keptRawSources for a server or a loop started from cfg.
// It notes the switch cfg was loaded with, so that a config file lost before
// the first call does not read as off.
func hiddenSourcesFor(cfg *config.Config) func() []string {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	return keptRawSources
}
