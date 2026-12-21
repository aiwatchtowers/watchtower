package devpack

import "testing"

// The skill as an agent receives it (spec 2026-12-17): the installed body
// plus the sections it reads on demand through load_skill. Guards whose
// phrase moved to the guide read it here, with the same assertions.

// DeliveredWorkbenchSkill is the body followed by the on-demand guide.
func DeliveredWorkbenchSkill() string {
	_, body := WorkbenchSkill()
	return string(body) + "\n\n" + string(WorkbenchGuide())
}

// GuideSection is the guide's "## heading" section, trimmed.
func GuideSection(t *testing.T, heading string) string {
	t.Helper()
	return skillSection(t, "\n"+string(WorkbenchGuide()), heading)
}

// ToolReference is the full tool list the body's Tools section summarises.
func ToolReference(t *testing.T) string {
	t.Helper()
	return GuideSection(t, "Tool reference")
}

// AskingTheOwnerAsDelivered is the body's Asking the owner section followed
// by the review bullets that moved out of it.
func AskingTheOwnerAsDelivered(t *testing.T) string {
	t.Helper()
	_, body := WorkbenchSkill()
	return skillSection(t, "\n"+string(body), "Asking the owner") + "\n\n" +
		GuideSection(t, "Design, spec and plan reviews")
}
