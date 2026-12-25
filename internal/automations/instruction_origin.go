package automations

import (
	"fmt"
	"log"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"watchtower/internal/db"
)

const (
	instructionOriginKey     = "instruction_origin"
	instructionOriginUnknown = "unknown"

	// InstructionOriginLine is the frontmatter line of a watch recipe that took
	// over the instruction its track already had. A recipe deleted since may have
	// written that instruction and quoted what it read.
	InstructionOriginLine = instructionOriginKey + ": " + instructionOriginUnknown
)

func applyInstructionOrigin(n *yaml.Node, r *Recipe) error {
	if n == nil {
		return nil
	}
	var s string
	if err := decodeField(n, instructionOriginKey, instructionOriginUnknown, &s); err != nil {
		return err
	}
	if s != instructionOriginUnknown {
		return &ParseError{Line: fileLine(n), Msg: fmt.Sprintf("%s must be %s, not %q", instructionOriginKey, instructionOriginUnknown, s)}
	}
	r.InstructionOrigin = s
	return nil
}

// InstructionOriginUnknown reports whether the text of a, or a text it ran with
// earlier, has the mark: an edit can drop the line and keep the instruction. It
// looks for the key's name alone, so a recipe that no longer parses counts too.
func InstructionOriginUnknown(database *db.DB, a *db.Automation) bool {
	marked := func(text string) bool { return strings.Contains(text, instructionOriginKey) }
	if marked(a.RecipeText) {
		return true
	}
	past, err := database.AutomationRunSnapshots(a.ID, 0)
	if err != nil {
		log.Printf("on this Mac only: the instruction of automation %d counts as of unknown origin: %v", a.ID, err)
		return true
	}
	return slices.ContainsFunc(past, marked)
}
