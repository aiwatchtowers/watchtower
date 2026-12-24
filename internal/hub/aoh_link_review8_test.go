package hub

import (
	"fmt"
	"testing"

	"watchtower/internal/aoh/link"
)

// TestAOHErrClassLinkedElsewhereFirst: a refusal of a code because the
// old link was confirmed may carry another link error inside (finishing
// that link failed); the class is the refusal.
func TestAOHErrClassLinkedElsewhereFirst(t *testing.T) {
	err := fmt.Errorf("%w: finishing that link: %w", link.ErrLinkedElsewhere, link.ErrRefused)
	if c := aohErrClass(err); c != AOHErrLinkedElsewhere {
		t.Fatalf("class %q", c)
	}
}
