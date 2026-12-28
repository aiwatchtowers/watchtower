package automations_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dop251/goja"

	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/harness/claude"
)

const shellWorkbenchID = 7

// shellCase is one shell() run on a workbench automation (personal: a
// personal one).
type shellCase struct {
	perms    []string
	personal bool
	dryRun   bool
	shell    automations.ShellRunner // nil = none configured
	wb       automations.WorkbenchResolver
}

// shellFolder is a fresh, symlink-resolved workbench folder.
func shellFolder(t *testing.T) string {
	t.Helper()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return folder
}

// realShell records each command and runs it with the process runner.
func realShell() *automationstest.FakeShell {
	return &automationstest.FakeShell{Next: automations.NewProcessShellRunner()}
}

func folderWB(folder string) *automationstest.FakeWorkbench {
	return &automationstest.FakeWorkbench{Info: automations.WorkbenchInfo{ID: shellWorkbenchID, Folder: folder, DefaultAgent: "claude"}}
}

func runShell(t *testing.T, script string, c shellCase) sdkRun {
	t.Helper()
	clock := automationstest.NewFakeClock(time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC))
	b := automations.Backends{Generator: &automationstest.FakeGenerator{}, Registry: fakeTools(), Clock: clock}
	if c.shell != nil {
		b.Shell = c.shell
	}
	if c.wb != nil {
		b.Workbench = c.wb
	}
	scope := automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: shellWorkbenchID}
	a := &db.Automation{ID: 3, Slug: "acme", Scope: "workbench", ProjectID: shellWorkbenchID}
	if c.personal {
		scope = automations.Scope{Kind: automations.ScopePersonal}
		a = &db.Automation{ID: 3, Slug: "acme", Scope: "personal"}
	}
	m, err := automations.ParseManifest(c.perms, nil, scope)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	env := &automations.Env{
		Ctx:        context.Background(),
		Run:        &db.AutomationRun{ID: 42, AutomationID: 3},
		Automation: a,
		Recipe:     &automations.Recipe{Script: script, ScriptLine: 10, Scope: scope},
		Manifest:   m,
		DryRun:     c.dryRun,
		Journal:    automations.NewMemoryJournal(),
		Meter:      automations.NewMeter(automations.Budget{Tokens: 50000, Minutes: 5}, clock),
		Buffer:     automations.NewCommitBuffer(nil),
	}
	sb, err := automations.NewSandbox(env, automations.DefaultModules(b))
	if err != nil {
		t.Fatalf("NewSandbox: %v", err)
	}
	out, err := sb.Run()
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return sdkRun{env: env, out: out}
}

func TestAuto13_ShellExactCommandInWorkbenchFolder(t *testing.T) {
	folder := shellFolder(t)
	sh := realShell()
	r := runShell(t, `
		const out = [shell("pwd").stdout];
		for (const c of ["pwd ", " pwd", "pwd && id"]) {
			try { shell(c); out.push("ran") } catch (e) { out.push(e.name + "|" + e.needed) }
		}
		return out`, shellCase{perms: []string{`shell:"pwd"`}, shell: sh, wb: folderWB(folder)})
	want := []any{folder + "\n", `PermissionDenied|shell:"pwd "`, `PermissionDenied|shell:" pwd"`, `PermissionDenied|shell:"pwd && id"`}
	if !reflect.DeepEqual(r.out, want) {
		t.Fatalf("script returned %#v; want %#v", r.out, want)
	}
	calls := sh.Calls()
	if len(calls) != 1 || calls[0].Cmd != "pwd" || calls[0].Dir != folder {
		t.Fatalf("shell calls = %+v; want only pwd in %s", calls, folder)
	}
	steps := r.env.Journal.Steps()
	if got := stepStatuses(steps); !slices.Equal(got, []string{"shell:ok", "shell:denied", "shell:denied", "shell:denied"}) {
		t.Fatalf("steps = %v", got)
	}
	if steps[0].Permission != `shell:"pwd"` {
		t.Fatalf("permission = %q; want the admitting entry", steps[0].Permission)
	}
}

