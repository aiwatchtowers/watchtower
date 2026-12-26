package claude

import (
	"regexp"

	"watchtower/internal/harness"
)

var ownNote = regexp.MustCompile(`^\.claude/projects/[^/]+/memory/.`)

// IsOwnNote implements harness.OwnNotes: a project's memory folder.
func (module) IsOwnNote(rel string) bool { return ownNote.MatchString(rel) }

var _ harness.OwnNotes = module{}
