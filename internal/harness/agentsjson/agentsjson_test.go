package agentsjson

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
)

// The bundled agent_capabilities.json (both copies) and the Desktop's two
// generated Swift files are what the registry generates: `make gen-agents`
// rewrites them, `make gen-interface-check` fails on a stale one.
func TestGenAgentsUpToDate(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	stale, err := Sync(root, false)
	require.NoError(t, err)
	assert.Empty(t, stale, "run make gen-agents")
}

// Sync writes every stale copy, a missing one too, and a second run finds
// nothing to do.
func TestGenAgentsSyncWrites(t *testing.T) {
	root := t.TempDir()
	for _, rel := range GeneratedPaths() {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, CapabilitiesFiles[0]), []byte("{}"), 0o644))
	stale, err := Sync(root, true)
	require.NoError(t, err)
	assert.Equal(t, GeneratedPaths(), stale)
	stale, err = Sync(root, false)
	require.NoError(t, err)
	assert.Empty(t, stale)
	// A copy whose folder is missing is an error, never a silent skip.
	_, err = Sync(filepath.Join(root, "nowhere"), true)
	assert.Error(t, err)
}

// Every module with a session carries its session profile, and the one a
// Desktop launches itself carries a recipe; a LaunchViaCLI module has none.
func TestStaticRowsFromModules(t *testing.T) {
	d := Static()
	assert.Equal(t, Version, d.V)
	require.Len(t, d.Harnesses, len(harness.All()))
	for _, r := range d.Harnesses {
		assert.Equal(t, r.Roles.Session, r.Session != nil, r.ID)
		assert.Equal(t, r.Roles.Session, r.Caps.Session != nil, r.ID)
		assert.Equal(t, r.Roles.LLM, r.Caps.LLM != nil, r.ID)
		h, err := harness.Lookup(harness.ID(r.ID))
		require.NoError(t, err)
		assert.Equal(t, h.Caps().Unguarded, r.Caps.Unguarded, r.ID)
		_, prepares := harness.As[harness.SessionPreparer](h)
		assert.Equal(t, prepares, r.Caps.PreparesSession, r.ID)
		if r.Caps.LaunchViaCLI {
			assert.Nil(t, r.Launch, r.ID)
		}
		assert.Nil(t, r.Setup.Found, "the bundled rows carry no machine state")
		assert.Nil(t, r.Setup.Auth, r.ID)
		if r.Caps.AssistantConnectors {
			assert.Contains(t, r.ToolClasses, ConnectorCallToolOf(r), r.ID)
		}
	}
}

// A row with assistant connectors carries the Settings section's copy and
// the config key and server prefix the Desktop's switches use; a row
// without them carries none (plan Task 10: Swift names no harness).
func TestStaticRowsCarryConnectorsData(t *testing.T) {
	for _, r := range Static().Harnesses {
		if !r.Caps.AssistantConnectors {
			assert.Nil(t, r.Connectors, r.ID)
			continue
		}
		c := r.Connectors
		if !assert.NotNil(t, c, r.ID) {
			continue
		}
		for name, v := range map[string]string{"title": c.Title, "footer": c.Footer, "empty": c.Empty, "off": c.Off,
			"connect_label": c.ConnectLabel, "connect_url": c.ConnectURL, "list_error": c.ListError,
			"switches_error": c.SwitchesError, "config_key": c.ConfigKey, "server_prefix": c.ServerPrefix} {
			assert.NotEmpty(t, v, "%s %s", r.ID, name)
		}
	}
}

