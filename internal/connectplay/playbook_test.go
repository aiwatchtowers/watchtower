package connectplay

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/publicsuffix"

	"watchtower/docs/guide"
)

func all(t *testing.T) []Playbook {
	t.Helper()
	pbs, err := All()
	if err != nil {
		t.Fatal(err)
	}
	if len(pbs) == 0 {
		t.Fatal("no playbooks under docs/guide/connect/")
	}
	return pbs
}

// page builds a playbook body around a connect block and a Steps list.
func page(block, steps string) string {
	return "# Connect Acme\n\nLede.\n\n## What you get\n\nA thing.\n\n## Before you start\n\nAn account.\n\n" +
		"## Steps\n\n" + steps + "\n\n## If something goes wrong\n\n- **Busy.** Wait.\n\n" +
		"```connect\n" + block + "\n```\n"
}

const okBlock = "service: slack\ndomains: api.slack.com\ntools: connect_status, connect_start, connect_wait, request_secret\nsecrets: slack_config_token"

const okSteps = "1. **Agent:** call `connect_status`.\n2. **You:** sign in.\n3. **You only:** press **Generate Token**.\n4. **Check:** `connect_wait` says connected."

func TestParse_Accepts(t *testing.T) {
	p, err := parse("acme", "connect/acme.md", page(okBlock, okSteps))
	if err != nil {
		t.Fatal(err)
	}
	if p.Service != "slack" || p.Path != "connect/acme.md" || !slices.Equal(p.Domains, []string{"api.slack.com"}) {
		t.Fatalf("got %+v", p)
	}
	want := []Step{
		{1, "agent", "call `connect_status`."},
		{2, "customer", "sign in."},
		{3, "customer_only", "press **Generate Token**."},
		{4, "check", "`connect_wait` says connected."},
	}
	if !slices.Equal(p.Steps, want) {
		t.Fatalf("steps = %+v", p.Steps)
	}
}

func TestPlaybooks_SlackLiveSection(t *testing.T) {
	p, err := Load("slack")
	if err != nil {
		t.Fatal(err)
	}
	live, ok := p.sections["Slack Live"]
	if !ok || len(live) == 0 {
		t.Fatal("slack.md has no steps under ## Slack Live")
	}
	for _, s := range live {
		if s.Actor == "agent" {
			t.Errorf("Slack Live step %d is an agent step: the vendor's connector is turned on in words only", s.N)
		}
	}
	for _, p := range all(t) {
		has := slices.Contains(p.Tools, "slack_live_probe")
		if has != (p.ID == "slack") {
			t.Errorf("%s: slack_live_probe in tools = %v; only slack.md may use it", p.ID, has)
		}
	}
	if _, err := parse("acme", "connect/acme.md", page(okBlock+"\ntools: slack_live_probe", okSteps)); err == nil {
		t.Error("a duplicate tools line parsed")
	}
	other := strings.Replace(okBlock, "request_secret", "request_secret, slack_live_probe", 1)
	if _, err := parse("acme", "connect/acme.md", page(other, okSteps)); err == nil || !strings.Contains(err.Error(), "slack_live_probe") {
		t.Errorf("slack_live_probe outside slack.md: err = %v", err)
	}
}

func TestPlaybooks_AllParse(t *testing.T) {
	ids := map[string]bool{}
	for _, p := range guide.Pages() {
		if id, ok := strings.CutPrefix(p.Path, dir); ok {
			ids[strings.TrimSuffix(id, ".md")] = true
		}
	}
	pbs := all(t)
	if len(pbs) != len(ids) {
		t.Fatalf("All() = %d playbooks, %d files under connect/", len(pbs), len(ids))
	}
	for _, p := range pbs {
		if !ids[p.ID] || p.Path != dir+p.ID+".md" {
			t.Errorf("%s: unexpected id/path %q", p.ID, p.Path)
		}
		if !slices.Contains(knownServices, p.Service) {
			t.Errorf("%s: unknown service %q", p.ID, p.Service)
		}
		if len(p.Domains) == 0 {
			t.Errorf("%s: no domains", p.ID)
		}
		for _, d := range p.Domains {
			u, err := url.Parse("https://" + d)
			if err != nil || u.Host != d || strings.ContainsAny(d, "*/:") {
				t.Errorf("%s: domain %q is not a bare host", p.ID, d)
			}
		}
		for _, tool := range p.Tools {
			if !slices.Contains(KnownTools, tool) {
				t.Errorf("%s: unknown tool %q", p.ID, tool)
			}
		}
		for _, s := range p.Secrets {
			if !slices.Contains(KnownSecrets, s) {
				t.Errorf("%s: unknown secret %q", p.ID, s)
			}
		}
		if len(p.Steps) == 0 || p.Text == "" {
			t.Errorf("%s: no steps or text", p.ID)
		}
	}
}