func TestAuto13_ShellRefusedInPersonalRecipe(t *testing.T) {
	text := "---\nname: Personal shell\ntrigger:\n  manual: true\npermissions:\n  - 'shell:\"x\"'\n---\nRuns x.\n\n```js\nshell(\"x\")\n```\n"
	if _, err := automations.ParseRecipe("personal-shell", []byte(text), automations.Scope{Kind: automations.ScopePersonal}); err == nil {
		t.Fatal("a personal recipe holding shell:\"x\" parsed")
	}
	sh := &automationstest.FakeShell{}
	r := runShell(t, `try { shell("x"); return "ran" } catch (e) { return e.name }`,
		shellCase{personal: true, shell: sh, wb: folderWB(shellFolder(t))})
	if r.out != "PermissionDenied" {
		t.Fatalf("script returned %#v; want PermissionDenied", r.out)
	}
	if n := len(sh.Calls()); n != 0 {
		t.Fatalf("shell calls = %d; want 0", n)
	}
}

// The folder does not exist: had it been stat'ed, the call would have
// failed as missing rather than protected.
func TestShell_RefusedInProtectedFolder(t *testing.T) {
	sh := &automationstest.FakeShell{}
	wb := &automationstest.FakeWorkbench{Info: automations.WorkbenchInfo{ID: shellWorkbenchID,
		Folder: filepath.Join(t.TempDir(), "absent"), Protected: true}}
	r := runShell(t, `try { shell("pwd"); return "ran" } catch (e) { return e.name + "|" + e.message }`,
		shellCase{perms: []string{`shell:"pwd"`}, shell: sh, wb: wb})
	if want := "NotAvailable|this workbench is in a protected folder; use session() or move the folder"; r.out != want {
		t.Fatalf("script returned %#v; want %q", r.out, want)
	}
	if n := len(sh.Calls()); n != 0 {
		t.Fatalf("shell calls = %d; want 0", n)
	}
	if n := wb.CallCount(); n != 1 {
		t.Fatalf("resolver calls = %d; want 1", n)
	}
}

// A stored folder whose folder or ANCESTOR was later replaced by a link is
// refused before anything is stat'ed or run: the link could lead into a
// privacy-protected folder.
func TestShell_RefusedWhenTheFolderPathHasALink(t *testing.T) {
	root := shellFolder(t)
	target := shellFolder(t)
	if err := os.MkdirAll(filepath.Join(target, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "parent")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, "folder")); err != nil {
		t.Fatal(err)
	}
	for name, folder := range map[string]string{
		"folder":   filepath.Join(root, "folder"),
		"ancestor": filepath.Join(root, "parent", "repo"),
	} {
		t.Run(name, func(t *testing.T) {
			sh := realShell()
			r := runShell(t, `try { shell("pwd"); return "ran" } catch (e) { return e.name + "|" + e.message }`,
				shellCase{perms: []string{`shell:"pwd"`}, shell: sh, wb: folderWB(folder)})
			if want := "NotAvailable|the workbench folder path contains a symlink; rebind the workbench to its real folder"; r.out != want {
				t.Fatalf("script returned %#v; want %q", r.out, want)
			}
			if n := len(sh.Calls()); n != 0 {
				t.Fatalf("shell calls = %d; want 0 (no process)", n)
			}
		})
	}
}

func TestShell_NotAvailable(t *testing.T) {
	folder := shellFolder(t)
	missing := &automationstest.FakeWorkbench{Info: automations.WorkbenchInfo{ID: shellWorkbenchID, Folder: filepath.Join(folder, "absent")}}
	gone := &automationstest.FakeWorkbench{Err: fmt.Errorf("reading: %w", db.ErrWorkbenchNotFound)}
	for name, tc := range map[string]struct {
		c    shellCase
		want string
	}{
		"folder missing": {shellCase{shell: &automationstest.FakeShell{}, wb: missing}, "the workbench folder is missing"},
		"workbench gone": {shellCase{shell: &automationstest.FakeShell{}, wb: gone}, "the workbench no longer exists"},
		"no runner":      {shellCase{wb: folderWB(folder)}, "no shell runner is configured"},
		"no resolver":    {shellCase{shell: &automationstest.FakeShell{}}, "no workbench resolver is configured"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.c.perms = []string{`shell:"pwd"`}
			r := runShell(t, `try { shell("pwd"); return "ran" } catch (e) { return e.name + "|" + e.message }`, tc.c)
			if want := "NotAvailable|" + tc.want; r.out != want {
				t.Fatalf("script returned %#v; want %q", r.out, want)
			}
			if fs, ok := tc.c.shell.(*automationstest.FakeShell); ok && len(fs.Calls()) != 0 {
				t.Fatalf("shell calls = %d; want 0", len(fs.Calls()))
			}
		})
	}
}