// Every session row carries what the Desktop's setup, composer and launch
// read from it (plan Task 10: Swift names no harness), and a row with plan
// usage carries its panel's storage and messages.
func TestStaticRowsCarryTheDesktopsData(t *testing.T) {
	for _, r := range Static().Harnesses {
		if r.Roles.Session {
			// The Desktop writes agents.<id>.path, the key config.AgentPath
			// reads first; the legacy key is config's own fallback.
			assert.Equal(t, config.AgentPathKey(r.ID), r.Setup.PathKey, r.ID)
			assert.Equal(t, config.LegacyAgentPathKey(r.ID), r.Setup.LegacyPathKey, r.ID)
			if assert.NotNil(t, r.Setup.LoginHelp, r.ID) {
				assert.NotEmpty(t, r.Setup.LoginHelp.Argv, r.ID)
				assert.True(t, (r.Setup.LoginHelp.IndentedRow == "") != (r.Setup.LoginHelp.Text == ""), r.ID)
			}
			assert.Contains(t, r.Setup.Updates, "native", r.ID)
			assert.Positive(t, r.Session.Input.PasteSettleMS, r.ID)
			assert.GreaterOrEqual(t, r.Session.Input.SettleMS, r.Session.Input.PasteSettleMS, r.ID)
		}
		if r.Launch != nil {
			assert.NotEmpty(t, r.Launch.ResumeArgs, r.ID)
			assert.Equal(t, harness.PromptPositional, r.Launch.Prompt, r.ID)
		}
		if r.PlanUsage.HasUsage {
			assert.Contains(t, []string{"legacy", "identity_scoped"}, r.PlanUsage.Storage, r.ID)
			if assert.NotNil(t, r.PlanUsage.Messages, r.ID) {
				assert.NotEmpty(t, r.PlanUsage.Messages.CLIMissing, r.ID)
			}
		}
	}
}

// noAgents is an Env that finds no real module's binary, so no test runs a
// CLI this machine happens to have.
func noAgents(t *testing.T) harness.Env {
	t.Helper()
	e := harness.Env{Overrides: map[harness.ID]harness.Override{}}
	for _, h := range harness.All() {
		e.Overrides[h.ID()] = harness.Override{Binary: func() (string, error) { return "", os.ErrNotExist }, Home: t.TempDir}
	}
	return e
}

// Live reports a missing binary as not found and keeps the configured
// default, an unknown one included.
func TestLiveSetupNotFound(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	d := Live(context.Background(), noAgents(t), Options{})
	for _, r := range d.Harnesses {
		if r.Roles.Session {
			require.NotNil(t, r.Setup.Found, r.ID)
			assert.False(t, *r.Setup.Found, r.ID)
			assert.Empty(t, r.Setup.Path, r.ID)
		}
	}
}

// ConnectorCallToolOf is the row's stored connector-call tool name.
func ConnectorCallToolOf(r Row) string {
	for name, class := range r.ToolClasses {
		if class == harness.ToolClassConnectorCall {
			return name
		}
	}
	return ""
}

// setupProbe is a module whose Setup counts the binary lookups it gets and
// calls auth, when set, for each sign-in check.
type setupProbe struct {
	lookups *int
	auth    func()
}

func (setupProbe) ID() harness.ID { return "setup-probe" }
func (setupProbe) Info() harness.Info {
	return harness.Info{Label: "setup-probe", DisplayName: "Setup probe"}
}
func (p setupProbe) Setup() harness.Setup { return p }
func (setupProbe) Caps() harness.Caps     { return harness.Caps{} }
func (p setupProbe) Binary(harness.Env) (string, string) {
	*p.lookups++
	return "/opt/example/bin/probe-cli", "probe-cli"
}
func (setupProbe) InstallRecipe() harness.Install { return harness.Install{NPM: "@example/probe-cli"} }
func (setupProbe) LoginArgv() []string            { return []string{"probe-cli", "login"} }
func (p setupProbe) AuthStatus(context.Context, harness.Env) harness.AuthState {
	if p.auth != nil {
		p.auth()
	}
	return harness.AuthSignedIn
}

func probeRow(t *testing.T, d Doc) map[string]any {
	t.Helper()
	b, err := Marshal(d)
	require.NoError(t, err)
	var doc struct {
		Harnesses []map[string]any `json:"harnesses"`
	}
	require.NoError(t, json.Unmarshal(b, &doc))
	for _, r := range doc.Harnesses {
		if r["id"] == "setup-probe" {
			return r["setup"].(map[string]any)
		}
	}
	t.Fatal("no setup-probe row")
	return nil
}

