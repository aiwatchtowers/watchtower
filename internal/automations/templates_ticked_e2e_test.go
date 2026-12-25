package automations_test

import (
	"testing"

	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
)

// What new-mail-summary keeps in state between runs never stops it while mail
// stays on this Mac only.
func TestTemplates_MailSummaryRunsAgainWithEmailTicked(t *testing.T) {
	f := newTplFixture(t, &automationstest.FakeGenerator{Replies: []string{"- colleague C wants a contract review by Friday"}}, "email")
	a := f.installTemplate(t, "new-mail-summary", nil)
	for _, cycle := range []string{"c1", "c2"} {
		id := f.mailEvent(t, a, cycle)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
	}
	if got := f.mailDone(t, a); !sameIDs(got, "m1", "m2", "m3") {
		t.Fatalf("work done = %v; want the three messages summed up", got)
	}
	if n := len(f.outputs(t)); n != 1 {
		t.Fatalf("outputs = %d; want one summary, none for the run without newer mail", n)
	}
}