func TestShell_ValidationError(t *testing.T) {
	sh := &automationstest.FakeShell{}
	r := runShell(t, `const out = [];
		for (const c of [undefined, "", 3]) { try { shell(c); out.push("ran") } catch (e) { out.push(e.name) } }
		return out`, shellCase{perms: []string{`shell:"pwd"`}, shell: sh, wb: folderWB(shellFolder(t))})
	if want := []any{"ValidationError", "ValidationError", "ValidationError"}; !reflect.DeepEqual(r.out, want) {
		t.Fatalf("script returned %#v; want %#v", r.out, want)
	}
	if n := len(sh.Calls()); n != 0 {
		t.Fatalf("shell calls = %d; want 0", n)
	}
}

// shellAddedByShell is what /bin/sh itself puts in a child's environment.
var shellAddedByShell = []string{"PWD", "SHLVL", "_", "OLDPWD"}

func TestShell_EnvHasRunMarkerAndNoSecrets(t *testing.T) {
	t.Setenv("SLACK_TOKEN", "x")
	t.Setenv("WATCHTOWER_TERMINAL_SESSION_ID", "5")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANG", "en_US.UTF-8")
	t.Setenv("USER", "acme")
	folder := shellFolder(t)
	sh := realShell()
	r := runShell(t, `return shell("env").stdout`, shellCase{perms: []string{`shell:"env"`}, shell: sh, wb: folderWB(folder)})
	want := []string{"PATH=" + claude.RichPATH(), "HOME=" + os.Getenv("HOME"), "LANG=en_US.UTF-8", "USER=acme",
		"WATCHTOWER_AUTOMATION_RUN_ID=42"}
	if calls := sh.Calls(); len(calls) != 1 || !slices.Equal(calls[0].Env, want) {
		t.Fatalf("command env = %+v; want %q", calls, want)
	}
	// The rich PATH, not launchd's minimal one: Homebrew's gh and make resolve.
	if !slices.Contains(filepath.SplitList(claude.RichPATH()), "/opt/homebrew/bin") {
		t.Fatalf("PATH %q lacks /opt/homebrew/bin", claude.RichPATH())
	}
	got := envLines(t, r.out)
	for _, kv := range want {
		k, v, _ := strings.Cut(kv, "=")
		if got[k] != v {
			t.Fatalf("child %s = %q; want %q (env %v)", k, got[k], v, got)
		}
	}
	for k := range got {
		if !slices.Contains(shellAddedByShell, k) && !slices.ContainsFunc(want, func(kv string) bool { return strings.HasPrefix(kv, k+"=") }) {
			t.Fatalf("child env has %s; want only %q plus %q", k, want, shellAddedByShell)
		}
	}

	// An unset variable is left out, never passed empty.
	if err := os.Unsetenv("LANG"); err != nil {
		t.Fatal(err)
	}
	sh = realShell()
	r = runShell(t, `return shell("env").stdout`, shellCase{perms: []string{`shell:"env"`}, shell: sh, wb: folderWB(folder)})
	if _, has := envLines(t, r.out)["LANG"]; has || slices.ContainsFunc(sh.Calls()[0].Env, func(kv string) bool { return strings.HasPrefix(kv, "LANG=") }) {
		t.Fatalf("an unset LANG reached the child: %v", sh.Calls()[0].Env)
	}
}

