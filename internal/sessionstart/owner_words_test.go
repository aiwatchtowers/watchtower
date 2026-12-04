package sessionstart

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Every prompt WorkOnPrompt writes, with or without the plan-first suffix,
// is Watchtower's, not the owner's; a brief the owner typed stays theirs.
func TestOwnerWords_DropsEveryWorkOnPromptAndCutsPlanFirst(t *testing.T) {
	for _, group := range []bool{false, true} {
		for _, knows := range []bool{false, true} {
			p := WorkOnPrompt(42, group, knows)
			assert.Empty(t, OwnerWords(p), p)
			assert.Empty(t, OwnerWords(p+" "+PlanFirstSuffix), p)
		}
	}
	assert.Equal(t, "keep the old schema", OwnerWords("keep the old schema "+PlanFirstSuffix))
	assert.Equal(t, "Work on target #42 first, then the docs", OwnerWords("Work on target #42 first, then the docs"))
	assert.Empty(t, OwnerWords(PlanFirstSuffix))
}
