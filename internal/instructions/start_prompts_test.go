package instructions_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/instructions"
	"watchtower/internal/sessionstart"
)

// What a start types is what the strip knows: a text changed on one side only
// would put the app's words under the owner's name.
func TestStripWholeAppStartPrompts_KnowsWhatIsTyped(t *testing.T) {
	for _, group := range []bool{false, true} {
		prompt := sessionstart.WorkOnPrompt(12, group, true)
		assert.Empty(t, instructions.StripWholeAppStartPrompts(prompt))
		assert.Empty(t, instructions.StripWholeAppStartPrompts(prompt+" "+sessionstart.PlanFirstSuffix))
		assert.Empty(t, instructions.StripWholeAppStartPrompts(prompt+"\n\n"+sessionstart.PlanFirstSuffix))
	}
}