// The static rows are module metadata only: no binary lookup on this host,
// the sign-in argv as the module declares it (command name first).
func TestStaticRowsLookUpNoBinary(t *testing.T) {
	lookups := 0
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups}))
	setup := probeRow(t, Static())
	assert.Zero(t, lookups, "the bundled document must not depend on the host")
	assert.Equal(t, map[string]any{"argv": []any{"probe-cli", "login"}}, setup["login"])
}

// The setup block has the spec's shape ("Data to Swift"): install ways as
// brew_cask/npm/native with null for a way the module does not offer; the
// version is null (nothing probes it); the live document adds found, path
// and auth {state, detail} (detail null: no module reports one), the static
// one carries none of them.
func TestSetupShapeMatchesSpec(t *testing.T) {
	lookups := 0
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups}))
	static := probeRow(t, Static())
	assert.Equal(t, map[string]any{"brew_cask": nil, "npm": "@example/probe-cli", "native": nil}, static["install"])
	assert.Contains(t, static, "version")
	assert.Nil(t, static["version"])
	for _, k := range []string{"found", "path", "auth"} {
		assert.NotContains(t, static, k)
	}
	live := probeRow(t, Live(context.Background(), noAgents(t), Options{}))
	assert.Equal(t, true, live["found"])
	assert.Equal(t, "/opt/example/bin/probe-cli", live["path"])
	assert.Contains(t, live, "version")
	assert.Nil(t, live["version"])
	assert.Equal(t, map[string]any{"state": "signed_in", "detail": nil}, live["auth"])
	assert.Equal(t, 1, lookups, "the live document looks the binary up once, for its status")
}

// SkipAuth asks no module for its sign-in state; the rest of the document is
// the same.
func TestLiveSkipAuth(t *testing.T) {
	lookups, asked := 0, false
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups, auth: func() { asked = true }}))
	e := noAgents(t)
	d := Live(context.Background(), e, Options{SkipAuth: true})
	assert.False(t, asked)
	assert.Equal(t, 1, lookups)
	assert.NotContains(t, probeRow(t, d), "auth")
	full := Live(context.Background(), e, Options{})
	assert.True(t, asked)
	for i := range full.Harnesses {
		full.Harnesses[i].Setup.Auth = nil
	}
	assert.Equal(t, full, d)
}

// blockedProbe is a module whose binary lookup hangs until free is closed.
type blockedProbe struct {
	setupProbe
	free chan struct{}
}

func (blockedProbe) ID() harness.ID         { return "blocked-probe" }
func (p blockedProbe) Setup() harness.Setup { return p }
func (p blockedProbe) Binary(harness.Env) (string, string) {
	<-p.free
	return "", "probe-cli"
}

// The modules are asked at once: one stuck in its lookup holds up none of
// those after it, and the rows keep the registry's order.
func TestLiveProbesConcurrently(t *testing.T) {
	free, reached, lookups := make(chan struct{}), make(chan struct{}), 0
	t.Cleanup(harness.RegisterTemporary(blockedProbe{free: free}))
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups, auth: func() { close(reached) }}))
	e := noAgents(t)
	got := make(chan Doc, 1)
	go func() { got <- Live(context.Background(), e, Options{}) }()
	<-reached // while the earlier module still blocks
	close(free)
	var ids, want []string
	for _, r := range (<-got).Harnesses {
		ids = append(ids, r.ID)
	}
	for _, h := range harness.All() {
		want = append(want, string(h.ID()))
	}
	assert.Equal(t, want, ids)
	assert.Equal(t, []string{"blocked-probe", "setup-probe"}, ids[len(ids)-2:])
}