func TestPlaybooks_TemplateSections(t *testing.T) {
	for _, p := range all(t) {
		last := -1
		for _, h := range requiredSections {
			i := strings.Index(p.Text, "\n## "+h+"\n")
			if i < 0 || i < last {
				t.Errorf("%s: ## %s missing or out of order", p.ID, h)
			}
			last = i
		}
	}
	swapped := strings.Replace(page(okBlock, okSteps),
		"## What you get\n\nA thing.\n\n## Before you start\n\nAn account.",
		"## Before you start\n\nAn account.\n\n## What you get\n\nA thing.", 1)
	if _, err := parse("acme", "connect/acme.md", swapped); err == nil {
		t.Error("sections out of order parsed")
	}
	missing := strings.Replace(page(okBlock, okSteps), "## If something goes wrong", "## Trouble", 1)
	if _, err := parse("acme", "connect/acme.md", missing); err == nil {
		t.Error("a missing section parsed")
	}
}

func TestPlaybooks_RevealStepsAreCustomerOnly(t *testing.T) {
	for _, p := range all(t) {
		res := revealRes[revealVendor(p)]
		for name, steps := range p.sections {
			for _, s := range steps {
				if matchesAny(res, s.Text) && s.Actor != "customer_only" {
					t.Errorf("%s: %s step %d reveals a secret but is %s", p.ID, name, s.N, s.Actor)
				}
			}
		}
	}
	bad := strings.Replace(okSteps, "**You only:** press **Generate Token**", "**Agent:** press Generate Token", 1)
	_, err := parse("slack", "connect/slack.md", page(okBlock, bad))
	if err == nil || err.Error() != `slack: step 3 reveals a secret but is not "You only"` {
		t.Fatalf("err = %v", err)
	}
	companyBlock := func(vendor string) string {
		return "service: company\nvendor: " + vendor + "\ndomains: example.com\ntools: connect_status, company_draft"
	}
	for _, c := range []struct{ vendor, phrase string }{
		{"google", "press **Create** on the OAuth client form"},
		{"google", "Click Create on the OAuth client form"},
		{"google", "click `Create`"},
		{"google", "press the Create button"},
		{"google", "copy the secret from the dialog"},
		{"atlassian", "open the app's **Settings**"},
		{"atlassian", "Open the app's Settings page"},
		{"atlassian", "open `Settings`"},
		{"slack", "press Generate Token"},
		{"slack", "press `Generate Token`"},
		{"slack", "press *Generate  Token*"},
	} {
		for _, actor := range []string{"Agent", "You", "Check"} {
			steps := "1. **" + actor + ":** " + c.phrase + "."
			if _, err := parse("company-"+c.vendor, "connect/x.md", page(companyBlock(c.vendor), steps)); err == nil {
				t.Errorf("%s: a %s step %q parsed", c.vendor, actor, c.phrase)
			}
		}
		if _, err := parse("company-"+c.vendor, "connect/x.md", page(companyBlock(c.vendor), "1. **You only:** "+c.phrase+".")); err != nil {
			t.Errorf("%s: a You only step %q failed: %v", c.vendor, c.phrase, err)
		}
	}
	// Up to the button is the agent's: naming the form or the token section
	// without pressing the button is allowed.
	for _, c := range []struct{ vendor, phrase string }{
		{"google", "fill the OAuth client form up to **Create** and call `request_secret`"},
		{"slack", "scroll to **Your App Configuration Tokens** and call `request_secret`"},
	} {
		if _, err := parse("company-"+c.vendor, "connect/x.md", page(companyBlock(c.vendor), "1. **Agent:** "+c.phrase+".")); err != nil {
			t.Errorf("%s: agent step %q refused: %v", c.vendor, c.phrase, err)
		}
	}
	for _, vendor := range []string{"google", "atlassian", "slack"} {
		if len(revealPages[vendor]) == 0 {
			t.Errorf("no reveal pages for %s", vendor)
		}
	}
}

