// Package localsetup sets up a tested local model for On This Mac Only: which
// models there are and which of them suit this computer.
package localsetup

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"watchtower/internal/harness/localserver"
)

// Model is a local model that passed our tests.
type Model struct {
	Name        string `json:"name"`
	Tag         string `json:"tag"` // Ollama's name for it
	Line        string `json:"line"`
	DownloadGB  int    `json:"download_gb"` // decimal GB, as Ollama's site has it
	MinMemoryGB int    `json:"min_memory_gb"`
	MinServer   string `json:"min_server"` // the smallest version that runs it
}

const (
	bytesPerGB = 1_000_000_000
	// spareGB stays free on the disk after a download.
	spareGB = 10
)

// needsFree is the free disk space for a download with left bytes to come, the
// one rule for the list and for a download that runs.
func needsFree(left int64) int64 { return max(0, left) + spareGB*bytesPerGB }

// gbUp rounds up, and Machine.FreeGB down: so a sentence about too little
// space never names the same number twice.
func gbUp(bytes int64) int { return int((bytes + bytesPerGB - 1) / bytesPerGB) }

func diskText(name string, needGB, freeGB int) string {
	return fmt.Sprintf("%s needs %d GB of free space, and this Mac has %d GB.", name, needGB, freeGB)
}

// DiskText says that freeGB of free space is too little for the download.
func (j Judged) DiskText(freeGB int) string {
	return diskText(j.Name, j.NeedsFreeGB, freeGB)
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

// Find is the listed model with this name or tag, in any case.
func Find(nameOrTag string) (Model, bool) {
	i := slices.IndexFunc(models, func(m Model) bool {
		return strings.EqualFold(m.Name, nameOrTag) || localserver.Registered().SameModel(m.Tag, nameOrTag)
	})
	if i < 0 {
		return Model{}, false
	}
	return models[i], true
}
