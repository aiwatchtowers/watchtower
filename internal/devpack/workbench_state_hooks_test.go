package devpack

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/sessionagent"
)

// The session state hooks (UserPromptSubmit, Notification, PostToolUse,
// StopFailure, SubagentStop, SubagentStart, PostToolUseFailure and, in its
// own "*" group, PreToolUse) are installed, recognised and removed under the
// same PROJ-02/04 rules as the SessionStart and Stop hooks.

// stateEvents are the state events whose group has no matcher; PreToolUse
// is the eighth, with matcher "*" (assertToolStartEntry).
var stateEvents = []string{"UserPromptSubmit", "Notification", "PostToolUse", "StopFailure", "SubagentStop", "SubagentStart",
	"PostToolUseFailure"}

func eventGroups(t *testing.T, m map[string]any, event string) []any {
	t.Helper()
	hooks, _ := m["hooks"].(map[string]any)
	groups, ok := hooks[event].([]any)
	if !ok {
		t.Fatalf("hooks.%s is missing or not an array: %#v", event, m["hooks"])
	}
	return groups
}

func TestWorkbenchSessionStateHookCommand(t *testing.T) {
	got := WorkbenchSessionStateHookCommand("/tmp/Application Support/watchtower", 3)
	if got != "'/tmp/Application Support/watchtower' workbench session-state --workbench 3" {
		t.Fatalf("got %q", got)
	}
}

// assertOneAsyncStateEntry: event holds exactly our group — no matcher (every
// notification type), one async command entry with timeout 5.
func assertOneAsyncStateEntry(t *testing.T, event string, groups []any, cmd string) {
	t.Helper()
	if event == "PostToolUse" {
		groups = withoutOutsideTouchGroup(t, groups, strings.Replace(cmd, " session-state ", " outside-touch ", 1))
	}
	if len(groups) != 1 || countCommand(groups, cmd) != 1 {
		t.Fatalf("expected one %s group running %q, got %#v", event, cmd, groups)
	}
	g := groups[0].(map[string]any)
	if _, ok := g["matcher"]; ok {
		t.Fatalf("%s: our group has no matcher (every notification type): %#v", event, g)
	}
	h := g["hooks"].([]any)[0].(map[string]any)
	if h["async"] != true || h["timeout"] != float64(5) || h["type"] != "command" {
		t.Fatalf("%s: entry %#v, want an async command with timeout 5", event, h)
	}
}

// withoutOutsideTouchGroup checks that PostToolUse holds the outside-bench
// entry (multi-folder workbench §6.7) — alone in its group with the path
// tools' matcher, one synchronous command entry with timeout 5 running cmd
// — and returns the other groups.
func withoutOutsideTouchGroup(t *testing.T, groups []any, cmd string) []any {
	t.Helper()
	var rest []any
	found := 0
	for _, g := range groups {
		gm := g.(map[string]any)
		if countCommand([]any{g}, cmd) == 0 {
			rest = append(rest, g)
			continue
		}
		found++
		hs := gm["hooks"].([]any)
		h := hs[0].(map[string]any)
		if gm["matcher"] != sessionagent.OutsideTouchMatcher || len(hs) != 1 {
			t.Fatalf("PostToolUse: the outside-bench entry sits alone in its matcher group: %#v", gm)
		}
		if _, async := h["async"]; async || h["timeout"] != float64(5) || h["type"] != "command" {
			t.Fatalf("PostToolUse: outside-bench entry %#v, want a synchronous command with timeout 5", h)
		}
	}
	if found != 1 {
		t.Fatalf("expected one PostToolUse group running %q, got %#v", cmd, groups)
	}
	return rest
}

// assertToolStartEntry: PreToolUse holds exactly one group with matcher "*"
// (every tool) running cmd — one async command entry with timeout 5 — and
// cmd in no other group (board #988).
func assertToolStartEntry(t *testing.T, groups []any, cmd string) {
	t.Helper()
	if countCommand(groups, cmd) != 1 {
		t.Fatalf("expected one PreToolUse entry running %q, got %#v", cmd, groups)
	}
	for _, g := range groups {
		gm := g.(map[string]any)
		hs := gm["hooks"].([]any)
		if countCommand([]any{g}, cmd) == 0 {
			continue
		}
		if gm["matcher"] != "*" || len(hs) != 1 {
			t.Fatalf("PreToolUse: our entry sits alone in a \"*\" group: %#v", gm)
		}
		h := hs[0].(map[string]any)
		if h["async"] != true || h["timeout"] != float64(5) || h["type"] != "command" {
			t.Fatalf("PreToolUse: entry %#v, want an async command with timeout 5", h)
		}
	}
}

