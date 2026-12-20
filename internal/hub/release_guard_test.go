package hub

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Relay client Phase 5, launch condition 4 (ask #1066): no build with a set
// relay origin left development before launch, so "no old relay build" held.
// The launch (ask #2814) keeps this test instead of deleting it: it now pins
// that the origin reaches a phone build only through the two make targets
// below, each from its own file outside the repo.
//
// The phone's setting is WATCHTOWER_RELAY_ORIGIN. .github/workflows/
// linux-build.yml sets RELAY_ORIGIN, the Linux hub's own variable under
// another name; it does not match, and the workflow scan below pins that it
// does not set the phone's.
//
// Amended by ask #1156 ("every TestFlight build talks to the staging relay"):
// make mobile-testflight may set the origin, and only as the shell variable
// it reads through scripts/relay-origin.sh from RELAY_TESTFLIGHT_ORIGIN_FILE,
// a file under $(HOME) outside the repo. Amended again by ask #2814 (the App
// Store build talks to the production relay): make mobile-appstore may set it
// the same way from RELAY_APPSTORE_ORIGIN_FILE, a different file under
// $(HOME), and the script refuses the TestFlight file's origin there. A
// literal origin is still refused, and mobile-archive, the project files,
// plists, the xcconfig and every other script stay dark.

var phoneOriginSetting = regexp.MustCompile(`WATCHTOWER_RELAY_ORIGIN(?:\[[^\]]*\])*\s*[:=]\s*(.*)`)

// nonEmptyOriginValues returns the non-empty values text assigns to the
// phone's relay origin setting.
func nonEmptyOriginValues(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		// A documented example in a comment is not a setting.
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") {
			continue
		}
		m := phoneOriginSetting.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v := m[1]
		if i := strings.Index(v, "#"); i >= 0 {
			v = v[:i]
		}
		v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), ";"))
		v = strings.Trim(v, `"'`)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// makeTarget returns the text of one Makefile target: its line and the lines
// up to the next target.
func makeTarget(t *testing.T, makefile, name string) string {
	t.Helper()
	lines := strings.Split(makefile, "\n")
	var out []string
	in := false
	for _, l := range lines {
		if strings.HasPrefix(l, name+":") {
			in = true
			out = append(out, l)
			continue
		}
		if in && regexp.MustCompile(`^[A-Za-z0-9_.-]+:`).MatchString(l) {
			break
		}
		if in {
			out = append(out, l)
		}
	}
	if !in {
		t.Fatalf("Makefile has no %s target", name)
	}
	return strings.Join(out, "\n")
}

