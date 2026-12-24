package devpack

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const spacedBin = "/Users/example/Library/Application Support/Watchtower/bin/watchtower"

func browserSkillFile(folder string) string {
	return filepath.Join(folder, ".claude", "skills", BrowserSkillName, "SKILL.md")
}

func codexBrowserSkillFile(folder string) string {
	return filepath.Join(folder, ".agents", "skills", BrowserSkillName, "SKILL.md")
}

func allowOf(t *testing.T, folder string) []any {
	t.Helper()
	perms, _ := decodeSettings(t, folder)["permissions"].(map[string]any)
	allow, _ := perms["allow"].([]any)
	return allow
}

func countOf(allow []any, want string) int {
	n := 0
	for _, r := range allow {
		if r == want {
			n++
		}
	}
	return n
}

// The rule and the command the session runs are one text: a path with a
// space is quoted in both, so the allow rule matches what the agent types.
func TestBrowserAllowRule_MatchesTheCommandForASpacedPath(t *testing.T) {
	cmd := BrowserCommand(spacedBin)
	if want := "'" + spacedBin + "' browser"; cmd != want {
		t.Fatalf("command = %q, want %q", cmd, want)
	}
	rule := browserAllowRule(spacedBin)
	if want := "Bash('" + spacedBin + "' browser:*)"; rule != want {
		t.Fatalf("rule = %q, want %q", rule, want)
	}
	line := cmd + " read --mode outline"
	prefix := strings.TrimSuffix(strings.TrimPrefix(rule, "Bash("), ":*)")
	if !strings.HasPrefix(line, prefix+" ") {
		t.Fatalf("the rule %q does not match the command %q", rule, line)
	}
	if got := browserAllowRule("/tmp/acme/bin/watchtower"); got != "Bash(/tmp/acme/bin/watchtower browser:*)" {
		t.Fatalf("a plain path stays unquoted, got %q", got)
	}
	if !isOurBrowserRule(rule) || !isOurBrowserRule(browserAllowRule("/tmp/acme/bin/watchtower")) {
		t.Fatalf("our own rule must be recognized")
	}
	for _, other := range []any{"Bash(watchtower browser:*)", "Bash(/tmp/x/other browser:*)", cleanupAllowRule(spacedBin), 5} {
		if isOurBrowserRule(other) {
			t.Fatalf("%v is not ours", other)
		}
	}
}

// A settings file the owner edited keeps every other rule and key; our rule
// goes in once and a second install changes nothing.
func TestBrowserAllowRule_EditedSettingsKept(t *testing.T) {
	folder := fakeRepo(t)
	writeTestFile(t, settingsFile(folder), `{"model":"x","permissions":{"allow":["Bash(ls:*)","Bash(watchtower browser:*)"],"deny":["Bash(rm:*)"]}}`)
	changed, err := InstallBrowserPermission(folder, spacedBin)
	if err != nil || !changed {
		t.Fatalf("install: changed=%v err=%v", changed, err)
	}
	again, err := InstallBrowserPermission(folder, spacedBin)
	if err != nil || again {
		t.Fatalf("second install: changed=%v err=%v", again, err)
	}
	allow := allowOf(t, folder)
	if countOf(allow, browserAllowRule(spacedBin)) != 1 || countOf(allow, "Bash(ls:*)") != 1 || countOf(allow, "Bash(watchtower browser:*)") != 1 {
		t.Fatalf("allow = %v", allow)
	}
	s := decodeSettings(t, folder)
	if s["model"] != "x" {
		t.Fatalf("a key of the owner's was lost: %v", s)
	}
	if deny := s["permissions"].(map[string]any)["deny"]; len(deny.([]any)) != 1 {
		t.Fatalf("deny lost: %v", deny)
	}
	// A moved binary replaces our rule in place; a duplicate of ours goes.
	moved := "/opt/acme/bin/watchtower"
	writeTestFile(t, settingsFile(folder), `{"permissions":{"allow":["`+browserAllowRule(spacedBin)+`","Bash(ls:*)","`+browserAllowRule("/old/watchtower")+`"]}}`)
	if _, err := InstallBrowserPermission(folder, moved); err != nil {
		t.Fatal(err)
	}
	allow = allowOf(t, folder)
	if len(allow) != 2 || allow[0] != browserAllowRule(moved) || allow[1] != "Bash(ls:*)" {
		t.Fatalf("allow = %v", allow)
	}
	has, err := HasBrowserPermission(folder)
	if err != nil || !has {
		t.Fatalf("has: %v %v", has, err)
	}
}