func TestInstallWorkbenchInstallsTheStateHooks(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	for range 2 {
		if _, err := InstallWorkbench(context.Background(), o); err != nil {
			t.Fatalf("install: %v", err)
		}
	}
	cmd := WorkbenchSessionStateHookCommand(o.Bin, 7)
	m := decodeSettings(t, folder)
	for _, event := range stateEvents {
		assertOneAsyncStateEntry(t, event, eventGroups(t, m, event), cmd)
	}
	// PreToolUse holds the ask tool block's AskUserQuestion group, our "*"
	// state group and the Watchman guard's "*" group side by side.
	preToolUse := eventGroups(t, m, "PreToolUse")
	assertToolStartEntry(t, preToolUse, cmd)
	if len(preToolUse) != 3 || countCommand(preToolUse, WorkbenchAskGuardHookCommand(o.Bin, 7)) != 1 ||
		countCommand(preToolUse, hookSpecs().watchmanGuardSpec.command(o.Bin, 7)) != 1 {
		t.Fatalf("PreToolUse must hold the ask tool block and the state entry: %#v", preToolUse)
	}
	// Stop keeps its one synchronous drift entry, next to the ask guard's
	// prompt hook; the state is written by the drift entry.
	stopGroups := eventGroups(t, m, "Stop")
	stop := stopGroups[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	if _, ok := stop["async"]; ok || len(stopGroups) != 2 || countCommand(stopGroups, WorkbenchStopHookCommand(o.Bin, 7)) != 1 {
		t.Fatalf("the Stop entry must stay one synchronous entry: %#v", stopGroups)
	}
	st, err := StatusWorkbench(context.Background(), o)
	if err != nil || !st.StateHooks {
		t.Fatalf("status after install: %+v err=%v", st, err)
	}
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil || rep.HookChanged {
		t.Fatalf("reinstall: changed=%v err=%v", rep.HookChanged, err)
	}
}

func TestProj04_StateHooksKeepOwnerHooksAndKeys(t *testing.T) {
	folder := fakeRepo(t)
	const owner = `{
  "model": "sonnet",
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "echo owner-prompt", "timeout": 2}]}],
    "Notification": [{"matcher": "permission_prompt", "hooks": [{"type": "command", "command": "say hi", "async": false}], "x-owner": 1.50}],
    "SubagentStop": [{"hooks": [{"type": "command", "command": "echo owner-subagent"}]}],
    "SubagentStart": [{"hooks": [{"type": "command", "command": "echo owner-subagent-start"}]}]
  }
}`
	writeTestFile(t, settingsFile(folder), owner)
	before := decodeSettings(t, folder)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatalf("install: %v", err)
	}
	cmd := WorkbenchSessionStateHookCommand(o.Bin, 7)
	after := decodeSettings(t, folder)
	if after["model"] != "sonnet" {
		t.Fatalf("PROJ-04: the owner's model changed: %#v", after["model"])
	}
	for _, event := range []string{"UserPromptSubmit", "Notification", "SubagentStop", "SubagentStart"} {
		groups := eventGroups(t, after, event)
		ownerGroup := eventGroups(t, before, event)[0]
		if len(groups) != 2 || !reflect.DeepEqual(groups[0], ownerGroup) || countCommand(groups, cmd) != 1 {
			t.Fatalf("PROJ-04: %s must hold the owner's group as it was plus ours, got %#v", event, groups)
		}
	}
	if raw := readTestFile(t, settingsFile(folder)); !strings.Contains(raw, `"x-owner": 1.50`) {
		t.Fatalf("PROJ-04: the owner's number literal changed:\n%s", raw)
	}

	if changed, err := RemoveStateHooks(folder, 7); err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	removed := decodeSettings(t, folder)
	for _, event := range []string{"UserPromptSubmit", "Notification", "SubagentStop", "SubagentStart"} {
		if got := eventGroups(t, removed, event); !reflect.DeepEqual(got, eventGroups(t, before, event)) {
			t.Fatalf("PROJ-04: only our %s entry may go, got %#v", event, got)
		}
	}
	hooks := removed["hooks"].(map[string]any)
	for _, event := range []string{"PostToolUse", "StopFailure", "PostToolUseFailure"} {
		if _, ok := hooks[event]; ok {
			t.Fatalf("an event left empty is dropped: %s in %#v", event, hooks)
		}
	}
}