// scriptMayBuildPhone says whether a scripts/ file could archive or upload
// the phone: it mentions archive, mobile-archive or testflight, whether or
// not it names WatchtowerMobile (a wrapper may call `make mobile-archive`).
// The relay-interop stand scripts set an origin for local test runs.
func scriptMayBuildPhone(name, text string) bool {
	if strings.HasPrefix(name, "relay-interop") {
		return false
	}
	l := strings.ToLower(text)
	return strings.Contains(l, "archive") || strings.Contains(l, "testflight")
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNoReleasePhoneBuildSetsRelayOrigin(t *testing.T) {
	texts := map[string]string{
		"WatchtowerMobile/Base.xcconfig": readRepoFile(t, "WatchtowerMobile/Base.xcconfig"),
		"WatchtowerMobile/project.yml":   readRepoFile(t, "WatchtowerMobile/project.yml"),
	}
	makefile := readRepoFile(t, "Makefile")
	for _, target := range []string{"mobile-archive", "mobile-testflight", "mobile-appstore"} {
		texts["Makefile:"+target] = makeTarget(t, makefile, target)
	}
	texts["WatchtowerMobile/WatchtowerMobile.xcodeproj/project.pbxproj"] = readRepoFile(t, "WatchtowerMobile/WatchtowerMobile.xcodeproj/project.pbxproj")
	texts["WatchtowerMobile/ExportOptions.plist"] = readRepoFile(t, "WatchtowerMobile/ExportOptions.plist")
	// The origin reaches the app only through Info.plist's WTRelayOrigin,
	// which must stay a build-setting reference.
	info := readRepoFile(t, "WatchtowerMobile/Info.plist")
	if !regexp.MustCompile(`<key>WTRelayOrigin</key>\s*<string>\$\(WATCHTOWER_RELAY_ORIGIN\)</string>`).MatchString(info) {
		t.Error("Info.plist's WTRelayOrigin must be exactly $(WATCHTOWER_RELAY_ORIGIN), a hard-coded origin would bypass the build settings")
	}
	// Scripts that archive the phone; the relay-interop stand scripts set an
	// origin for local test runs and do not build a release.
	scripts, _ := filepath.Glob(filepath.Join("..", "..", "scripts", "*"))
	for _, sc := range scripts {
		b, err := os.ReadFile(sc)
		if err != nil || !scriptMayBuildPhone(filepath.Base(sc), string(b)) {
			continue
		}
		texts["scripts/"+filepath.Base(sc)] = string(b)
	}
	workflows, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("no workflow files found: %v", err)
	}
	for _, w := range workflows {
		b, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		texts[".github/workflows/"+filepath.Base(w)] = string(b)
	}

	// The guard must not go vacuous if the setting is renamed.
	if !strings.Contains(texts["WatchtowerMobile/Base.xcconfig"], "WATCHTOWER_RELAY_ORIGIN") {
		t.Fatal("Base.xcconfig no longer names WATCHTOWER_RELAY_ORIGIN; update this guard to the phone's new setting")
	}
	if strings.Contains(texts["Makefile:mobile-archive"], "WATCHTOWER_RELAY_ORIGIN") {
		t.Error("the mobile-archive target names WATCHTOWER_RELAY_ORIGIN: only mobile-testflight and mobile-appstore pass an origin (asks #1156, #2814)")
	}
	for _, a := range originAllowances {
		for _, p := range originAllowanceProblems(makefile, texts["Makefile:"+a.target], a) {
			t.Error(p)
		}
	}
	for _, p := range archiveSettingsProblems(makefile) {
		t.Error(p)
	}
	if hosts := nonPlaceholderHosts(texts["scripts/"+originScript]); len(hosts) > 0 {
		t.Errorf("scripts/%s names real hosts %q: the origin lives only in the file outside the repo", originScript, hosts)
	}
	for name, text := range texts {
		if name == "Makefile:mobile-testflight" || name == "Makefile:mobile-appstore" {
			continue // checked by originAllowanceProblems
		}
		if vals := nonEmptyOriginValues(text); len(vals) > 0 {
			t.Errorf("%s sets WATCHTOWER_RELAY_ORIGIN to %q: only mobile-testflight and mobile-appstore pass an origin, read from a file outside the repo (asks #1156, #2814)", name, vals)
		}
	}
}

const originScript = "relay-origin.sh"

// originAllowance is one Makefile target allowed to set the phone's origin:
// only to $$origin, read through the script from the file its variable names.
type originAllowance struct {
	target  string // the Makefile target
	fileVar string // the Makefile variable naming the origin file
	ask     string // the owner's ruling
	// thirdArg is the script's third argument: the TestFlight dark switch,
	// or the TestFlight origin file the App Store origin is checked against.
	thirdArg string
}

var originAllowances = []originAllowance{
	{"mobile-testflight", "RELAY_TESTFLIGHT_ORIGIN_FILE", "ask #1156", `"$(RELAY_TESTFLIGHT_DARK)"`},
	{"mobile-appstore", "RELAY_APPSTORE_ORIGIN_FILE", "ask #2814", `"$(RELAY_TESTFLIGHT_ORIGIN_FILE)"`},
}

// read is the one way the target gets its origin: the script's output for the
// file its variable names.
func (a originAllowance) read() string {
	build := strings.TrimPrefix(a.target, "mobile-")
	return `origin=$$(bash scripts/` + originScript + ` ` + build + ` "$(` + a.fileVar + `)" ` + a.thirdArg + `)`
}

var (
	makeAssignment = func(name string) *regexp.Regexp {
		return regexp.MustCompile(`(?m)^(?:override\s+|export\s+)?` + name + `\s*(?:\?|:|::|\+|!)?=\s*(.*)$`)
	}
	urlHost = regexp.MustCompile(`https?://([A-Za-z0-9.-]+)`)
)