func TestPlaybooks_SecretsNeedRequestSecret(t *testing.T) {
	for _, p := range all(t) {
		has := slices.Contains(p.Tools, "request_secret")
		if (len(p.Secrets) > 0) != has {
			t.Errorf("%s: secrets %v but request_secret in tools = %v", p.ID, p.Secrets, has)
		}
	}
	noTool := strings.Replace(okBlock, ", request_secret", "", 1)
	if _, err := parse("acme", "connect/acme.md", page(noTool, okSteps)); err == nil {
		t.Error("secrets without request_secret parsed")
	}
	noSecret := strings.Replace(okBlock, "\nsecrets: slack_config_token", "", 1)
	if _, err := parse("acme", "connect/acme.md", page(noSecret, okSteps)); err == nil {
		t.Error("request_secret without secrets parsed")
	}
}

var (
	emailAddr = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)`)
	slackID   = regexp.MustCompile(`\b[TUWCDG]0[A-Z0-9]{6,}\b`)
)

func TestPlaybooks_PublicSafe(t *testing.T) {
	for _, p := range all(t) {
		for _, m := range emailAddr.FindAllStringSubmatch(p.Text, -1) {
			if d := strings.ToLower(m[1]); d != "example.com" && !strings.HasSuffix(d, ".example.com") {
				t.Errorf("%s: address %q outside example.com", p.ID, m[0])
			}
		}
		if id := slackID.FindString(p.Text); id != "" {
			t.Errorf("%s: Slack-style id %q", p.ID, id)
		}
		if strings.Contains(p.Text, "/Users/") {
			t.Errorf("%s: local path", p.ID)
		}
	}
}

func TestParse_RejectsMissingBlock(t *testing.T) {
	body := strings.Split(page(okBlock, okSteps), "```connect")[0]
	if _, err := parse("acme", "connect/acme.md", body); err == nil || !strings.Contains(err.Error(), "connect block") {
		t.Fatalf("err = %v", err)
	}
	twice := page(okBlock, okSteps) + "\n```connect\n" + okBlock + "\n```\n"
	if _, err := parse("acme", "connect/acme.md", twice); err == nil {
		t.Error("two connect blocks parsed")
	}
}

func TestParse_RejectsUnknownTool(t *testing.T) {
	block := strings.Replace(okBlock, "connect_wait", "run_shell", 1)
	if _, err := parse("acme", "connect/acme.md", page(block, okSteps)); err == nil || !strings.Contains(err.Error(), "run_shell") {
		t.Fatalf("err = %v", err)
	}
	secret := strings.Replace(okBlock, "slack_config_token", "root_password", 1)
	if _, err := parse("acme", "connect/acme.md", page(secret, okSteps)); err == nil {
		t.Error("an unknown secret parsed")
	}
	key := okBlock + "\nscopes: all"
	if _, err := parse("acme", "connect/acme.md", page(key, okSteps)); err == nil {
		t.Error("an unknown block key parsed")
	}
	svc := strings.Replace(okBlock, "service: slack", "service: dropbox", 1)
	if _, err := parse("acme", "connect/acme.md", page(svc, okSteps)); err == nil {
		t.Error("an unknown service parsed")
	}
}

func TestParse_RejectsSchemeInDomain(t *testing.T) {
	for _, d := range []string{"https://api.slack.com", "api.slack.com/apps", "*.slack.com", "api.slack.com:443", "localhost", "API.slack.com", ""} {
		block := strings.Replace(okBlock, "domains: api.slack.com", "domains: "+d, 1)
		if _, err := parse("acme", "connect/acme.md", page(block, okSteps)); err == nil {
			t.Errorf("domain %q parsed", d)
		}
	}
}

func TestParse_CompanyNeedsVendor(t *testing.T) {
	company := "service: company\ndomains: example.com\ntools: connect_status, company_draft"
	if _, err := parse("acme", "connect/acme.md", page(company, okSteps)); err == nil {
		t.Error("company without vendor parsed")
	}
	if _, err := parse("acme", "connect/acme.md", page(company+"\nvendor: dropbox", okSteps)); err == nil {
		t.Error("an unknown vendor parsed")
	}
	if _, err := parse("acme", "connect/acme.md", page(okBlock+"\nvendor: slack", okSteps)); err == nil {
		t.Error("vendor on a personal playbook parsed")
	}
	p, err := parse("acme", "connect/acme.md", page(company+"\nvendor: linear", okSteps))
	if err != nil || p.Vendor != "linear" {
		t.Fatalf("p = %+v, err = %v", p, err)
	}
}