func TestProj04_MalformedStateEventLeavesTheFileByteIdentical(t *testing.T) {
	for _, event := range append(slices.Clone(stateEvents), "PreToolUse") {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			content := `{"hooks": {"` + event + `": {"hooks": []}}}`
			writeTestFile(t, settingsFile(dir), content)
			_, err := InstallWorkbench(context.Background(), workbenchOpts(dir, newFakeClaude()))
			if !errors.Is(err, ErrMalformedSettings) {
				t.Fatalf("expected ErrMalformedSettings, got %v", err)
			}
			if strings.Count(err.Error(), "malformed") != 1 {
				t.Fatalf("the malformed file must be reported once: %v", err)
			}
			if err := RemoveWorkbench(context.Background(), workbenchOpts(dir, newFakeClaude())); strings.Count(err.Error(), "malformed") != 1 {
				t.Fatalf("the removal reports the malformed file once: %v", err)
			}
			if _, err := StatusWorkbench(context.Background(), workbenchOpts(dir, newFakeClaude())); strings.Count(err.Error(), "malformed") != 1 {
				t.Fatalf("the status reports the malformed file once: %v", err)
			}
			if got := readTestFile(t, settingsFile(dir)); got != content {
				t.Fatalf("PROJ-04: a malformed file must be left byte-identical, got %s", got)
			}
			if _, err := InstallSessionStartHook(dir, testHookCmd, 7); !errors.Is(err, ErrMalformedSettings) {
				t.Fatalf("a malformed hooks.%s refuses the SessionStart install too: %v", event, err)
			}
		})
	}
}

func TestStatusWorkbench_StateHooksFalseWithOneMissing(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatalf("install: %v", err)
	}
	for _, spec := range hookSpecs().stateHookSpecs {
		t.Run(spec.event, func(t *testing.T) {
			if changed, err := removeHook(folder, spec, 7); err != nil || !changed {
				t.Fatalf("remove %s: changed=%v err=%v", spec.event, changed, err)
			}
			st, err := StatusWorkbench(context.Background(), o)
			if err != nil || st.StateHooks || !st.Hook || !st.StopHook {
				t.Fatalf("status with %s missing: %+v err=%v", spec.event, st, err)
			}
			rep, err := InstallWorkbench(context.Background(), o)
			if err != nil || !rep.HookChanged {
				t.Fatalf("the repair re-adds %s: changed=%v err=%v", spec.event, rep.HookChanged, err)
			}
		})
	}
}

// Boards #411, #543, #988: the SubagentStop, SubagentStart and
// PostToolUseFailure entries join the four older ones — async, timeout 5, no
// matcher, the same command line —, PreToolUse the same in a "*" group, and
// a second install changes nothing.
func TestInstallStateHooksAddsSubagentStopAndStart(t *testing.T) {
	dir := t.TempDir()
	changed, err := InstallStateHooks(dir, "/usr/local/bin/watchtower", 7)
	if err != nil || !changed {
		t.Fatalf("install: changed=%v err=%v", changed, err)
	}
	cmd := WorkbenchSessionStateHookCommand("/usr/local/bin/watchtower", 7)
	m := decodeSettings(t, dir)
	// Eight state events plus the permission-wait hook (#517).
	if hooks := m["hooks"].(map[string]any); len(hooks) != 9 {
		t.Fatalf("expected eight state events and PermissionRequest, got %#v", hooks)
	}
	for _, event := range stateEvents {
		assertOneAsyncStateEntry(t, event, eventGroups(t, m, event), cmd)
	}
	assertToolStartEntry(t, eventGroups(t, m, "PreToolUse"), cmd)
	before := readTestFile(t, settingsFile(dir))
	if changed, err := InstallStateHooks(dir, "/usr/local/bin/watchtower", 7); err != nil || changed {
		t.Fatalf("reinstall: changed=%v err=%v", changed, err)
	}
	if got := readTestFile(t, settingsFile(dir)); got != before {
		t.Fatalf("a second install must leave the file as it was:\n%s", got)
	}
}

