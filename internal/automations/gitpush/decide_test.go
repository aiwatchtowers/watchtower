package gitpush

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

// seen is what git holds: the recipe on main, in HEAD (now and when the text
// was approved) and in their merge base.
type seen struct{ main, head, base string }

func versions(main, head, base string) seen { return seen{main, head, base} }

func (s seen) decide(p db.AutomationPush, approved string, behind bool) verdict {
	return decide(p, workbenchgit.RecipeVersions{Main: s.main, Head: s.head},
		workbenchgit.RecipeBase{Own: s.head, Merge: s.base}, approved, behind)
}

// savedRow is a row saved in the app; commit "" = the app never pushed it.
func savedRow(blob, commit string) db.AutomationPush {
	return db.AutomationPush{SavedHere: true, PushedBlob: blob, PushedCommit: commit}
}

func TestDecide_Rules(t *testing.T) {
	t.Parallel()
	confirmed := db.AutomationPush{}
	kept := savedRow("v2", "c")
	kept.MainExact = true
	for name, tc := range map[string]struct {
		p        db.AutomationPush
		v        seen
		approved string
		behind   bool
		want     verdict
	}{
		"main has the approved text":                      {savedRow("", ""), versions("v2", "v1", "v1"), "v2", false, verdictAlreadyThere},
		"main has it and the owner only confirmed":        {confirmed, versions("v1", "v1", "v1"), "v1", false, verdictAlreadyThere},
		"a deletion main already has":                     {savedRow("", ""), versions("", "v1", "v1"), "", false, verdictAlreadyThere},
		"a new recipe":                                    {savedRow("", ""), versions("", "", ""), "v1", false, verdictPush},
		"a confirmed text that is not committed":          {confirmed, versions("v1", "v1", "v1"), "v2", false, verdictPush},
		"main has what the app pushed":                    {savedRow("v2", "c"), versions("v2", "v1", "v1"), "v3", false, verdictPush},
		"main has the merge base's text":                  {savedRow("", ""), versions("v1", "v2", "v1"), "v3", false, verdictPush},
		"main has HEAD's text":                            {savedRow("", ""), versions("v2", "v2", "v1"), "v3", false, verdictPush},
		"the merge base's text, pushed before and behind": {savedRow("v2", "c"), versions("v3", "v3", "v3"), "v4", true, verdictPush},
		"the merge base's text, pushed after it":          {savedRow("v2", "c"), versions("v1", "v0", "v1"), "v4", false, verdictConflict},
		"HEAD's text, pushed after the merge base":        {savedRow("v2", "c"), versions("v1", "v1", "v0"), "v4", false, verdictConflict},
		"somebody else's text":                            {savedRow("", ""), versions("other", "v1", "v1"), "v2", false, verdictConflict},
		"a deletion of somebody else's text":              {savedRow("", ""), versions("other", "v1", "v1"), "", false, verdictConflict},
		"after Keep Mine, the text the owner compared":    {kept, versions("v2", "v1", "v1"), "v3", false, verdictPush},
		"after Keep Mine, the merge base's text":          {kept, versions("v1", "v0", "v1"), "v3", true, verdictConflict},
		"after Keep Mine, HEAD's text":                    {kept, versions("v1", "v1", "v0"), "v3", true, verdictConflict},
		"after Keep Mine, main has the approved text":     {kept, versions("v3", "v3", "v3"), "v3", true, verdictAlreadyThere},
		"a deletion of the known text":                    {savedRow("", ""), versions("v1", "v1", "v1"), "", false, verdictPush},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.v.decide(tc.p, tc.approved, tc.behind))
		})
	}
}

// The app pushed v2; the owner saves v1, the text HEAD still holds.
func TestDecide_BackToHeadTextAfterOwnPush(t *testing.T) {
	t.Parallel()
	assert.Equal(t, verdictPush, versions("v2", "v1", "v1").decide(savedRow("v2", "c"), "v1", false))
}

// The app pushed a new recipe; the owner deletes it, and HEAD never had it.
func TestDecide_BackToAbsentAfterOwnPush(t *testing.T) {
	t.Parallel()
	assert.Equal(t, verdictPush, versions("v1", "", "").decide(savedRow("v1", "c"), "", false))
}

// main went back to the text the folder is built on, after the app's push.
func TestDecide_SomebodyRevertedOursIsConflict(t *testing.T) {
	t.Parallel()
	assert.Equal(t, verdictConflict, versions("v1", "v1", "v1").decide(savedRow("v2", "c"), "v3", false))
}

func TestDecide_ConfirmedBranchTextIsIdle(t *testing.T) {
	t.Parallel()
	assert.Equal(t, verdictIdle, versions("v1", "v2", "v1").decide(db.AutomationPush{}, "v2", false))
	pushed := db.AutomationPush{PushedBlob: "v1", PushedCommit: "c"}
	assert.Equal(t, verdictIdle, versions("v1", "v2", "v1").decide(pushed, "v2", true), "also when the app has pushed it")
	assert.Equal(t, verdictIdle, versions("other", "v2", "v1").decide(db.AutomationPush{}, "v2", false), "no conflict: nothing goes out")
}

func TestDecide_SavedBranchTextIsPushed(t *testing.T) {
	t.Parallel()
	assert.Equal(t, verdictPush, versions("v1", "v2", "v1").decide(savedRow("", ""), "v2", false))
}

func TestDecide_AbsentEqualsEmptyBlobOnlyWithAPushedCommit(t *testing.T) {
	t.Parallel()
	gone := versions("", "v1", "v1")
	assert.Equal(t, verdictPush, gone.decide(savedRow("", "c"), "v2", false), "the app deleted it on main itself")
	assert.Equal(t, verdictConflict, gone.decide(savedRow("", ""), "v2", false), "somebody else did")
}

// HEAD moved onto a colleague's text after the approval: what it holds now
// says nothing about what the owner was shown (D17).
func TestDecide_HeadAfterTheApprovalIsNoBase(t *testing.T) {
	t.Parallel()
	now := workbenchgit.RecipeVersions{Main: "theirs", Head: "theirs"}
	assert.Equal(t, verdictConflict, decide(savedRow("", ""), now, workbenchgit.RecipeBase{Own: "v1", Merge: "v1"}, "v2", false))
	assert.Equal(t, verdictIdle, decide(db.AutomationPush{}, workbenchgit.RecipeVersions{Main: "v1", Head: "v2"},
		workbenchgit.RecipeBase{Own: "v1", Merge: "v1"}, "v2", false), "whether the text stays on a branch is asked of HEAD now")
}

func TestDecide_UnknownBase(t *testing.T) {
	t.Parallel()
	unknown := workbenchgit.RecipeBase{}
	onMain, notOnMain := workbenchgit.RecipeVersions{Main: "v1", Head: "v1"}, workbenchgit.RecipeVersions{Head: "v1"}
	assert.Equal(t, verdictConflict, decide(savedRow("", ""), onMain, unknown, "v2", false))
	assert.Equal(t, verdictConflict, decide(savedRow("", ""), onMain, unknown, "", false), "a deletion")
	assert.Equal(t, verdictPush, decide(savedRow("", ""), notOnMain, unknown, "v2", false))
	assert.Equal(t, verdictPush, decide(savedRow("v1", "c"), onMain, unknown, "v2", false), "main has what the app pushed")
	assert.Equal(t, verdictConflict, decide(savedRow("v1", "c"), notOnMain, unknown, "v2", false), "somebody deleted what the app pushed")
}
