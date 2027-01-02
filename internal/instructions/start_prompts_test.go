package instructions_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
	"watchtower/internal/instructions"
	"watchtower/internal/sessionstart"
	"watchtower/internal/workbenchcheck"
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

func desktopSource(t *testing.T, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore"}, parts...)...))
	require.NoError(t, err)
	return string(raw)
}

// The Mac app's own first prompts, read from its source: the setup of a new
// workbench and the fix of a board drift, with every kind of finding.
func TestStripWholeAppStartPrompts_KnowsTheMacAppsPrompts(t *testing.T) {
	launch, drift := desktopSource(t, "Services", "TerminalLaunch.swift"), desktopSource(t, "Models", "WorkbenchDrift.swift")
	swift := func(text string) string { // the text as Swift writes it
		t.Helper()
		require.Contains(t, launch, text)
		return strings.NewReplacer(`\(WorkbenchNames.skill)`, devpack.WorkbenchSkillName, `\(workbenchID)`, "7").Replace(text)
	}
	setup := swift(`Set up this Watchtower workbench using the \(WorkbenchNames.skill) skill.`)
	assert.Empty(t, instructions.StripWholeAppStartPrompts(setup))

	head := swift(`Fix the board drift using the \(WorkbenchNames.skill) skill: run `) +
		swift("`watchtower workbench check --workbench \\(workbenchID)`, then update the board as each finding says. ")
	swift(`"Findings now: \(list)."`)
	swift(`"#\(finding.targetID) \(label.prefix(1).lowercased())\(label.dropFirst())"`)
	swift(`listed.joined(separator: "; ")`)
	swift(`"; and \(findings.count - driftFixPromptLimit) more"`)
	var all []string
	for _, kind := range []string{workbenchcheck.KindMergedOpen, workbenchcheck.KindDoneUnmerged, workbenchcheck.KindBranchMissing,
		workbenchcheck.KindPRClosed, workbenchcheck.KindStale, workbenchcheck.KindFolderRemoved} {
		label := kind // a kind Swift has no words for is shown as it is
		if m := regexp.MustCompile(`case "` + kind + `": "([^"]+)"`).FindStringSubmatch(drift); m != nil {
			label = m[1]
		}
		all = append(all, "#12 "+strings.ToLower(label[:1])+label[1:])
		assert.Empty(t, instructions.StripWholeAppStartPrompts(head+"Findings now: "+all[len(all)-1]+"."), kind)
	}
	list := head + "Findings now: " + strings.Join(all, "; ")
	assert.Empty(t, instructions.StripWholeAppStartPrompts(list+"; and 5 more."))

	for _, his := range []string{setup + " Do not merge.", "Set up this Watchtower workbench", list + ". Do not merge.", head + "Findings now: #12 do not merge."} {
		assert.Equal(t, his, instructions.StripWholeAppStartPrompts(his))
	}
}