// Boards #411, #543, #988: HasStateHooks (the status's state_hooks) needs
// all eight entries, so a folder installed before SubagentStop,
// SubagentStart, PreToolUse or PostToolUseFailure reads "missing" and the
// Desktop offers Repair; HasCoreStateHooks (what gates the Stop's state
// write and the run mark) needs only the four older ones, so that folder
// keeps its "waiting" until the repair.
func TestHasStateHooksNeedsAllEightCoreNeedsFour(t *testing.T) {
	for _, tc := range []struct {
		name       string
		drop       []string
		full, core bool
	}{
		{"all eight", nil, true, true},
		{"the six of 2026-10-11", []string{"PreToolUse", "PostToolUseFailure"}, false, true},
		{"without the tool start", []string{"PreToolUse"}, false, true},
		{"the five of 2026-10-10", []string{"SubagentStart"}, false, true},
		{"the four older entries", []string{"SubagentStop", "SubagentStart"}, false, true},
		{"the older entries without PostToolUse", []string{"SubagentStop", "SubagentStart", "PostToolUse"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := InstallStateHooks(dir, "watchtower", 7); err != nil {
				t.Fatalf("install: %v", err)
			}
			for _, spec := range hookSpecs().stateHookSpecs {
				if slices.Contains(tc.drop, spec.event) {
					if changed, err := removeHook(dir, spec, 7); err != nil || !changed {
						t.Fatalf("remove %s: changed=%v err=%v", spec.event, changed, err)
					}
				}
			}
			full, err := HasStateHooks(dir, 7)
			if err != nil || full != tc.full {
				t.Fatalf("HasStateHooks = %v err=%v, want %v", full, err, tc.full)
			}
			core, err := HasCoreStateHooks(dir, 7)
			if err != nil || core != tc.core {
				t.Fatalf("HasCoreStateHooks = %v err=%v, want %v", core, err, tc.core)
			}
		})
	}
}

// The state hooks have no pre-rename spelling: the empty legacy suffix must
// match nothing — not " " + "" + " 7", not a bare binary.
func TestLooksLikeOurHook_StateHookHasNoLegacyForm(t *testing.T) {
	spec := hookSpecs().stateHookSpecs[0]
	for _, cmd := range []string{
		"/usr/local/bin/watchtower  7",
		"watchtower  7",
		"/usr/local/bin/watchtower",
		"'/tmp/acme bin/watchtower' project session-state --project 7",
	} {
		if looksLikeOurHook(cmd, spec, 7) || looksLikeLegacyHook(cmd, spec, 7) {
			t.Fatalf("%q must not be recognised as our state hook", cmd)
		}
	}
	if !looksLikeOurHook("/usr/local/bin/watchtower workbench session-state --workbench 7", spec, 7) {
		t.Fatal("the current command must be ours")
	}
	if looksLikeOurHook("/usr/local/bin/watchtower workbench session-state --workbench 8", spec, 7) {
		t.Fatal("another workbench's entry is not ours")
	}
}

// The permission-wait hook (#517) is installed next to the state hooks but is
// not one of them: a synchronous PermissionRequest hook with matcher "*".
func TestInstallWorkbenchInstallsThePermissionWaitHook(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	for range 2 {
		if _, err := InstallWorkbench(context.Background(), o); err != nil {
			t.Fatalf("install: %v", err)
		}
	}
	groups := eventGroups(t, decodeSettings(t, folder), "PermissionRequest")
	cmd := ShellQuote(o.Bin) + " workbench permission-wait --workbench 7"
	if len(groups) != 1 || countCommand(groups, cmd) != 1 {
		t.Fatalf("expected one PermissionRequest group running %q, got %#v", cmd, groups)
	}
	g := groups[0].(map[string]any)
	h := g["hooks"].([]any)[0].(map[string]any)
	if g["matcher"] != "*" || h["timeout"] != float64(86400) || h["type"] != "command" {
		t.Fatalf("group %#v, want matcher * and timeout 86400", g)
	}
	if _, ok := h["async"]; ok {
		t.Fatalf("the permission-wait hook must be synchronous: %#v", h)
	}
	if changed, err := RemoveStateHooks(folder, 7); err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	if hooks, _ := decodeSettings(t, folder)["hooks"].(map[string]any); hooks["PermissionRequest"] != nil {
		t.Fatalf("PermissionRequest must be gone after remove: %#v", hooks)
	}
}