// The primary agent and provider are the first registered module with the
// role, whatever the owner configured: the Desktop's stand-in for "the
// built-in first agent", where the default is the owner's choice.
func TestPrimaryIsTheRegistrysFirstNotTheConfigured(t *testing.T) {
	var firstSession, firstLLM string
	for _, r := range Static().Harnesses {
		if r.Roles.Session && firstSession == "" {
			firstSession = r.ID
		}
		if r.Roles.LLM && firstLLM == "" {
			firstLLM = r.ID
		}
	}
	require.NotEmpty(t, firstSession)
	require.NotEmpty(t, firstLLM)
	d := Static()
	assert.Equal(t, firstSession, d.PrimaryAgent)
	assert.Equal(t, firstLLM, d.PrimaryProvider)

	cfg := &config.Config{}
	cfg.Workbench.DefaultAgent = "codex"
	cfg.AI.Provider = "codex"
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	e := noAgents(t)
	e.Config = cfg
	live := Live(context.Background(), e, Options{})
	assert.Equal(t, "codex", live.DefaultAgent)
	assert.Equal(t, firstSession, live.PrimaryAgent)
	assert.Equal(t, firstLLM, live.PrimaryProvider)
}

// A hyphenated id (Go allows `-`) becomes a valid Swift member name; the
// stored id stays the raw string.
func TestSwiftFixtureNamesAreSwiftIdentifiers(t *testing.T) {
	d := Doc{DefaultAgent: "sample-agent", PrimaryAgent: "sample-agent", Harnesses: []Row{
		{ID: "sample-agent", Roles: Roles{Session: true}},
		{ID: "x2-b-c", Roles: Roles{Session: true}},
	}}
	out, err := swiftFixture(d)
	require.NoError(t, err)
	src := string(out)
	assert.Contains(t, src, `package static let sampleAgent = AgentKind(registryID: "sample-agent")`)
	assert.Contains(t, src, `package static let sampleAgent = TerminalSession.Kind.agent(.sampleAgent)`)
	assert.Contains(t, src, `package static let x2BC = AgentKind(registryID: "x2-b-c")`)
	assert.NotContains(t, src, "let sample-agent")

	// Two ids that would share a member name are an error, never a file
	// that does not compile.
	_, err = swiftFixture(Doc{Harnesses: []Row{
		{ID: "a-b", Roles: Roles{Session: true}}, {ID: "a--b", Roles: Roles{Session: true}},
	}})
	assert.Error(t, err)
	// A Swift keyword is escaped.
	out, err = swiftFixture(Doc{Harnesses: []Row{{ID: "default", Roles: Roles{Session: true}}}})
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(out), "package static let `default` = AgentKind"), string(out))
}

// An id that spells a member the production types already have (`primary`,
// `allCases`, …) gets its own name, never a redeclaration that does not
// compile.
func TestSwiftFixtureNamesAvoidProductionMembers(t *testing.T) {
	out, err := swiftFixture(Doc{Harnesses: []Row{
		{ID: "primary", Roles: Roles{Session: true}}, {ID: "all-cases", Roles: Roles{Session: true}},
		{ID: "shell", Roles: Roles{Session: true}},
	}})
	require.NoError(t, err)
	src := string(out)
	assert.Contains(t, src, `package static let primaryAgent = AgentKind(registryID: "primary")`)
	assert.Contains(t, src, `package static let allCasesAgent = AgentKind(registryID: "all-cases")`)
	assert.Contains(t, src, `package static let shellAgent = TerminalSession.Kind.agent(.shellAgent)`)
	for _, name := range []string{"primary", "allCases", "shell"} {
		assert.NotContains(t, src, "package static let "+name+" =")
	}
	// The renamed member may still meet another id's name: an error.
	_, err = swiftFixture(Doc{Harnesses: []Row{
		{ID: "primary", Roles: Roles{Session: true}}, {ID: "primary-agent", Roles: Roles{Session: true}},
	}})
	assert.Error(t, err)
}