// BGAI-01 (#1886): a shell() child of a background run carries the run's
// origin after the run marker. The admitted mark passes only from a recipe
// that grants AI (its background run was admitted under consent); a
// shell-only recipe is claimed while paused too, so its child is background
// and not admitted. An owner run's child carries none (the marker's trigger
// tells it).
func TestShellEnv_CarriesOrigin(t *testing.T) {
	run := &db.AutomationRun{ID: 42}
	scope := automations.Scope{Kind: automations.ScopeWorkbench, WorkbenchID: shellWorkbenchID}
	manifest := func(perms ...string) *automations.Manifest {
		m, err := automations.ParseManifest(perms, nil, scope)
		if err != nil {
			t.Fatalf("ParseManifest: %v", err)
		}
		return m
	}
	admitted := aiconsent.WithAdmitted(context.Background(), "run:42")

	got := automations.ShellEnv(&automations.Env{Ctx: admitted, Run: run, Manifest: manifest(`shell:"env"`, "llm:light")})
	want := []string{"WATCHTOWER_AUTOMATION_RUN_ID=42", "WATCHTOWER_AI_ORIGIN=background", "WATCHTOWER_AI_ADMITTED=run:42"}
	if tail := got[len(got)-3:]; !slices.Equal(tail, want) {
		t.Fatalf("AI recipe: env tail = %q; want %q", tail, want)
	}

	got = automations.ShellEnv(&automations.Env{Ctx: admitted, Run: run, Manifest: manifest(`shell:"env"`)})
	want = []string{"WATCHTOWER_AUTOMATION_RUN_ID=42", "WATCHTOWER_AI_ORIGIN=background"}
	if tail := got[len(got)-2:]; !slices.Equal(tail, want) {
		t.Fatalf("shell-only recipe: env tail = %q; want %q", tail, want)
	}
	if slices.ContainsFunc(got, func(kv string) bool { return strings.HasPrefix(kv, "WATCHTOWER_AI_ADMITTED=") }) {
		t.Fatalf("a shell-only recipe's child is admitted: %q", got)
	}

	owner := automations.ShellEnv(&automations.Env{Ctx: aiconsent.WithOwnerStarted(context.Background()), Run: run, Manifest: manifest(`shell:"env"`)})
	if slices.ContainsFunc(owner, func(kv string) bool { return strings.HasPrefix(kv, "WATCHTOWER_AI_") }) {
		t.Fatalf("an owner run's shell env carries an origin: %q", owner)
	}
}

func envLines(t *testing.T, out any) map[string]string {
	t.Helper()
	s, ok := out.(string)
	if !ok {
		t.Fatalf("env output = %#v", out)
	}
	m := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		k, v, _ := strings.Cut(line, "=")
		m[k] = v
	}
	return m
}

func TestShell_NonZeroExitIsAResult(t *testing.T) {
	r := runShell(t, `const r = shell("exit 3"); return r.exit_code + "|" + r.stdout + "|" + (r.truncated === undefined)`,
		shellCase{perms: []string{`shell:"exit 3"`}, shell: realShell(), wb: folderWB(shellFolder(t))})
	if r.out != "3||true" {
		t.Fatalf("script returned %#v; want 3||true", r.out)
	}
	if steps := r.env.Journal.Steps(); len(steps) != 1 || steps[0].Status != automations.StepOK || steps[0].ResultSummary != `{"exit_code":3}` {
		t.Fatalf("steps = %+v; want one ok step summarising the exit code", steps)
	}
}

func TestShell_DryRunStartsNoProcess(t *testing.T) {
	sh := &automationstest.FakeShell{}
	r := runShell(t, `return shell("make release").status`,
		shellCase{perms: []string{`shell:"make release"`}, dryRun: true, shell: sh, wb: folderWB(shellFolder(t))})
	if r.out != automations.StepDryRun {
		t.Fatalf("script returned %#v; want dry_run", r.out)
	}
	if n := len(sh.Calls()); n != 0 {
		t.Fatalf("shell calls = %d; want 0", n)
	}
	if got := stepStatuses(r.env.Journal.Steps()); !slices.Equal(got, []string{"shell:dry_run"}) {
		t.Fatalf("steps = %v", got)
	}
}