func TestParse_RejectsBadSteps(t *testing.T) {
	for name, steps := range map[string]string{
		"untagged":   "1. **Agent:** a.\n2. Press it.",
		"numbering":  "1. **Agent:** a.\n3. **You:** b.",
		"unknown":    "1. **Robot:** a.",
		"empty list": "Nothing to do.",
	} {
		if _, err := parse("acme", "connect/acme.md", page(okBlock, steps)); err == nil {
			t.Errorf("%s steps parsed", name)
		}
	}
	p, err := parse("acme", "connect/acme.md", page(okBlock, "1. **Agent:** open the page\n   and wait.\n2. **You:** sign in."))
	if err != nil || p.Steps[0].Text != "open the page and wait." {
		t.Fatalf("continuation: %+v, %v", p.Steps, err)
	}
}

func TestLoad_RejectsBadID(t *testing.T) {
	for _, id := range []string{"", "../README", "Slack", "slack.md", "nope"} {
		if _, err := Load(id); err == nil {
			t.Errorf("Load(%q) succeeded", id)
		}
	}
}

func TestForService(t *testing.T) {
	pbs, err := ForService("slack", "")
	if err != nil || len(pbs) != 1 || pbs[0].ID != "slack" {
		t.Fatalf("slack: %v, %v", pbs, err)
	}
	if _, err := ForService("dropbox", ""); err == nil {
		t.Error("an unknown service succeeded")
	}
	if _, err := ForService("company", "dropbox"); err == nil {
		t.Error("a vendor with no playbook succeeded")
	}
	company := []Playbook{{ID: "company-microsoft", Vendor: "microsoft"}, {ID: "company-google", Vendor: "google"}, {ID: "company-slack", Vendor: "slack"}}
	sortForService(company)
	var got []string
	for _, p := range company {
		got = append(got, p.Vendor)
	}
	if !slices.Equal(got, []string{"slack", "google", "microsoft"}) {
		t.Fatalf("company order = %v", got)
	}
}

// The company set runs in the wizard's vendor order: Swift's CompanyVendor
// (CompanySetupWizardModel.steps walks CompanyVendor.allCases).
func TestCompanyVendorsMatchWizardOrder(t *testing.T) {
	b, err := os.ReadFile("../../WatchtowerDesktop/Sources/WatchtowerCore/Models/CompanyVendor.swift")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*case ([a-z, ]+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no case line in CompanyVendor.swift")
	}
	var swift []string
	for _, v := range strings.Split(string(m[1]), ",") {
		swift = append(swift, strings.TrimSpace(v))
	}
	if !slices.Equal(swift, CompanyVendors) {
		t.Fatalf("CompanyVendors = %v, Swift CompanyVendor = %v", CompanyVendors, swift)
	}
}

// singleProductDomains are the two-label hosts a playbook may grant: the
// whole domain is one product, so it is not a vendor's whole account.
var singleProductDomains = []string{"linear.app", "modelcontextprotocol.io"}

// wholeVendorDomains reach the owner's mail or files; a playbook never
// grants one (connect-own-browser spec D9).
var wholeVendorDomains = []string{"google.com", "microsoft.com", "apple.com", "atlassian.com", "slack.com"}

// wholeDomains returns the playbook's domains that grant more than a named
// host: a vendor's whole domain, a registrable domain that is not one
// product, or a public suffix.
func wholeDomains(p Playbook) []string {
	var out []string
	for _, d := range p.Domains {
		if slices.Contains(singleProductDomains, d) {
			continue
		}
		root, err := publicsuffix.EffectiveTLDPlusOne(d)
		if slices.Contains(wholeVendorDomains, d) || err != nil || root == d {
			out = append(out, d)
		}
	}
	return out
}

func TestConnectPlaybooks_NoWholeVendorDomain(t *testing.T) {
	for _, p := range all(t) {
		if bad := wholeDomains(p); len(bad) > 0 {
			t.Errorf("%s: %v grant a whole domain; name the host", p.ID, bad)
		}
	}
	// One fixture per way a domain is too wide; named hosts and the two
	// single products pass.
	p := fixture(t, "acme", "google.com, example.co.uk, example.com, co.uk, "+
		"console.cloud.google.com, linear.app, modelcontextprotocol.io", "**Agent:** call `connect_status`.")
	want := []string{"google.com", "example.co.uk", "example.com", "co.uk"}
	if got := wholeDomains(p); !slices.Equal(got, want) {
		t.Errorf("wholeDomains = %v, want %v", got, want)
	}
}

