package watch

import (
	"context"
	"strings"
	"testing"

	"watchtower/internal/automations"
	"watchtower/internal/db"
)

// The instruction of an unbound track may be one that a deleted recipe wrote out
// of a message it read: the new recipe says that nobody knows.
func TestWatchStart_InstructionOfUnknownOrigin(t *testing.T) {
	const mark = "\n" + automations.InstructionOriginLine + "\n---\n"
	for name, tc := range map[string]struct {
		track  db.Track
		opts   StartOptions
		marked bool
	}{
		"taken over from the track": {db.Track{Text: "Refund", Instruction: "watch the refund"}, StartOptions{}, true},
		"of known origin":           {db.Track{Text: "Refund", Instruction: "watch the refund"}, StartOptions{KnownOrigin: true}, false},
		"no instruction":            {db.Track{Text: "Refund", Context: "the refund"}, StartOptions{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStartFixture(t)
			tr := f.track(t, tc.track)
			tc.opts.Now = testNow
			a, err := Start(context.Background(), f.d, f.ix, f.ws, tr, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if a.ParseError != "" {
				t.Fatal(a.ParseError)
			}
			if got := strings.Contains(a.RecipeText, mark); got != tc.marked {
				t.Fatalf("marked = %v; want %v:\n%s", got, tc.marked, a.RecipeText)
			}
			if shown, err := StartRecipe(tr); !tc.opts.KnownOrigin && (err != nil || string(shown) != a.RecipeText) {
				t.Errorf("the owner's window shows (%v):\n%s", err, shown)
			}
			// A second start confirms the recipe only while it is the untouched template.
			tc.opts.Confirm = true
			if a, err = Start(context.Background(), f.d, f.ix, f.ws, tr, tc.opts); err != nil || !a.Confirmed() {
				t.Fatalf("confirm = %+v, %v", a, err)
			}
			// An edit may keep a part of the quote, so it keeps the mark.
			edited, err := SetInstruction([]byte(a.RecipeText), "watch the refund of acme")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(edited), mark); got != tc.marked {
				t.Errorf("marked after an edit = %v; want %v", got, tc.marked)
			}
		})
	}
}