// Review (test gap 4): the Repair every existing folder runs. A folder
// installed before board #988 — the six state hooks of 2026-10-11 beside the
// ask tool block's AskUserQuestion group — gains PostToolUseFailure and a
// separate "*" PreToolUse group after the ask block's, which stays as it
// was; state_hooks then reads true.
func TestInstallStateHooksRepairsASixHookFolder(t *testing.T) {
	folder := fakeRepo(t)
	o := workbenchOpts(folder, newFakeClaude())
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatalf("install: %v", err)
	}
	for _, spec := range hookSpecs().stateHookSpecs {
		if spec.event == "PreToolUse" || spec.event == "PostToolUseFailure" {
			if changed, err := removeHook(folder, spec, 7); err != nil || !changed {
				t.Fatalf("remove %s: changed=%v err=%v", spec.event, changed, err)
			}
		}
	}
	if full, err := HasStateHooks(folder, 7); err != nil || full {
		t.Fatalf("the six-hook folder reads complete: %v err=%v", full, err)
	}
	// The Watchman guard's "*" group (installed with the ask guard) follows.
	beforePre := eventGroups(t, decodeSettings(t, folder), "PreToolUse")
	if len(beforePre) != 2 || beforePre[0].(map[string]any)["matcher"] != "AskUserQuestion" {
		t.Fatalf("expected the ask block's group first and the Watchman guard's: %#v", beforePre)
	}

	changed, err := InstallStateHooks(folder, o.Bin, 7)
	if err != nil || !changed {
		t.Fatalf("repair: changed=%v err=%v", changed, err)
	}
	cmd := WorkbenchSessionStateHookCommand(o.Bin, 7)
	m := decodeSettings(t, folder)
	assertOneAsyncStateEntry(t, "PostToolUseFailure", eventGroups(t, m, "PostToolUseFailure"), cmd)
	pre := eventGroups(t, m, "PreToolUse")
	if len(pre) != 3 || !reflect.DeepEqual(pre[0], beforePre[0]) {
		t.Fatalf("the ask block's group must stay first and as it was: %#v", pre)
	}
	assertToolStartEntry(t, pre, cmd)
	if countCommand(pre[:1], cmd) != 0 {
		t.Fatalf("the state command joined the AskUserQuestion group: %#v", pre[0])
	}
	if full, err := HasStateHooks(folder, 7); err != nil || !full {
		t.Fatalf("after the repair: HasStateHooks = %v err=%v", full, err)
	}
}