// signInHosts are hosts a playbook may name that are never granted
// because the owner signs in there: the assistant reads and types on a
// granted host, and it never sees the owner's sign-in.
var signInHosts = map[string][]string{}

// valueHosts are hosts a playbook names, in inline code only, as a value the
// assistant saves or types into a field, never as a page it opens.
var valueHosts = map[string][]string{
	// The CalDAV server address set_fields takes.
	"calendar": {"caldav.icloud.com"},
	// The callback URL saved in the app, and the form of the site address
	// company_draft saves.
	"company-atlassian": {"localhost", "acme.atlassian.net"},
	// The callback URLs saved in the application.
	"company-linear": {"localhost"},
	// The redirect address saved in the app's manifest.
	"company-microsoft": {"127.0.0.1"},
}

var (
	mdLink  = regexp.MustCompile(`\[[^\[\]]*\]\(\s*([^)\s]*)[^)]*\)`)
	stepURL = regexp.MustCompile("(?i)https?://[^\\s)`\"]+")

	inlineCode = regexp.MustCompile("`[^`\n]*`")
	refLinkUse = regexp.MustCompile(`\[[^\]\n]*\]\[[^\]\n]*\]`)
	refLinkDef = regexp.MustCompile(`(?m)^[ \t]*\[[^\]\n]+\]:[ \t]*\S+`)
)

// The places a playbook can name an address.
const (
	refLink = "link" // a Markdown link's destination
	refBare = "bare" // a URL in the prose
	refCode = "code" // a URL in inline code
)

// hostRef is one address a playbook names.
type hostRef struct {
	host, port, at string
	// https is false for http and protocol-relative addresses.
	https bool
}

// hostPort cuts the lower-cased host and the port out of an address. It does
// not use url.Parse, which refuses a placeholder such as <workspace>.
func hostPort(addr string) (string, string) {
	_, rest, _ := strings.Cut(addr, "//")
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	rest = rest[strings.LastIndex(rest, "@")+1:]
	// The punctuation and bold marks around a bare URL.
	rest = strings.TrimRight(rest, ".,;:*")
	// The closing bracket of an <https://host> autolink.
	if strings.HasSuffix(rest, ">") && !strings.Contains(rest, "<") {
		rest = strings.TrimSuffix(rest, ">")
	}
	host, port, _ := strings.Cut(rest, ":")
	return strings.ToLower(host), port
}

// pageRefs returns every address the playbook names, in its steps and
// outside them: the assistant reads the whole page. A link is read by its
// destination, never its text.
func pageRefs(p Playbook) []hostRef {
	var out []hostRef
	add := func(at, addr string) {
		host, port := hostPort(addr)
		https := strings.HasPrefix(strings.ToLower(addr), "https://")
		out = append(out, hostRef{host: host, port: port, at: at, https: https})
	}
	for _, m := range mdLink.FindAllStringSubmatch(p.Text, -1) {
		dest := m[1]
		if strings.HasPrefix(dest, "<") {
			dest = strings.TrimSuffix(dest[1:], ">")
		}
		if low := strings.ToLower(dest); strings.HasPrefix(low, "//") || stepURL.MatchString(low) {
			add(refLink, dest)
		}
	}
	for _, line := range strings.Split(mdLink.ReplaceAllString(p.Text, " "), "\n") {
		for i, part := range strings.Split(line, "`") {
			at := refBare
			if i%2 == 1 {
				at = refCode
			}
			for _, addr := range stepURL.FindAllString(part, -1) {
				add(at, addr)
			}
		}
	}
	return out
}

// referenceLinks returns the playbook's reference-style links and link
// definitions. The syntax is not allowed, so the host check never has to
// resolve one.
func referenceLinks(p Playbook) []string {
	text := inlineCode.ReplaceAllString(p.Text, " ")
	out := refLinkUse.FindAllString(text, -1)
	for _, def := range refLinkDef.FindAllString(text, -1) {
		out = append(out, strings.TrimSpace(def))
	}
	return out
}