func TestShell_OutputTailCappedAt256KiB(t *testing.T) {
	const cmd = `head -c 307200 /dev/zero | tr '\000' x; printf END; printf err >&2`
	folder := shellFolder(t)
	res, err := automations.NewProcessShellRunner().Run(context.Background(),
		automations.ShellCommand{Cmd: cmd, Dir: folder, Env: []string{"PATH=" + os.Getenv("PATH")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != automations.MaxShellStreamBytes || !strings.HasSuffix(res.Stdout, "xEND") || !res.StdoutTruncated {
		t.Fatalf("stdout = %d bytes (truncated %v); want the last %d", len(res.Stdout), res.StdoutTruncated, automations.MaxShellStreamBytes)
	}
	if res.Stderr != "err" || res.StderrTruncated {
		t.Fatalf("stderr = %q (truncated %v); want err, whole", res.Stderr, res.StderrTruncated)
	}
	r := runShell(t, fmt.Sprintf(`const r = shell(%q); return r.truncated + "|" + r.stdout.endsWith("xEND") + "|" + r.stderr`, cmd),
		shellCase{perms: []string{`shell:` + strconv.Quote(cmd)}, shell: realShell(), wb: folderWB(folder)})
	if r.out != "true|true|err" {
		t.Fatalf("script returned %#v", r.out)
	}
}

func checkBothStreamTails(t *testing.T, out map[string]any, _ []byte) {
	t.Helper()
	so, se := out["stdout"].(string), out["stderr"].(string)
	if !strings.HasSuffix(so, "\nline 29999\n") || !strings.HasSuffix(se, "\nerr 29999\n") {
		t.Fatalf("streams are not tails: stdout …%q, stderr …%q", so[len(so)-20:], se[len(se)-20:])
	}
	if len(so) < 110<<10 || len(se) < 110<<10 { // each newline escapes to two bytes
		t.Fatalf("stdout %d / stderr %d bytes; want each about half the room", len(so), len(se))
	}
}

func checkShortStderrWhole(t *testing.T, out map[string]any, raw []byte) {
	t.Helper()
	if se := out["stderr"].(string); len(se) != 10240 {
		t.Fatalf("stderr = %d bytes; want 10240, whole", len(se))
	}
	if len(raw) < automations.MaxSDKResultBytes-64 {
		t.Fatalf("result = %d bytes; want stdout to fill the remaining room", len(raw))
	}
}

func TestShell_OversizedOutputTruncatedNeverFails(t *testing.T) {
	lines := func(prefix string) string {
		return `awk 'BEGIN{for(i=0;i<30000;i++)print "` + prefix + ` " i}'`
	}
	for _, tc := range []struct {
		name, cmd string
		exit      float64
		check     func(t *testing.T, out map[string]any, raw []byte)
		cut       []string
	}{
		{name: "both streams", cmd: lines("line") + "; " + lines("err") + " >&2; exit 4", exit: 4, cut: []string{"stdout", "stderr"},
			check: checkBothStreamTails},
		{name: "short stderr kept whole", cmd: `head -c 10240 /dev/zero | tr '\000' e >&2; head -c 409600 /dev/zero | tr '\000' o`, cut: []string{"stdout"},
			check: checkShortStderrWhole},
		{name: "control characters", cmd: `head -c 200000 /dev/zero | tr '\000' '\001'`, cut: []string{"stdout"},
			check: func(t *testing.T, out map[string]any, raw []byte) {
				if so := out["stdout"].(string); len(so) < 40000 || strings.Trim(so, "\x01") != "" {
					t.Fatalf("stdout = %d bytes; want a tail of control characters filling the room", len(so))
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runShell(t, fmt.Sprintf(`return shell(%q)`, tc.cmd),
				shellCase{perms: []string{`shell:` + strconv.Quote(tc.cmd)}, shell: realShell(), wb: folderWB(shellFolder(t))})
			out, ok := r.out.(map[string]any)
			if !ok {
				t.Fatalf("script returned %#v", r.out)
			}
			raw, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) > automations.MaxSDKResultBytes {
				t.Fatalf("result = %d bytes; want ≤ %d", len(raw), automations.MaxSDKResultBytes)
			}
			if out["exit_code"] != tc.exit || out["truncated"] != true {
				t.Fatalf("exit_code %v truncated %v; want %v, true", out["exit_code"], out["truncated"], tc.exit)
			}
			tc.check(t, out, raw)
			steps := r.env.Journal.Steps()
			want := fmt.Sprintf(`{"exit_code":%v,"truncated":%s}`, tc.exit, mustJSON(t, tc.cut))
			if len(steps) != 1 || steps[0].Status != automations.StepOK || steps[0].ResultSummary != want {
				t.Fatalf("steps = %+v; want one ok step summarised %s", steps, want)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// shellRecipe is a manual workbench recipe allowed one shell command; CMD,
// EXTRA (more frontmatter lines) and SCRIPT are replaced.
const shellRecipe = "---\nname: Shell test\ntrigger:\n  manual: true\npermissions:\n  - 'shell:\"CMD\"'\nEXTRA---\n" +
	"Runs one shell command.\n\n```js\nSCRIPT\n```\n"

// newShellExFixture is an executor fixture whose backends run shell() for
// real in a workbench bound to a temp folder.
func newShellExFixture(t *testing.T, modules func(f *exFixture) []automations.Module) (*exFixture, *automationstest.FakeShell, int64, string) {
	t.Helper()
	sh := realShell()
	f := newExFixture(t, exOpts{modules: modules, backends: func(f *exFixture, b *automations.Backends) {
		b.Shell = sh
		b.Workbench = automations.NewWorkbenchResolver(f.d, func() string { return "claude" }, func(string) bool { return false })
	}})
	wb, folder := newWorkbench(t, f.d)
	return f, sh, wb, folder
}

// startShellRun seeds a confirmed, enabled recipe running cmd, starts its
// run and returns its id. A cleanup cancels the run and waits for it.
func startShellRun(t *testing.T, f *exFixture, wb int64, folder, cmd, script, extra string) int64 {
	t.Helper()
	writeWorkbenchRecipe(t, folder, "shell", strings.NewReplacer("CMD", cmd, "EXTRA", extra, "SCRIPT", script).Replace(shellRecipe))
	rescanWorkbench(t, f.ix, wb, folder)
	a := workbenchRow(t, f.d, wb, "shell")
	if a.ParseError != "" {
		t.Fatalf("the recipe does not parse: %s", a.ParseError)
	}
	if err := f.d.ConfirmAutomation(a.ID, db.AutomationSeen{ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash}, db.NoPushBase, exStart); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetAutomationEnabled(a.ID, true, exStart); err != nil {
		t.Fatal(err)
	}
	id := f.enqueue(t, a, db.TriggerManual)
	t.Cleanup(func() {
		_, _ = f.d.CancelAutomationRun(id, f.clock.Now())
		f.e.Wake()
		f.e.Wait()
	})
	f.stepNoWait(t, 1)
	return id
}

// aliveFIFO is the FIFO a long-running test command opens as its fd 3 and
// writes its shell's pid to (Setpgid makes it the group id). Every process
// of the group inherits fd 3, so the test's read end sees EOF exactly when
// the last of them exited: no polling, no clock. The commands' children
// never exit on their own (foreverCmd), so that EOF can only come from the
// group being killed; a kill that never comes hangs the test until the
// package timeout.
const aliveFIFO = "alive.fifo"

// foreverCmd starts two children that run until killed; each says "up" on
// fd 3 once it exists (a kill sent before a fork finished could miss it).
const foreverCmd = `(echo up >&3; exec tail -f /dev/null) & (echo up >&3; exec tail -f /dev/null) & wait`

// openAlive makes folder's FIFO, waits for the command (which writes the
// pgid, then foreverCmd's two "up" lines) and returns the read end; a
// cleanup kills the group.
func openAlive(t *testing.T, folder string, start func()) *os.File {
	t.Helper()
	path := filepath.Join(folder, aliveFIFO)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	start()
	r, err := os.Open(path) // returns once the command opened the write end
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	br := bufio.NewReader(r)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("reading the pgid: %v", err)
	}
	for range 2 { // both children exist
		if up, err := br.ReadString('\n'); err != nil || up != "up\n" {
			t.Fatalf("child line = %q, %v; want up", up, err)
		}
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pgid <= 1 {
		t.Fatalf("pgid line = %q", line)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
	return r
}

func TestShell_KillsProcessGroupOnInterrupt(t *testing.T) {
	const cmd = `exec 3>` + aliveFIFO + `; echo $$ >&3; ` + foreverCmd
	f, _, wb, folder := newShellExFixture(t, nil)
	var id int64
	alive := openAlive(t, folder, func() {
		id = startShellRun(t, f, wb, folder, cmd, fmt.Sprintf("shell(%q)", cmd), "")
	})
	if ok, err := f.d.CancelAutomationRun(id, f.clock.Now()); err != nil || !ok {
		t.Fatalf("cancel = (%v, %v)", ok, err)
	}
	f.e.Wake()
	// EOF once the shell and both children are gone: only the group kill
	// ends them.
	if _, err := io.ReadAll(alive); err != nil {
		t.Fatal(err)
	}
	f.e.Wait()
	f.wantRun(t, id, db.RunCancelled, db.ErrKindCancelled)
}

// spendModule's spend() spends 59 s of active time on the fake clock (the
// pause/resume rearms the run's deadline watcher).
func spendModule(f *exFixture) []automations.Module {
	return []automations.Module{exModule{name: "spend", fns: map[string]automations.SDKFunc{
		"spend": func(env *automations.Env, _ goja.FunctionCall, _ *goja.Runtime) (any, error) {
			f.clock.Advance(59 * time.Second)
			env.Meter.PauseActive()
			env.Meter.ResumeActive()
			return nil, nil
		},
	}}}
}

func TestShell_TimeoutIsRemainingActiveBudget(t *testing.T) {
	// The runner's own deadline passing (ProcessShellRunner's context error,
	// TestShell_RunnerPastDeadlineIsDeadlineExceeded) is the run's timeout.
	sh := &automationstest.FakeShell{Err: context.DeadlineExceeded}
	f := newExFixture(t, exOpts{modules: spendModule, backends: func(f *exFixture, b *automations.Backends) {
		b.Shell = sh
		b.Workbench = automations.NewWorkbenchResolver(f.d, func() string { return "claude" }, func(string) bool { return false })
	}})
	wb, folder := newWorkbench(t, f.d)
	const cmd = `sleep 5`
	before := time.Now()
	id := startShellRun(t, f, wb, folder, cmd, fmt.Sprintf("spend(); shell(%q)", cmd), "budget: {minutes: 1}\n")
	f.e.Wait()
	after := time.Now()
	f.wantRun(t, id, db.RunTimedOut, db.ErrKindTimeout)
	calls := sh.Calls()
	if len(calls) != 1 {
		t.Fatalf("shell calls = %d; want 1", len(calls))
	}
	// The command's wall-clock deadline is the call's moment plus the 1 s of
	// active budget left on the run's clock.
	if d := calls[0].Deadline; d.Before(before.Add(time.Second)) || d.After(after.Add(time.Second)) {
		t.Fatalf("command deadline = %s, outside [%s, %s] + 1 s (the remaining active budget)", d, before, after)
	}
}

func TestShell_RunnerPastDeadlineIsDeadlineExceeded(t *testing.T) {
	_, err := automations.NewProcessShellRunner().Run(context.Background(),
		automations.ShellCommand{Cmd: "sleep 30", Dir: t.TempDir(), Deadline: time.Now().Add(-time.Second)})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run = %v; want context.DeadlineExceeded", err)
	}
}

// deadlineCtx is a context whose deadline the test passes by hand: Done is
// closed by pass, after which Err is context.DeadlineExceeded, as for a
// deadline that passed on the clock.
type deadlineCtx struct {
	context.Context
	done chan struct{}
}

func (c *deadlineCtx) pass()                 { close(c.done) }
func (c *deadlineCtx) Done() <-chan struct{} { return c.done }
func (c *deadlineCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// The deadline passing while the command runs kills its whole group and the
// call fails with context.DeadlineExceeded (the run's timeout).
func TestShell_RunnerDeadlineKillsTheGroup(t *testing.T) {
	folder := t.TempDir()
	ctx := &deadlineCtx{Context: context.Background(), done: make(chan struct{})}
	errc := make(chan error, 1)
	alive := openAlive(t, folder, func() {
		go func() {
			_, err := automations.NewProcessShellRunner().Run(ctx, automations.ShellCommand{
				Cmd: `exec 3>` + aliveFIFO + `; echo $$ >&3; ` + foreverCmd, Dir: folder, Env: []string{"PATH=/usr/bin:/bin"},
				Deadline: time.Now().Add(time.Hour)})
			errc <- err
		}()
	})
	ctx.pass()
	if err := <-errc; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run = %v; want context.DeadlineExceeded", err)
	}
	if _, err := io.ReadAll(alive); err != nil { // EOF: every member of the group is gone
		t.Fatal(err)
	}
}