// The AIProvider and PlanUsageProvider constants are named as the session
// kinds are: lower camel case, a production member's name renamed.
func TestSwiftFixtureProviderNames(t *testing.T) {
	out, err := swiftFixture(Doc{Harnesses: []Row{
		{ID: "x-llm", Roles: Roles{Session: true, LLM: true}, PlanUsage: harness.PlanUsageCopy{HasUsage: true}},
		{ID: "primary", Roles: Roles{LLM: true}, PlanUsage: harness.PlanUsageCopy{HasUsage: true}},
	}})
	require.NoError(t, err)
	src := string(out)
	assert.Contains(t, src, `package static let xLlm = AIProvider(registryID: "x-llm")`)
	assert.Contains(t, src, `package static let primaryAgent = AIProvider(registryID: "primary")`)
	assert.Contains(t, src, `package static let xLlm = PlanUsageProvider(registryID: "x-llm")`)
	assert.Contains(t, src, `package static let primaryAgent = PlanUsageProvider(registryID: "primary")`)
	assert.NotContains(t, src, "let x-llm")
}

// swiftReservedMembers holds every static member and enum case the types
// the fixture extends declare in the Desktop's sources, read from them.
func TestSwiftReservedMembersCoverTheExtendedTypes(t *testing.T) {
	declared := swiftDeclaredMembers(t, filepath.Join("..", "..", "..", "WatchtowerDesktop", "Sources"))
	require.NotEmpty(t, declared["AgentKind"], "AgentKind's declaration was found")
	require.NotEmpty(t, declared["TerminalSession.Kind"], "TerminalSession.Kind's declaration was found")
	require.NotEmpty(t, declared["AIProvider"], "AIProvider's declaration was found")
	require.NotEmpty(t, declared["PlanUsageProvider"], "PlanUsageProvider's declaration was found")
	for typ, names := range declared {
		for _, name := range names {
			assert.True(t, swiftReservedMembers[name], "%s.%s is not in swiftReservedMembers", typ, name)
		}
	}
}

// swiftDeclaredMembers reads the static members and enum cases of AgentKind,
// TerminalSession.Kind, AIProvider and PlanUsageProvider (their declarations
// and extensions) under root.
func swiftDeclaredMembers(t *testing.T, root string) map[string][]string {
	t.Helper()
	opens := map[string]*regexp.Regexp{
		"AgentKind":            regexp.MustCompile(`(?m)^\s*(?:package |public )?(?:struct|extension) AgentKind\b[^{]*\{`),
		"TerminalSession.Kind": regexp.MustCompile(`(?m)^\s*(?:package |public )?(?:enum Kind\b|extension TerminalSession\.Kind\b)[^{]*\{`),
		"AIProvider":           regexp.MustCompile(`(?m)^\s*(?:package |public )?(?:struct|extension) AIProvider\b[^{]*\{`),
		"PlanUsageProvider":    regexp.MustCompile(`(?m)^\s*(?:package |public )?(?:struct|extension) PlanUsageProvider\b[^{]*\{`),
	}
	member := regexp.MustCompile(`(?m)^\s*(?:@\w+\s+)*(?:package |public |internal |private |fileprivate )?static (?:let|var|func) (\w+)`)
	enumCase := regexp.MustCompile(`(?m)^\s*case (\w+)\s*(?:\(|,|$)`)
	out := map[string][]string{}
	dir, err := os.OpenRoot(root)
	require.NoError(t, err)
	defer func() { _ = dir.Close() }()
	sources := dir.FS()
	err = fs.WalkDir(sources, ".", func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(path, ".swift") {
			return err
		}
		data, err := fs.ReadFile(sources, path)
		if err != nil {
			return err
		}
		src := string(data)
		for typ, open := range opens {
			if typ == "TerminalSession.Kind" && !strings.Contains(src, "struct TerminalSession") &&
				!strings.Contains(src, "extension TerminalSession.Kind") {
				continue
			}
			for _, loc := range open.FindAllStringIndex(src, -1) {
				body := swiftBlock(src, loc[1]-1)
				for _, m := range member.FindAllStringSubmatch(body, -1) {
					out[typ] = append(out[typ], m[1])
				}
				for _, m := range enumCase.FindAllStringSubmatch(body, -1) {
					out[typ] = append(out[typ], m[1])
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	return out
}

// swiftBlock is src's braced block opening at open, its outer braces kept.
func swiftBlock(src string, open int) string {
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open : i+1]
			}
		}
	}
	return src[open:]
}