// covers reports whether a grant of domains reaches host: an entry or a
// subdomain of one.
func covers(domains []string, host string) bool {
	return slices.ContainsFunc(domains, func(d string) bool {
		return host == d || strings.HasSuffix(host, "."+d)
	})
}

// uncoveredHosts returns, sorted, the hosts the playbook names that the
// browser will not open and no exception allows: an address outside domains,
// a host with a placeholder, a page that is not https, or one on a port other
// than 443 (returned as host:port).
func uncoveredHosts(p Playbook) []string {
	var out []string
	for _, r := range pageRefs(p) {
		opens := r.https && !strings.ContainsAny(r.host, "<>")
		switch {
		case r.at == refCode && slices.Contains(valueHosts[p.ID], r.host):
		case !opens || !(covers(p.Domains, r.host) || slices.Contains(signInHosts[p.ID], r.host)):
			out = append(out, r.host)
		case r.port != "" && r.port != "443":
			out = append(out, r.host+":"+r.port)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// staleExceptions returns the "id host" entries of an exception map that name
// no playbook, or a host that playbook no longer names; with at set,
// the host must appear in that place.
func staleExceptions(pbs []Playbook, exceptions map[string][]string, at string) []string {
	var out []string
	for id, hosts := range exceptions {
		var refs []hostRef
		if i := slices.IndexFunc(pbs, func(p Playbook) bool { return p.ID == id }); i >= 0 {
			refs = pageRefs(pbs[i])
		}
		for _, h := range hosts {
			if !slices.ContainsFunc(refs, func(r hostRef) bool { return r.host == h && (at == "" || r.at == at) }) {
				out = append(out, id+" "+h)
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestConnectPlaybooks_EveryStepHostIsGranted(t *testing.T) {
	pbs := all(t)
	for _, p := range pbs {
		if bad := uncoveredHosts(p); len(bad) > 0 {
			t.Errorf("%s: the page names %v, which the browser will not open with these domains", p.ID, bad)
		}
		if refs := referenceLinks(p); len(refs) > 0 {
			t.Errorf("%s: reference-style links %v; write [text](url)", p.ID, refs)
		}
	}
	if stale := staleExceptions(pbs, valueHosts, refCode); len(stale) > 0 {
		t.Errorf("stale valueHosts entries: %v", stale)
	}
	if stale := staleExceptions(pbs, signInHosts, ""); len(stale) > 0 {
		t.Errorf("stale signInHosts entries: %v", stale)
	}

	// The fixtures are the calendar playbook (valueHosts has
	// caldav.icloud.com for it) granting api.example.com.
	for _, c := range []struct {
		name, step string
		want       []string
	}{
		{"covered and subdomain", "open https://api.example.com/a and [b](https://eu.api.example.com).", nil},
		{"upper case", "open HTTPS://API.Example.Com/a.", nil},
		{"not covered", "open https://other.example.com.", []string{"other.example.com"}},
		{"link destination, not text", "open [https://api.example.com/a](https://other.example.com/x).", []string{"other.example.com"}},
		{"placeholder", "open `https://<workspace>.slack.com/admin`.", []string{"<workspace>.slack.com"}},
		{"placeholder under a granted host", "open https://<team>.api.example.com.", []string{"<team>.api.example.com"}},
		{"placeholder link", "open [it](https://<workspace>.slack.com/admin).", []string{"<workspace>.slack.com"}},
		{"autolink", "open <https://api.example.com>.", nil},
		{"http link", "open [it](http://api.example.com).", []string{"api.example.com"}},
		{"protocol-relative link", "open [it](//other.example.com/x).", []string{"other.example.com"}},
		{"http in code", "save `http://127.0.0.1:<port>/callback`.", []string{"127.0.0.1"}},
		{"value in code", "type `https://caldav.icloud.com`.", nil},
		{"value host as a link", "open [it](https://caldav.icloud.com/x).", []string{"caldav.icloud.com"}},
		{"value host as a bare URL", "open https://caldav.icloud.com/x.", []string{"caldav.icloud.com"}},
		{"other port", "open https://api.example.com:8443/admin.", []string{"api.example.com:8443"}},
		{"other port in a link", "open [it](https://api.example.com:8443).", []string{"api.example.com:8443"}},
		{"port 443", "open https://api.example.com:443/a and https://api.example.com:443.", nil},
		{"bold", "open **https://api.example.com** and **https://other.example.com**.", []string{"other.example.com"}},
	} {
		p := fixture(t, "calendar", "api.example.com", "**Agent:** "+c.step)
		if got := uncoveredHosts(p); !slices.Equal(got, c.want) {
			t.Errorf("%s: uncoveredHosts = %v, want %v", c.name, got, c.want)
		}
	}

	// Outside the numbered steps: the lede, "Before you start" and
	// troubleshooting.
	outside := strings.NewReplacer(
		"Lede.", "See https://lede.example.org.",
		"An account.", "An account at [the site](https://before.example.org/x).",
		"**Busy.** Wait.", "**Busy.** Open https://trouble.example.org.",
	).Replace(page("service: calendar\ndomains: api.example.com\ntools: connect_status", "1. **Agent:** call `connect_status`."))
	p, err := parse("calendar", "connect/calendar.md", outside)
	if err != nil {
		t.Fatal(err)
	}
	wantOutside := []string{"before.example.org", "lede.example.org", "trouble.example.org"}
	if got := uncoveredHosts(p); !slices.Equal(got, wantOutside) {
		t.Errorf("outside the steps: uncoveredHosts = %v, want %v", got, wantOutside)
	}

	for _, c := range []struct {
		name, step string
		want       []string
	}{
		{"reference use", "open [the console][console].", []string{"[the console][console]"}},
		{"reference definition", "open it.\n\n[console]: https://api.example.com", []string{"[console]: https://api.example.com"}},
		{"inline code is not a link", "read `scopes[0][1]`.", nil},
	} {
		p := fixture(t, "calendar", "api.example.com", "**Agent:** "+c.step)
		if got := referenceLinks(p); !slices.Equal(got, c.want) {
			t.Errorf("%s: referenceLinks = %q, want %q", c.name, got, c.want)
		}
	}

	fix := []Playbook{fixture(t, "calendar", "api.example.com", "**Agent:** open https://caldav.icloud.com.")}
	exceptions := map[string][]string{"calendar": {"caldav.icloud.com", "gone.example.com"}, "no-such": {"a.example.com"}}
	want := []string{"calendar gone.example.com", "no-such a.example.com"}
	if got := staleExceptions(fix, exceptions, ""); !slices.Equal(got, want) {
		t.Errorf("staleExceptions = %v, want %v", got, want)
	}
	// A value host that is no longer in inline code is stale too.
	want = []string{"calendar caldav.icloud.com", "calendar gone.example.com", "no-such a.example.com"}
	if got := staleExceptions(fix, exceptions, refCode); !slices.Equal(got, want) {
		t.Errorf("staleExceptions in code = %v, want %v", got, want)
	}
}

// knownSignInHosts are the vendors' sign-in pages; a grant of one would let
// the assistant read and type where the owner signs in.
var knownSignInHosts = []string{
	"accounts.google.com", "login.microsoftonline.com", "login.live.com",
	"id.atlassian.com", "auth.atlassian.com", "appleid.apple.com", "account.apple.com", "idmsa.apple.com",
}

// grantedSignInHosts returns the playbook's domains that are a sign-in host
// or a subdomain of one.
func grantedSignInHosts(p Playbook) []string {
	var out []string
	for _, d := range p.Domains {
		if covers(knownSignInHosts, d) {
			out = append(out, d)
		}
	}
	return out
}

func TestConnectPlaybooks_NoSignInHostGranted(t *testing.T) {
	for _, p := range all(t) {
		if bad := grantedSignInHosts(p); len(bad) > 0 {
			t.Errorf("%s: %v are sign-in hosts", p.ID, bad)
		}
	}
	p := fixture(t, "acme", "accounts.google.com, eu.id.atlassian.com, account.apple.com, auth.atlassian.com, support.google.com",
		"**Agent:** call `connect_status`.")
	want := []string{"accounts.google.com", "eu.id.atlassian.com", "account.apple.com", "auth.atlassian.com"}
	if got := grantedSignInHosts(p); !slices.Equal(got, want) {
		t.Errorf("grantedSignInHosts = %v, want %v", got, want)
	}
}

// fixture parses a one-step playbook with the given id and domains.
func fixture(t *testing.T, id, domains, step string) Playbook {
	t.Helper()
	block := "service: calendar\ndomains: " + domains + "\ntools: connect_status"
	p, err := parse(id, "connect/"+id+".md", page(block, "1. "+step))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
