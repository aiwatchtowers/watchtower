// Package localsetup sets up a tested local model for On This Mac Only: which
// models there are and which of them suit this computer.
package localsetup

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

// Model is a local model that passed our tests.
type Model struct {
	Name        string `json:"name"`
	Tag         string `json:"tag"` // Ollama's name for it
	Line        string `json:"line"`
	DownloadGB  int    `json:"download_gb"` // decimal GB, as Ollama's site has it
	MinMemoryGB int    `json:"min_memory_gb"`
	MinOllama   string `json:"min_ollama"` // the smallest version that runs it
}

// spareGB stays free on the disk after a download.
const spareGB = 10

// NeedsFreeGB is the free disk space a download of the model asks for.
func (m Model) NeedsFreeGB() int { return m.DownloadGB + spareGB }

// DiskText says that freeGB of free space is too little for the download.
func (m Model) DiskText(freeGB int) string {
	return fmt.Sprintf("%s needs %d GB of free space, and this Mac has %d GB.", m.Name, m.NeedsFreeGB(), freeGB)
}

//go:embed models.json
var modelsJSON []byte

var models = parseModels(modelsJSON)

func parseModels(data []byte) []Model {
	var list []Model
	if err := json.Unmarshal(data, &list); err != nil {
		panic(fmt.Sprintf("localsetup: models.json: %v", err)) // built in, so any test run finds it
	}
	return list
}

// Models is the list, the one to prefer first.
func Models() []Model { return slices.Clone(models) }

// Find is the listed model with this name or tag.
func Find(nameOrTag string) (Model, bool) {
	i := slices.IndexFunc(models, func(m Model) bool { return m.Name == nameOrTag || m.Tag == nameOrTag })
	if i < 0 {
		return Model{}, false
	}
	return models[i], true
}