// originAllowanceProblems lists what breaks an allowance: the target sets the
// phone's origin only to the $$origin it read through the script from its
// file, and that file's default is defined once, under $(HOME) (outside the
// repo).
func originAllowanceProblems(makefile, target string, a originAllowance) []string {
	var out []string
	vals := nonEmptyOriginValues(target)
	for _, v := range vals {
		if v != "$$origin" {
			out = append(out, fmt.Sprintf("%s sets WATCHTOWER_RELAY_ORIGIN to %q: only $$origin read from %s is allowed (%s)", a.target, v, a.fileVar, a.ask))
		}
	}
	if len(vals) == 0 {
		out = append(out, a.target+" passes no WATCHTOWER_RELAY_ORIGIN=$$origin to mobile-archive: its build would go out dark")
	}
	// The read, the archive call and its origin setting are one logical
	// recipe line: make runs each line in its own shell, so an origin read on
	// another line is empty, and a setting on its own line is a shell
	// assignment, not an argument of mobile-archive.
	logical := strings.ReplaceAll(target, "\\\n", " ")
	oneShell := regexp.MustCompile(regexp.QuoteMeta(a.read()) + `\s*&&\s*\$\(MAKE\) mobile-archive [^\n]*MOBILE_ARCHIVE_SETTINGS="WATCHTOWER_RELAY_ORIGIN=\$\$origin"`)
	if !oneShell.MatchString(logical) {
		out = append(out, a.target+" does not read its origin through "+a.read()+" in the same shell as $(MAKE) mobile-archive")
	}
	defs := makeAssignment(a.fileVar).FindAllStringSubmatch(makefile, -1)
	if len(defs) != 1 || !strings.HasPrefix(strings.TrimSpace(defs[0][1]), "$(HOME)/") {
		out = append(out, "the Makefile must define "+a.fileVar+" once, under $(HOME)/ (a file outside the repo)")
	}
	return out
}

// archiveSettingsProblems: nothing in the Makefile gives mobile-archive a
// default MOBILE_ARCHIVE_SETTINGS, and the App Store and TestFlight origin
// files are different files, so the staging origin cannot reach review by
// default.
func archiveSettingsProblems(makefile string) []string {
	var out []string
	for _, m := range makeAssignment("MOBILE_ARCHIVE_SETTINGS").FindAllStringSubmatch(makefile, -1) {
		if strings.TrimSpace(m[1]) != "" {
			out = append(out, "the Makefile gives MOBILE_ARCHIVE_SETTINGS a value: only mobile-testflight and mobile-appstore pass it (asks #1156, #2814)")
		}
	}
	var files []string
	for _, a := range originAllowances {
		if d := makeAssignment(a.fileVar).FindStringSubmatch(makefile); d != nil {
			files = append(files, strings.TrimSpace(d[1]))
		}
	}
	if len(files) == 2 && files[0] == files[1] {
		out = append(out, "RELAY_APPSTORE_ORIGIN_FILE and RELAY_TESTFLIGHT_ORIGIN_FILE name the same file: the App Store build would carry the staging origin")
	}
	return out
}

// nonPlaceholderHosts returns the URL hosts in text that look real: dotted
// names other than example.com placeholders (a bare "host" in usage text is
// not a host).
func nonPlaceholderHosts(text string) []string {
	var out []string
	for _, m := range urlHost.FindAllStringSubmatch(text, -1) {
		h := strings.ToLower(strings.TrimSuffix(m[1], "."))
		if strings.Contains(h, ".") && h != "example.com" && !strings.HasSuffix(h, ".example.com") {
			out = append(out, h)
		}
	}
	return out
}

