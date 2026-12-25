package cmd

import (
	"log"
	"sync"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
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

// recipeSourcesFor tells which sources' raw text the script of an automation may
// read (tools.Registry.SetRecipeSources). The registry that knows the tools is
// built at the first question: buildToolRegistry itself asks for this function.
func recipeSourcesFor(cfg *config.Config, database *db.DB) func(automationID int64) []string {
	registry := sync.OnceValue(func() *tools.Registry { return buildAutomationRegistry(cfg, database) })
	return func(automationID int64) []string {
		a, err := database.GetAutomation(automationID)
		if err != nil {
			log.Printf("on this Mac only: automation %d counts as reading every source: %v", automationID, err)
			return tools.AllLocalSources()
		}
		return automations.RecipeRawSources(database, a, registry())
	}
}

// hiddenSourcesFor is keptRawSources for a server or a loop started from cfg.
// It notes the switch cfg was loaded with, so that a config file lost before
// the first call does not read as off.
func hiddenSourcesFor(cfg *config.Config) func() []string {
	noteLocalOnly(localOnlyPath(), cfg.AI.LocalOnly)
	return keptRawSources
}
