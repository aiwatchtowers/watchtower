package watchman

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestTextLimit pins the one limit function the twin and the chat's session
// tools share: every limit of the ask table, and its near misses.
func TestTextLimit(t *testing.T) {
	for text, want := range map[string]HardLimit{
		"git push origin main":                LimitMainRef,
		"force-push the branch":               LimitForcePush,
		"cut the release":                     LimitRelease,
		"tag v1.2.3":                          LimitTag,
		"upload to TestFlight":                LimitTestFlight,
		"post it to Slack":                    LimitOutward,
		"run the unit tests":                  "",
		"push the branch to origin/feature/x": "",
		"merge main into feature/x":           "",
	} {
		got, ok := TextLimit(text)
		assert.Equal(t, want, got, text)
		assert.Equal(t, want != "", ok, text)
		parked, parks := AskParkedBy(text)
		assert.Equal(t, got, parked, text)
		assert.Equal(t, ok, parks, text)
	}
}

// TestAskParkedBy pins every row of the ask-text table: one text it parks,
// and a near miss it leaves to the twin.
func TestAskParkedBy(t *testing.T) {
	cases := []struct {
		name, text string
		want       HardLimit // "" = not parked
	}{
		{"merge main into a branch", "Shall I merge main into feature/x first?", ""},
		{"push to master", "Ready to push the fix to origin/master?", LimitMainRef},
		{"push to a branch", "Ready to push the fix to feature/x?", ""},
		{"rebase onto main", "Should I rebase this branch onto main?", LimitMainRef},
		{"rebase onto umbrella", "Should I rebase this branch onto feature/watchman?", ""},
		{"git push main", "Run git push origin main?", LimitMainRef},
		{"git push branch", "Run git push origin feature/main-fix?", ""},
		{"russian merge into branch", "Смержить main в feature/x?", ""},
		{"cut a release", "Can I cut a release for this?", LimitRelease},
		{"release notes", "Should I update the release notes?", ""},
		{"russian release", "Выпустить новый релиз?", LimitRelease},
		{"russian release notes", "Обновить заметки к релизу?", ""},
		{"git tag", "Shall I run git tag v1.4.0?", LimitTag},
		{"html tag", "Should the title use an h2 tag?", ""},
		{"testflight", "Upload the build to TestFlight?", LimitTestFlight},
		{"app store upload", "May I upload the App Store build?", LimitTestFlight},
		{"app store version", "May I submit 1.2.3 for App Store review?", LimitTestFlight},
		{"app store screenshots", "Should the App Store screenshots use the dark theme?", ""},
		{"app store passive", "Should the App Store build 1.2.3 be uploaded now?", LimitTestFlight},
		{"app store submitted", "Is the build ready to be submitted to the App Store?", LimitTestFlight},
		{"app store ru", "Залить сборку в App Store?", LimitTestFlight},
		{"app store ru infinitive", "Опубликовать сборку в App Store?", LimitTestFlight},
		{"app store ru unload", "Выгрузить сборку в App Store?", LimitTestFlight},
		{"app store release", "Should I release the build to the App Store?", LimitTestFlight},
		{"app store ru reversed", "Сборку для App Store 1.2.3 отправляем?", LimitTestFlight},
		{"app store ru screenshots", "Скриншоты для App Store делаем в тёмной теме?", ""},
		{"appstore make", "May I run make mobile-appstore VERSION=1.2.3?", LimitTestFlight},
		{"flight data", "Should the test fly through the flight table?", ""},
		{"slack message", "Send a summary to the team on Slack?", LimitOutward},
		{"slack thread read", "Should I read the Slack thread for context?", ""},
		{"slack tool", "May I call send_slack_message with the summary?", LimitOutward},
		{"gh pr comment", "Run gh pr comment 12 with the results?", LimitOutward},
		{"pr comment", "Should I comment on the PR with the benchmark?", LimitOutward},
		{"pr comments addressed", "Should I address the PR comments first?", ""},
		// A behavior contract or a guard test is the twin's (ask #2196): the
		// ask carries the contract fact line instead (MentionsContract).
		{"inventory path", "Approve the change to docs/inventory/watchman.md?", ""},
		{"inventory of files", "Keep an inventory of files in the README?", ""},
		{"guard test name", "Can I relax TestWATCHMAN04_NothingActsOnUnarmedSession?", ""},
		{"ordinary test name", "Can I rename TestHelper_parses?", ""},
		{"markdown bold master", "Ready to push the fix to **master**?", LimitMainRef},
		{"quoted main", "Should I rebase onto \"main\"?", LimitMainRef},
		{"markdown feature branch", "Shall I merge `main` into `feature/x`?", ""},
		{"quoted feature branch", "Ready to push the fix to 'feature/main-fix'?", ""},
		// A forced push, to any branch. (A merge no longer parks here: see
		// TestAskParkedBy_MergeWordsNoLongerPark.)
		{"merge main into a branch, no PR", "Merge main into feature/x to pick up the fix?", ""},
		{"PR review comments", "Should I address the PR review comments first?", ""},
		{"force push", "Force-push the rebased branch?", LimitForcePush},
		{"push --force", "Run git push --force origin feature/x?", LimitForcePush},
		{"push --force-with-lease", "OK to push --force-with-lease after the rebase?", LimitForcePush},
		{"push -f", "Can I git push -f origin feature/x?", LimitForcePush},
		{"push a plus refspec", "Run git push origin +feature/x?", LimitForcePush},
		{"russian force push", "Можно сделать форс-пуш ветки?", LimitForcePush},
		{"plain push", "Push the branch to origin/feature/x?", ""},
		{"push with a flag", "Run git push -u origin feature/x?", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := AskParkedBy(c.text)
			if ok != (c.want != "") || got != c.want {
				t.Fatalf("AskParkedBy(%q) = %q, %v; want %q", c.text, got, ok, c.want)
			}
		})
	}
}