func TestOriginAllowanceRefusesALiteral(t *testing.T) {
	for _, a := range originAllowances {
		defs := a.fileVar + " ?= $(HOME)/.config/watchtower/" + a.target + "-origin\n"
		good := a.target + ":\n\t" + a.read() + ` && \` + "\n" +
			"\t$(MAKE) mobile-archive \\\n\t\tMOBILE_ARCHIVE_SETTINGS=\"WATCHTOWER_RELAY_ORIGIN=$$origin\"\n"
		if p := originAllowanceProblems(defs, good, a); len(p) > 0 {
			t.Errorf("%s: the file-read origin is allowed, got %q", a.target, p)
		}
		literal := strings.Replace(good, "$$origin", "https://relay.example.com", 1)
		if len(originAllowanceProblems(defs, literal, a)) == 0 {
			t.Errorf("%s: a literal origin must be refused", a.target)
		}
		unread := a.target + ":\n\t$(MAKE) mobile-archive MOBILE_ARCHIVE_SETTINGS=\"WATCHTOWER_RELAY_ORIGIN=$$origin\"\n"
		if len(originAllowanceProblems(defs, unread, a)) == 0 {
			t.Errorf("%s: an origin not read through the script must be refused", a.target)
		}
		for _, other := range originAllowances {
			if other.target != a.target && len(originAllowanceProblems(defs, strings.Replace(good, a.read(), other.read(), 1), a)) == 0 {
				t.Errorf("%s: an origin read from %s must be refused", a.target, other.fileVar)
			}
		}
		if len(originAllowanceProblems(a.fileVar+" ?= WatchtowerMobile/origin\n", good, a)) == 0 {
			t.Errorf("%s: an origin file inside the repo must be refused", a.target)
		}
		if len(originAllowanceProblems(defs, strings.Replace(good, a.thirdArg, `"/dev/null"`, 1), a)) == 0 {
			t.Errorf("%s: a changed third script argument must be refused", a.target)
		}
		dark := a.target + ":\n\t" + a.read() + ` && \` + "\n\t$(MAKE) mobile-archive\n"
		split := a.target + ":\n\t" + a.read() + "\n\t$(MAKE) mobile-archive \\\n\t\tMOBILE_ARCHIVE_SETTINGS=\"WATCHTOWER_RELAY_ORIGIN=$$origin\"\n"
		if len(originAllowanceProblems(defs, split, a)) == 0 {
			t.Errorf("%s: an origin read in another shell than the archive call must be refused", a.target)
		}
		detached := strings.Replace(good, "mobile-archive \\\n", "mobile-archive\n", 1)
		if len(originAllowanceProblems(defs, detached, a)) == 0 {
			t.Errorf("%s: a setting on its own recipe line is no argument of mobile-archive and must be refused", a.target)
		}
		if len(originAllowanceProblems(defs, dark, a)) == 0 {
			t.Errorf("%s: a recipe that no longer passes the origin must be refused", a.target)
		}
		if p := originAllowanceProblems(defs+good, good, a); len(p) > 0 {
			t.Errorf("%s: the recipe's own MOBILE_ARCHIVE_SETTINGS argument is not a definition, got %q", a.target, p)
		}
	}
	const files = "RELAY_TESTFLIGHT_ORIGIN_FILE ?= $(HOME)/a\nRELAY_APPSTORE_ORIGIN_FILE ?= $(HOME)/b\n"
	if p := archiveSettingsProblems(files); len(p) > 0 {
		t.Errorf("two origin files and no default settings are fine, got %q", p)
	}
	if len(archiveSettingsProblems(files+"MOBILE_ARCHIVE_SETTINGS ?= WATCHTOWER_RELAY_ORIGIN=https://relay.example.com\n")) == 0 {
		t.Error("a default MOBILE_ARCHIVE_SETTINGS must be refused")
	}
	if len(archiveSettingsProblems("RELAY_TESTFLIGHT_ORIGIN_FILE ?= $(HOME)/a\nRELAY_APPSTORE_ORIGIN_FILE ?= $(HOME)/a\n")) == 0 {
		t.Error("one file for both builds must be refused")
	}
	if len(nonPlaceholderHosts("echo 'https://relay.example.com'")) != 0 || len(nonPlaceholderHosts("https://relay.acme.dev")) != 1 {
		t.Error("nonPlaceholderHosts must pass example.com and catch other hosts")
	}
}

// TestRelayOriginScriptValidates runs scripts/relay-origin.sh over temp files:
// one https origin passes, anything else fails, a missing file fails unless a
// TestFlight build is dark on purpose; the App Store build has no dark mode
// and refuses the TestFlight file's origin.
func TestRelayOriginScriptValidates(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	script := filepath.Join("..", "..", "scripts", originScript)
	dir := t.TempDir()
	write := func(name string, content *string) string {
		f := filepath.Join(dir, name)
		_ = os.Remove(f)
		if content != nil {
			if err := os.WriteFile(f, []byte(*content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	exec1 := func(args ...string) (string, error) {
		out, err := exec.Command("bash", append([]string{script}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
	str := func(s string) *string { return &s }
	staging := write("staging", str("https://staging.example.com\n"))
	builds := map[string]func(content *string) (string, error){
		"testflight": func(c *string) (string, error) { return exec1("testflight", write("origin", c), "") },
		"appstore":   func(c *string) (string, error) { return exec1("appstore", write("origin", c), staging) },
	}
	for build, run := range builds {
		for _, c := range []struct {
			in   string
			want string
		}{
			{"https://relay.example.com\n", "https://relay.example.com"},
			{"  https://relay.example.com  \n\n", "https://relay.example.com"},
			{"https://relay.example.com:8443", "https://relay.example.com:8443"},
		} {
			got, err := run(str(c.in))
			if err != nil || got != c.want {
				t.Errorf("%s %q: got %q, %v; want %q", build, c.in, got, err, c.want)
			}
		}
		for _, bad := range []string{"", "http://relay.example.com", "https://relay.example.com/", "https://relay.example.com/v1",
			"https://relay.example.com?x=1", "https://a.example.com\nhttps://b.example.com", "relay.example.com", "https://", "https://relay.example.com:0", "https://relay.example.com:65536"} {
			if got, err := run(str(bad)); err == nil {
				t.Errorf("%s %q: accepted as %q, want a failure", build, bad, got)
			}
		}
		if _, err := run(nil); err == nil {
			t.Errorf("%s: a missing file must fail", build)
		}
	}
	if got, err := exec1("testflight", write("origin", nil), "1"); err != nil || got != "" {
		t.Errorf("testflight dark: got %q, %v; want no origin and success", got, err)
	}
	if _, err := exec1("appstore", write("origin", nil), staging, "1"); err == nil {
		t.Error("appstore has no dark mode: a missing file must fail")
	}
	for _, same := range []string{"https://staging.example.com", " https://Staging.Example.com \n", "https://staging.example.com:443", "https://staging.example.com:0443"} {
		if got, err := exec1("appstore", write("origin", str(same)), staging); err == nil {
			t.Errorf("appstore %q: the TestFlight (staging) origin was accepted as %q", same, got)
		}
	}
	if got, err := exec1("appstore", write("origin", str("https://staging.example.com:8443")), staging); err != nil || got != "https://staging.example.com:8443" {
		t.Errorf("appstore on another port of the staging host: got %q, %v", got, err)
	}
	if got, err := exec1("appstore", write("origin", str("https://relay.example.com")), filepath.Join(dir, "none")); err == nil {
		t.Errorf("appstore without a TestFlight file: accepted as %q, want a failure (the staging check cannot run)", got)
	}
	if got, err := exec1("appstore", write("origin", str("https://relay.example.com")), write("badstaging", str("staging.example.com"))); err == nil {
		t.Errorf("appstore with a malformed TestFlight file: accepted as %q, want a failure", got)
	}
	if _, err := exec1("appstore", write("origin", str("https://relay.example.com"))); err == nil {
		t.Error("appstore without the TestFlight file argument must fail")
	}
	if _, err := exec1("review", write("origin", str("https://relay.example.com"))); err == nil {
		t.Error("an unknown build must fail")
	}
}

func TestNonEmptyOriginValuesRecognisesAssignments(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"WATCHTOWER_RELAY_ORIGIN =", 0},
		{`WATCHTOWER_RELAY_ORIGIN = "";`, 0},
		{`WATCHTOWER_RELAY_ORIGIN = "https://relay.example.com";`, 1},
		{`WATCHTOWER_RELAY_ORIGIN: ""`, 0},
		{`WATCHTOWER_RELAY_ORIGIN: "https://relay.example.com"`, 1},
		{"WATCHTOWER_RELAY_ORIGIN = https://relay.example.com", 1},
		{"\t@make X WATCHTOWER_RELAY_ORIGIN='https://r.example.com'", 1},
		{"WATCHTOWER_RELAY_ORIGIN[config=Release] = https://relay.example.com", 1},
		{"WATCHTOWER_RELAY_ORIGIN[sdk=iphoneos*][config=Release] = https://relay.example.com", 1},
		{"WATCHTOWER_RELAY_ORIGIN[config=Release] =", 0},
		{"// WATCHTOWER_RELAY_ORIGIN = https://relay.example.com", 0},
		{"RELAY_ORIGIN: ${{ vars.RELAY_ORIGIN }}", 0},
	} {
		if got := len(nonEmptyOriginValues(c.in)); got != c.want {
			t.Errorf("%q: %d values, want %d", c.in, got, c.want)
		}
	}
}

func TestScriptFilterCatchesAWrapperThatDoesNotNameThePhone(t *testing.T) {
	if !scriptMayBuildPhone("ship.sh", "#!/bin/sh\nmake mobile-archive WATCHTOWER_RELAY_ORIGIN=https://relay.example.com\n") {
		t.Error("a wrapper calling make mobile-archive must be scanned")
	}
	if !scriptMayBuildPhone("up.sh", "make mobile-testflight") {
		t.Error("a testflight wrapper must be scanned")
	}
	if scriptMayBuildPhone("relay-interop.sh", "xcodebuild archive WATCHTOWER_RELAY_ORIGIN=$ORIGIN") {
		t.Error("the interop stand scripts are excluded")
	}
	if scriptMayBuildPhone("lint.sh", "swiftlint") {
		t.Error("an unrelated script is not scanned")
	}
}