// InstalledWorkbenchIDs reads which workbench a folder is installed for: a
// merged bench's folder still names the old id until it is reinstalled
// (spec 2026-11-18 §6.13, the launch backstop).
func TestInstalledWorkbenchIDs(t *testing.T) {
	dir := t.TempDir()
	if ids, err := InstalledWorkbenchIDs(dir); err != nil || len(ids) != 0 {
		t.Fatalf("no settings: ids=%v err=%v", ids, err)
	}
	if _, err := InstallStateHooks(dir, "/Applications/Watch Tower/watchtower", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallStateHooks(dir, "watchtower", 12); err != nil {
		t.Fatal(err)
	}
	ids, err := InstalledWorkbenchIDs(dir)
	if err != nil || !slices.Equal(ids, []int64{7, 12}) {
		t.Fatalf("ids=%v err=%v, want [7 12]", ids, err)
	}
	if _, err := RemoveStateHooks(dir, 7); err != nil {
		t.Fatal(err)
	}
	if ids, err := InstalledWorkbenchIDs(dir); err != nil || !slices.Equal(ids, []int64{12}) {
		t.Fatalf("after removing 7: ids=%v err=%v", ids, err)
	}
}

// A folder whose entries carry the generic hook form (`workbench hook
// --agent claude <event> --workbench N`, spec 2026-12-13-harness-modules
// P3) counts as installed, names its workbench, is repaired without a
// duplicate entry and is removed like the per-verb lines.
func TestStateHooksRecogniseTheGenericForm(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallStateHooks(dir, "watchtower", 7); err != nil {
		t.Fatal(err)
	}
	file := settingsFile(dir)
	text := readTestFile(t, file)
	for _, spec := range hookSpecs().installedStateSpecs {
		text = strings.ReplaceAll(text, `"watchtower`+spec.suffix(7)+`"`, `"watchtower`+spec.genericSuffix(7)+`"`)
	}
	if strings.Contains(text, " workbench session-state ") || !strings.Contains(text, " workbench hook --agent claude session-state --workbench 7") {
		t.Fatalf("the fixture still holds a per-verb line or lacks the generic one:\n%s", text)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	if core, err := HasCoreStateHooks(dir, 7); err != nil || !core {
		t.Fatalf("HasCoreStateHooks = %v err=%v over generic entries", core, err)
	}
	if full, err := HasStateHooks(dir, 7); err != nil || !full {
		t.Fatalf("HasStateHooks = %v err=%v over generic entries", full, err)
	}
	if core, err := HasCoreStateHooks(dir, 8); err != nil || core {
		t.Fatalf("workbench 8's hooks read as installed: %v err=%v", core, err)
	}
	if ids, err := InstalledWorkbenchIDs(dir); err != nil || !slices.Equal(ids, []int64{7}) {
		t.Fatalf("InstalledWorkbenchIDs = %v err=%v, want [7]", ids, err)
	}

	// A repair keeps one entry per spec: the generic line is ours, so it is
	// rewritten in place, never doubled.
	if _, err := InstallStateHooks(dir, "watchtower", 7); err != nil {
		t.Fatal(err)
	}
	m := decodeSettings(t, dir)
	for _, spec := range hookSpecs().installedStateSpecs {
		var ours []string
		for _, g := range eventGroups(t, m, spec.event) {
			_, hs, _ := GroupHooks(g)
			for _, h := range hs {
				if isOurHook(h, spec, 7) {
					cmd, _ := HookCommand(h)
					ours = append(ours, cmd)
				}
			}
		}
		if want := []string{"watchtower" + spec.suffix(7)}; !slices.Equal(ours, want) {
			t.Errorf("%s (%s): our entries after the repair = %q, want the per-verb line %q",
				spec.event, spec.subcommand, ours, want)
		}
	}

	if _, err := RemoveStateHooks(dir, 7); err != nil {
		t.Fatal(err)
	}
	if ids, err := InstalledWorkbenchIDs(dir); err != nil || len(ids) != 0 {
		t.Fatalf("after the removal: ids=%v err=%v", ids, err)
	}
}

// Every Claude hook the install owns has a generic form, and
// OwnedHookSuffixes lists it.
func TestOwnedHookSuffixesListTheGenericForm(t *testing.T) {
	got := OwnedHookSuffixes(3)
	for _, spec := range hookSpecs().ownedHookSpecs {
		if spec.genericEvent == "" {
			t.Errorf("%s %s maps no generic event", spec.event, spec.subcommand)
		}
		if !slices.Contains(got, spec.genericSuffix(3)) {
			t.Errorf("OwnedHookSuffixes lacks %q", spec.genericSuffix(3))
		}
	}
	if !slices.Contains(got, " workbench hook --agent claude ask-guard-stop --workbench 3") {
		t.Errorf("OwnedHookSuffixes lacks the ask guard's generic line: %q", got)
	}
}

// Only the binary may precede our command tail — one single-quoted word, or
// bare with no quote or shell operator: an owner's wrapper
// around our command is the owner's (PROJ-04) — a repair adds ours beside
// it and a removal leaves it.
func TestHookRecognitionNeedsOneBinaryToken(t *testing.T) {
	spec := hookSpecs().coreStateHookSpecs[0]
	for _, c := range []struct {
		cmd  string
		ours bool
	}{
		{"watchtower" + spec.suffix(7), true},
		{"/usr/local/bin/watchtower" + spec.suffix(7), true},
		{"'/tmp/Application Support/watchtower'" + spec.suffix(7), true},
		{`'/tmp/it'\''s/watchtower'` + spec.suffix(7), true},
		{"./bin/watchtower" + spec.genericSuffix(7), true},
		{"/tmp/acme bin/watchtower" + spec.suffix(7), true}, // PROJ-04's fixtures' bare form
		{"echo ready && ./bin/watchtower" + spec.suffix(7), false},
		{"echo ready && ./bin/watchtower" + spec.genericSuffix(7), false},
		{"cd /tmp; watchtower" + spec.suffix(7), false},
		{"true | watchtower" + spec.suffix(7), false},
		{"'/tmp/a b/watchtower' && 'x/watchtower'" + spec.suffix(7), false},
		{"'/usr/local/bin/watchtower'" + spec.suffix(7), true}, // hand-quoted safe path
		{"'/usr/local/bin/watchtower'" + spec.genericSuffix(7), true},
		{"'a' && '/x/watchtower'" + spec.suffix(7), false},
		{"'a'; '/x/watchtower'" + spec.suffix(7), false},
		{"'a''/x/watchtower'" + spec.suffix(7), false},
		{"'/x/watchtower' ''" + spec.suffix(7), false},
		{"'/x/not-watchtower'" + spec.suffix(7), false},
	} {
		if got := looksLikeOurHook(c.cmd, spec, 7); got != c.ours {
			t.Errorf("looksLikeOurHook(%q) = %v, want %v", c.cmd, got, c.ours)
		}
	}

	dir := t.TempDir()
	wrapper := "echo ready && ./bin/watchtower" + spec.genericSuffix(7)
	writeTestFile(t, settingsFile(dir), `{"hooks":{"`+spec.event+`":[{"hooks":[{"type":"command","command":"`+wrapper+`"}]}]}}`)
	if _, err := InstallStateHooks(dir, "watchtower", 7); err != nil {
		t.Fatal(err)
	}
	groups := eventGroups(t, decodeSettings(t, dir), spec.event)
	if countCommand(groups, wrapper) != 1 || countCommand(groups, "watchtower"+spec.suffix(7)) != 1 {
		t.Fatalf("the repair must keep the wrapper and add ours beside it: %#v", groups)
	}
	if _, err := RemoveStateHooks(dir, 7); err != nil {
		t.Fatal(err)
	}
	groups = eventGroups(t, decodeSettings(t, dir), spec.event)
	if countCommand(groups, wrapper) != 1 || countCommand(groups, "watchtower"+spec.suffix(7)) != 0 {
		t.Fatalf("the removal must take ours and leave the wrapper: %#v", groups)
	}
}

// A hand-quoted safe binary path is ours: status sees it, a repair adds no
// second entry, and a removal takes it.
func TestHookRecognitionTakesAHandQuotedBinary(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallStateHooks(dir, "/usr/local/bin/watchtower", 7); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(settingsFile(dir))
	if err != nil {
		t.Fatal(err)
	}
	quoted := strings.ReplaceAll(string(raw), `"/usr/local/bin/watchtower workbench`, `"'/usr/local/bin/watchtower' workbench`)
	if quoted == string(raw) {
		t.Fatal("no command to hand-quote")
	}
	writeTestFile(t, settingsFile(dir), quoted)
	if ok, err := HasStateHooks(dir, 7); err != nil || !ok {
		t.Fatalf("HasStateHooks = %v, %v; want true", ok, err)
	}
	if _, err := InstallStateHooks(dir, "/usr/local/bin/watchtower", 7); err != nil {
		t.Fatal(err)
	}
	for _, spec := range hookSpecs().stateHookSpecs {
		n := 0
		for _, g := range eventGroups(t, decodeSettings(t, dir), spec.event) {
			for _, h := range g.(map[string]any)["hooks"].([]any) {
				if cmd, _ := HookCommand(h); looksLikeOurHook(cmd, spec, 7) {
					n++
				}
			}
		}
		if n != 1 {
			t.Fatalf("%s: %d of our entries after the repair, want 1", spec.event, n)
		}
	}
	if _, err := RemoveStateHooks(dir, 7); err != nil {
		t.Fatal(err)
	}
	// The file held only our entries, so removing them all removes it.
	if _, err := os.Stat(settingsFile(dir)); !os.IsNotExist(err) {
		t.Fatalf("the removal must take every hand-quoted entry: stat = %v", err)
	}
}