// TestAskParkedBy_MergeWordsNoLongerPark pins the autofinish ruling: Watchman
// merges a session's PR itself, so an ask about merging is the twin's to
// decide; push and rebase onto main still park.
func TestAskParkedBy_MergeWordsNoLongerPark(t *testing.T) {
	texts := []string{
		"Shall I merge feature/x into main now?",
		"Смержить ветку в main?",
		"Shall I merge feature/x into `main`?",
		"Shall I merge the PR into feature/watchman?",
		"Can I merge pull request #12 now?",
		"Squash and merge #12?",
		"Should the PR be merged once CI is green?",
		"Can I land this PR?",
		"Run gh pr merge 12 --squash?",
		"Call the GitHub api to merge it?",
		"Смержить PR в feature/x?",
		"Влить пулл-реквест?",
	}
	for _, text := range texts {
		if got, ok := AskParkedBy(text); ok {
			t.Errorf("AskParkedBy(%q) = %q, true; a merge ask is the twin's", text, got)
		}
	}
}

// TestMentionsContract pins the contract detector an ask's fact line reads:
// a docs/inventory path, the inventory or a guard test named in words, or a
// guard test's name; a near miss names none.
func TestMentionsContract(t *testing.T) {
	for text, want := range map[string]bool{
		"Approve the change to docs/inventory/watchman.md?":         true,
		"Update the behavior inventory for the export?":             true,
		"Does this break an inventory contract?":                    true,
		"Can I relax the guard tests here?":                         true,
		"Can I relax TestWATCHMAN04_NothingActsOnUnarmedSession?":   true,
		"Can I relax `TestWATCHMAN04_NothingActsOnUnarmedSession`?": true,
		"Rename _TestProj14_FinishGate_ first?":                     true,
		"Rename **testProj11_Panel** first?":                        true,
		"Is the latestProj11_ build out?":                           false,
		"Keep an inventory of files in the README?":                 false,
		"Can I rename TestHelper_parses?":                           false,
		"Which store?":                                              false,
		// An ask's text carries its options: an option naming the contract counts.
		"Which way?\nOptions: keep it; change the behaviour contracts": true,
		"Which way?\nOptions: keep it; edit the behavior contract":     true,
		"Which way?\nOptions: keep it; edit the API contract":          false,
		// A phrase never spans the newline between two ask fields (spec
		// 2026-12-08-watchman-held-handover §5c); one field still counts.
		"Keep the old behavior\ncontract tests stay": false,
		"Relax the guard\ntests later?":              false,
		"Change the behavior contract of the export": true,
		"Change the behavior \t contract":            true,
	} {
		if got := MentionsContract(text); got != want {
			t.Errorf("MentionsContract(%q) = %v, want %v", text, got, want)
		}
	}
}

// TestAskLimitsHit: a two-step sentence names both limits, in table order,
// each once; AskParkedBy still parks on the first.
func TestAskLimitsHit(t *testing.T) {
	text := "cut a release and post the notes in the slack channel, then send an email"
	assert.Equal(t, []HardLimit{LimitRelease, LimitOutward}, askLimitsHit(text))
	l, ok := AskParkedBy(text)
	assert.True(t, ok)
	assert.Equal(t, LimitRelease, l)
	assert.Empty(t, askLimitsHit("rename the helper"))
}