// A file that is not JSON, or has a permissions shape we do not know, is
// refused and left byte for byte.
func TestBrowserAllowRule_MalformedFileIsNeverWritten(t *testing.T) {
	for name, content := range map[string]string{
		"not json":       `{"permissions": `,
		"allow a map":    `{"permissions":{"allow":{"a":1}}}`,
		"perms a list":   `{"permissions":[]}`,
		"allow a string": `{"permissions":{"allow":"x"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			folder := fakeRepo(t)
			writeTestFile(t, settingsFile(folder), content)
			if _, err := InstallBrowserPermission(folder, spacedBin); err == nil {
				t.Fatalf("a refused file must be an error")
			}
			if _, err := RemoveBrowserPermission(folder); err == nil {
				t.Fatalf("a refused file must be an error on removal")
			}
			if got := readTestFile(t, settingsFile(folder)); got != content {
				t.Fatalf("the file was written: %q", got)
			}
		})
	}
}

func TestBrowserAllowRule_RemoveKeepsTheOwnersAndDropsEmptyFile(t *testing.T) {
	folder := fakeRepo(t)
	if _, err := InstallBrowserPermission(folder, spacedBin); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // twice: the second finds nothing
		if _, err := RemoveBrowserPermission(folder); err != nil {
			t.Fatalf("remove %d: %v", i, err)
		}
	}
	if Exists(settingsFile(folder)) {
		t.Fatalf("an empty settings file must be dropped")
	}
	writeTestFile(t, settingsFile(folder), `{"permissions":{"allow":["Bash(ls:*)","`+browserAllowRule(spacedBin)+`","`+cleanupAllowRule(spacedBin)+`"]}}`)
	if _, err := RemoveBrowserPermission(folder); err != nil {
		t.Fatal(err)
	}
	if allow := allowOf(t, folder); !slices.Equal(allow, []any{"Bash(ls:*)", cleanupAllowRule(spacedBin)}) {
		t.Fatalf("allow = %v", allow)
	}
}

func TestInstallWorkbench_BrowserSkillAndAllowLine(t *testing.T) {
	folder := fakeRepo(t)
	f := newFakeClaude()
	o := workbenchOpts(folder, f)
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Browser.State != StateInstalled || rep.Browser.Path != browserSkillFile(folder) {
		t.Fatalf("browser skill: %+v", rep.Browser)
	}
	_, body := BrowserSkill()
	if readTestFile(t, browserSkillFile(folder)) != string(body) {
		t.Fatalf("the installed skill differs from the embedded one")
	}
	if !rep.BrowserPermissionChanged || countOf(allowOf(t, folder), browserAllowRule(o.Bin)) != 1 {
		t.Fatalf("allow line missing: %v", allowOf(t, folder))
	}
	if !slices.Contains(workbenchExcludeLines, ".claude/skills/"+BrowserSkillName+"/") {
		t.Fatalf("exclude line missing: %v", workbenchExcludeLines)
	}
	st, err := StatusWorkbench(context.Background(), o)
	if err != nil || st.Browser.State != StateUnchanged || !st.BrowserPermission {
		t.Fatalf("status: %+v %v", st, err)
	}

	// Running twice changes nothing.
	before := readTestFile(t, settingsFile(folder))
	rep2, err := InstallWorkbench(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Browser.State != StateUnchanged || rep2.BrowserPermissionChanged || readTestFile(t, settingsFile(folder)) != before {
		t.Fatalf("second install changed something: %+v", rep2)
	}
}

// An edited copy of the skill is the owner's: kept by install and removal,
// its exclude line kept too.
func TestInstallWorkbench_EditedBrowserSkillIsKept(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	mine := readTestFile(t, browserSkillFile(folder)) + "\nmy own line\n"
	writeTestFile(t, browserSkillFile(folder), mine)
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil || rep.Browser.State != StateDrifted {
		t.Fatalf("state=%v err=%v", rep.Browser.State, err)
	}
	if err := RemoveWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if readTestFile(t, browserSkillFile(folder)) != mine {
		t.Fatalf("the owner's edit was lost")
	}
	if !strings.Contains(readTestFile(t, filepath.Join(folder, ".git", "info", "exclude")), ".claude/skills/"+BrowserSkillName+"/") {
		t.Fatalf("a surviving skill must stay git-invisible")
	}
}

// Half-way: the skill cannot be written (a file stands where its directory
// goes), yet the allow line, the other skills and the hooks go in and the
// failure comes back. After the file is gone a second install completes.
func TestInstallWorkbench_BrowserSkillFailsHalfWay(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	writeTestFile(t, filepath.Join(folder, ".claude", "skills", BrowserSkillName), "in the way")
	rep, err := InstallWorkbench(context.Background(), o)
	if err == nil {
		t.Fatalf("a failed skill write must be reported")
	}
	if !rep.BrowserPermissionChanged || !Exists(workbenchSkillFile(folder)) {
		t.Fatalf("the other steps must still run: %+v", rep)
	}
	if err := os.Remove(filepath.Join(folder, ".claude", "skills", BrowserSkillName)); err != nil {
		t.Fatal(err)
	}
	rep, err = InstallWorkbench(context.Background(), o)
	if err != nil || rep.Browser.State != StateInstalled {
		t.Fatalf("repair: %+v %v", rep.Browser, err)
	}
}

// Half-way on removal: a malformed settings file leaves the allow line, but
// the skill still goes.
func TestRemoveWorkbench_BrowserSkillGoesWhenSettingsAreMalformed(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, settingsFile(folder), `{"permissions": `)
	if err := RemoveWorkbench(context.Background(), o); err == nil {
		t.Fatalf("a malformed file must be reported")
	}
	if Exists(browserSkillFile(folder)) {
		t.Fatalf("the skill must be removed despite the settings failure")
	}
	if err := RemoveWorkbench(context.Background(), o); err == nil {
		t.Fatalf("still malformed, still reported")
	}
}

func TestRemoveWorkbench_RemovesBrowserSkillAndAllowLineTwice(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RemoveWorkbench(context.Background(), o); err != nil {
			t.Fatalf("remove %d: %v", i, err)
		}
	}
	if Exists(browserSkillFile(folder)) || Exists(settingsFile(folder)) {
		t.Fatalf("something is left")
	}
}

func TestInstallCodex_BrowserSkillCopyEqualsClaudeCopy(t *testing.T) {
	folder := fakeRepo(t)
	o := codexOpts(folder)
	if _, err := InstallCodexForTest(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	_, body := BrowserSkill()
	if readTestFile(t, codexBrowserSkillFile(folder)) != string(body) {
		t.Fatalf("the codex copy differs from the embedded skill")
	}
	if !strings.Contains(readTestFile(t, filepath.Join(folder, ".git", "info", "exclude")), ".agents/skills/"+BrowserSkillName+"/\n") {
		t.Fatalf("exclude line missing")
	}
	// Twice, then remove twice.
	if _, err := InstallCodexForTest(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := RemoveCodexForTest(context.Background(), o); err != nil {
			t.Fatalf("remove %d: %v", i, err)
		}
	}
	if Exists(codexBrowserSkillFile(folder)) || Exists(filepath.Join(folder, ".agents")) {
		t.Fatalf("something is left")
	}
}

func TestBrowserSkill_ShapeAndDescription(t *testing.T) {
	name, body := BrowserSkill()
	if name != BrowserSkillName {
		t.Fatalf("name %q", name)
	}
	s := string(body)
	if !strings.Contains(s, "\nname: watchtower-browser\n") {
		t.Fatalf("frontmatter name missing")
	}
	const desc = "Use when a task needs a web page the session cannot fetch otherwise: open, read and act in the agent browser inside Watchtower through `watchtower browser …`, after the owner grants hosts with browser_request."
	if !strings.Contains(s, desc) {
		t.Fatalf("the description is not the agreed text")
	}
	if !HasMarker(s) {
		t.Fatalf("the installer-owned skill must carry the pack marker")
	}
	if strings.Contains(s, "\r") {
		t.Fatalf("CR in the skill")
	}
	if n := len(strings.Fields(s)); n > 800 {
		t.Fatalf("%d words, the limit is 800", n)
	}
}
