package localsetup

import (
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/harness/localserver"
)

// Judged is a listed model and how it suits this computer.
type Judged struct {
	Model
	NeedsFreeGB      int  `json:"needs_free_gb"` // for what is still to download, and spareGB
	Installed        bool `json:"installed"`
	FitsMemory       bool `json:"fits_memory"`
	FitsDisk         bool `json:"fits_disk"` // true for an installed model: it needs no more space
	NeedsNewerServer bool `json:"needs_newer_server"`
	Recommended      bool `json:"recommended"` // the first that fits the memory, whatever the disk says
}

// Judge says of each model whether m can hold it and whether Ollama's version
// runs it. installed are the tags Ollama lists. A version that cannot be
// compared, "" too, is no reason to stop: Ollama itself refuses a model it is
// too old for.
func Judge(models []Model, m Machine, installed []string, version string) []Judged {
	judged := make([]Judged, 0, len(models))
	recommended := false
	for _, model := range models {
		need := needsFree(int64(model.DownloadGB)*bytesPerGB - m.leftOf(model))
		j := Judged{
			Model:            model,
			NeedsFreeGB:      gbUp(need),
			Installed:        slices.ContainsFunc(installed, func(name string) bool { return localserver.Registered().SameModel(name, model.Tag) }),
			FitsMemory:       m.MemoryGB >= model.MinMemoryGB,
			NeedsNewerServer: olderThan(version, model.MinServer),
		}
		j.FitsDisk = j.Installed || m.FreeBytes >= need
		j.Recommended = j.FitsMemory && !recommended
		recommended = recommended || j.Recommended
		judged = append(judged, j)
	}
	return judged
}

// olderThan is false when either version cannot be read.
func olderThan(version, minimum string) bool {
	have, ok := parseVersion(version)
	need, okNeed := parseVersion(minimum)
	return ok && okNeed && slices.Compare(have, need) < 0
}

// parseVersion reads "0.40.25"; what follows a "-" or "+" does not count. An
// Ollama built from source calls itself 0.0.0, which says nothing.
func parseVersion(s string) ([]uint64, bool) {
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 || s == "0.0.0" {
		return nil, false
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, false
		}
		numbers[i] = n
	}
	return numbers, true
}
