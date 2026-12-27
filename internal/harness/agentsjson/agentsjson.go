// Package agentsjson builds the harness registry's JSON for the Swift side
// (spec 2026-12-13-harness-modules-design "Data to Swift"): the document
// `watchtower agents --json` prints, and the files `make gen-agents` writes:
// the bundled agent_capabilities.json, and for the Go provider tables the
// modules' own provider rows. Every value comes from
// a registered module (harness.Info, Caps, Setup and Presentation); this
// package names no harness.
package agentsjson

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
)

// Version is the document's schema version (`v`). A field added to a row
// keeps it; a field removed or changed in meaning bumps it.
const Version = 1

// Doc is the registry document.
type Doc struct {
	V               int    `json:"v"`
	DefaultAgent    string `json:"default_agent"`
	DefaultProvider string `json:"default_provider"`
	// PrimaryAgent and PrimaryProvider are the first registered module
	// with the session and the LLM role: the built-in first agent, the same
	// whatever the owner configured (the Default* fields are the owner's
	// choice).
	PrimaryAgent    string `json:"primary_agent"`
	PrimaryProvider string `json:"primary_provider"`
	Harnesses       []Row  `json:"harnesses"`
}

// Row is one registered module.
type Row struct {
	ID          string                  `json:"id"`
	Label       string                  `json:"label"`
	DisplayName string                  `json:"display_name"`
	ProductName string                  `json:"product_name"`
	Tag         string                  `json:"tag"`
	Icon        string                  `json:"icon"`
	Tint        string                  `json:"tint"`
	DocsURL     string                  `json:"docs_url"`
	WireAgent   string                  `json:"wire_agent"`
	Roles       Roles                   `json:"roles"`
	Caps        Caps                    `json:"caps"`
	Setup       Setup                   `json:"setup"`
	Session     *harness.SessionProfile `json:"session,omitempty"`
	// LaunchPending is why no session of this agent can be started yet, ""
	// for one that can (harness.LaunchPending). Never omitted: a reader that
	// fills missing keys from an older bundled row must see the "".
	LaunchPending string `json:"launch_pending"`
	// Launch is the session argv recipe of a module the Desktop launches
	// itself; nil for one it asks `workbench launch-args` for, or that runs
	// no session.
	Launch      *Launch               `json:"launch,omitempty"`
	PlanUsage   harness.PlanUsageCopy `json:"plan_usage"`
	Copy        harness.Copy          `json:"copy"`
	ToolClasses map[string]string     `json:"tool_classes,omitempty"`
	// Connectors is set only on the row whose caps carry
	// assistant_connectors.
	Connectors *harness.ConnectorsCopy `json:"connectors,omitempty"`
}

// Roles is which facets the module plays.
type Roles struct {
	Session bool `json:"session"`
	LLM     bool `json:"llm"`
}

// Caps is the module's full capability row.
type Caps struct {
	Session             *harness.SessionCaps `json:"session,omitempty"`
	LLM                 *caps.Capabilities   `json:"llm,omitempty"`
	LaunchViaCLI        bool                 `json:"launch_via_cli"`
	AssistantConnectors bool                 `json:"assistant_connectors"`
	Quota               bool                 `json:"quota"`
	// Unguarded: Watchman takes no session of it (harness.Caps.Unguarded).
	Unguarded bool `json:"unguarded"`
	// PreparesSession: launch-args prepares files for one session
	// (harness.SessionPreparer).
	PreparesSession bool `json:"prepares_session,omitempty"`
	// HookPlugin: a plugin of ours runs its hooks, and the session's run marks
	// itself (harness.Caps.HookPlugin).
	HookPlugin bool `json:"hook_plugin,omitempty"`
	// ReportsToolCalls: its hooks report each tool call's start and end
	// (harness.ToolCallReporter).
	ReportsToolCalls bool `json:"reports_tool_calls,omitempty"`
}

// Setup is how the module's CLI is installed and signed in to; Found,
// Path and Auth are this machine's answer, set only in the live document
// (the bundled file carries no machine state).
type Setup struct {
	Found *bool  `json:"found,omitempty"`
	Path  string `json:"path,omitempty"`
	// Version is the CLI's version: null, nothing probes it yet (a probe
	// would start the CLI on every `agents --json`).
	Version *string `json:"version"`
	Install Install `json:"install"`
	Login   Login   `json:"login"`
	Auth    *Auth   `json:"auth,omitempty"`
	// PathKey, LegacyPathKey, LoginHelp, LoginNote and Updates are
	// harness.SetupCopy: how the Desktop's onboarding saves a picked binary
	// (and reads one saved before agents.<id>.path), checks the sign-in
	// command and updates the CLI.
	PathKey       string                    `json:"path_key,omitempty"`
	LegacyPathKey string                    `json:"legacy_path_key,omitempty"`
	LoginHelp     *harness.LoginHelp        `json:"login_help,omitempty"`
	LoginNote     string                    `json:"login_note,omitempty"`
	Updates       map[string]harness.Update `json:"updates,omitempty"`
}

// Install is the ways the CLI installs; null for a way the module does not
// offer.
type Install struct {
	BrewCask *string `json:"brew_cask"`
	NPM      *string `json:"npm"`
	Native   *string `json:"native"`
}

// Login is the sign-in argv, binary first; empty when none is needed.
type Login struct {
	Argv []string `json:"argv"`
}

// Auth is the sign-in state (harness.AuthState); Detail is null, no
// module reports one yet.
type Auth struct {
	State  string  `json:"state"`
	Detail *string `json:"detail"`
}

// Launch is a harness.LaunchRecipe on the wire.
type Launch struct {
	Binary     string   `json:"binary"`
	Args       []string `json:"args"`
	ResumeArgs []string `json:"resume_args,omitempty"`
	Prompt     string   `json:"prompt,omitempty"`
}

// Static is the registry with no machine state: the bundled file's rows.
func Static() Doc {
	return withPrimary(Doc{V: Version, DefaultAgent: string(harness.DefaultID), DefaultProvider: config.DefaultAIProvider,
		Harnesses: rows()})
}

// withPrimary is d with PrimaryAgent and PrimaryProvider set from its rows.
func withPrimary(d Doc) Doc {
	for _, r := range d.Harnesses {
		if r.Roles.Session && d.PrimaryAgent == "" {
			d.PrimaryAgent = r.ID
		}
		if r.Roles.LLM && d.PrimaryProvider == "" {
			d.PrimaryProvider = r.ID
		}
	}
	return d
}

// authBudget is how long all sign-in probes of one Live may take together,
// counted once every binary is looked up. A signed-in Copilot probe takes
// about 7 s (testdata/capture-1.0.125). Tests shorten it.
var authBudget = 10 * time.Second

// loginShellTimeout caps each login shell of one Live's binary lookups. Only
// this document's lookups are capped: the daemon and every start wait for
// Claude's and Codex's shells. Tests shorten it.
var loginShellTimeout = harness.LoginShellTimeout

// lookupLimit covers the login shells of one Live's binary lookups, even one
// after another: five (Claude Code one, Codex two, OpenCode one, Copilot one),
// each gone after harness.LoginShellTimeout plus LoginShellReap, 6 s. It does
// not cover OpenCode's `--version` calls on top, up to 6 s for each candidate
// binary: with one, the sum one after another is 36 s. The lookups run at
// once, so the longest is what counts: Codex 12 s, OpenCode 6 s plus 6 s for
// each candidate. A hung call ends OpenCode's search; only OpenCode 1
// installs that answer slowly add up, and five of them pass the limit. The
// Desktop's AgentRegistryLoader.timeout must stay above lookupLimit plus
// authBudget.
const lookupLimit = 30 * time.Second

// Live is the registry as this machine sees it: the configured defaults and
// each module's binary and sign-in state, read through e. ctx ends the login
// shells and the probes; the rows read before it ended are not trustworthy.
func Live(ctx context.Context, e harness.Env) Doc { return live(ctx, e, true) }

// LivePaths is Live without the sign-in state: auth stays out of the rows,
// so no module runs its sign-in probe (a child process for some, seconds
// long). For the plain-text `agents` list, which never shows auth.
func LivePaths(ctx context.Context, e harness.Env) Doc { return live(ctx, e, false) }

func live(ctx context.Context, e harness.Env, auth bool) Doc {
	d := Static()
	if h, err := harness.Resolve("", e.Config); err == nil {
		d.DefaultAgent = string(h.ID())
	} else if e.Config != nil {
		d.DefaultAgent = e.Config.Workbench.DefaultAgent // an unknown default stays visible, never replaced
	}
	if e.Config != nil && e.Config.AI.Provider != "" {
		d.DefaultProvider = e.Config.AI.Provider
	}
	e.LoginShell = &harness.LoginShellLimit{Ctx: ctx, Timeout: loginShellTimeout}
	// Every module is looked up at once, so one that is slow (a login shell, a
	// version call) does not add to the others; e is only read.
	found := make([]string, len(d.Harnesses))
	eachSetup(d.Harnesses, func(i int, m harness.Setup) {
		path, _ := m.Binary(e)
		found[i] = path
		s := &d.Harnesses[i].Setup
		ok := path != "" && filepath.IsAbs(path)
		s.Found = &ok
		if ok {
			s.Path = path
		}
	})
	if !auth {
		return d
	}
	// The probes get the binaries just found instead of looking them up again,
	// so a slow lookup takes nothing from their budget. A probe past the budget
	// ends as unknown (Setup.AuthStatus reads ctx): one hung CLI never costs
	// the caller the other rows.
	binaries := map[harness.ID]string{}
	for i, r := range d.Harnesses {
		binaries[harness.ID(r.ID)] = found[i]
	}
	e.Overrides = withBinaries(e.Overrides, binaries)
	ctx, cancel := context.WithTimeout(ctx, authBudget)
	defer cancel()
	eachSetup(d.Harnesses, func(i int, m harness.Setup) {
		d.Harnesses[i].Setup.Auth = &Auth{State: string(m.AuthStatus(ctx, e))}
	})
	return d
}

// eachSetup calls f at once for every row whose module has a Setup, with the
// row's index, and waits for all of them.
func eachSetup(rows []Row, f func(i int, m harness.Setup)) {
	var wg sync.WaitGroup
	for i := range rows {
		h, err := harness.Lookup(harness.ID(rows[i].ID))
		if err != nil || h.Setup() == nil {
			continue
		}
		m := h.Setup()
		wg.Go(func() { f(i, m) })
	}
	wg.Wait()
}

// withBinaries is o with each module's lookup answered by found.
func withBinaries(o map[harness.ID]harness.Override, found map[harness.ID]string) map[harness.ID]harness.Override {
	out := make(map[harness.ID]harness.Override, len(found))
	maps.Copy(out, o)
	for id, path := range found {
		v := out[id]
		v.Binary = func() (string, error) {
			if path == "" {
				return "", errors.New("no binary found")
			}
			return path, nil
		}
		out[id] = v
	}
	return out
}

func rows() []Row {
	out := []Row{}
	for _, h := range harness.All() {
		info, c := h.Info(), h.Caps()
		_, session := harness.As[harness.SessionAgent](h)
		_, llm := harness.As[harness.LLM](h)
		_, prepares := harness.As[harness.SessionPreparer](h)
		tools, reports := harness.As[harness.ToolCallReporter](h)
		r := Row{ID: string(h.ID()), Label: info.Label, DisplayName: info.DisplayName, ProductName: info.ProductName,
			Tag: info.Tag, Icon: info.Icon, Tint: info.Tint, DocsURL: info.DocsURL, WireAgent: info.WireAgent,
			Roles: Roles{Session: session, LLM: llm},
			Caps: Caps{LaunchViaCLI: c.LaunchViaCLI, AssistantConnectors: c.AssistantConnectors, Quota: c.Quota, Unguarded: c.Unguarded,
				PreparesSession: prepares, HookPlugin: c.HookPlugin, ReportsToolCalls: reports && tools.ReportsToolCalls()}}
		if p, ok := harness.As[harness.LaunchPending](h); ok {
			r.LaunchPending = p.LaunchPending()
		}
		if session {
			sc := c.Session
			r.Caps.Session = &sc
		}
		if llm {
			lc := c.LLM
			r.Caps.LLM = &lc
		}
		if s := h.Setup(); s != nil {
			inst := s.InstallRecipe()
			r.Setup.Install = Install{BrewCask: orNull(inst.BrewCask), NPM: orNull(inst.NPM), Native: orNull(inst.Native)}
			r.Setup.Login.Argv = s.LoginArgv()
		}
		if p, ok := harness.As[harness.Presenter](h); ok {
			pr := p.Presentation()
			r.Session, r.PlanUsage, r.Copy, r.ToolClasses = pr.Session, pr.PlanUsage, pr.Copy, pr.ToolClasses
			r.Connectors = pr.Connectors
			r.Setup.PathKey, r.Setup.LegacyPathKey = pr.Setup.PathKey, pr.Setup.LegacyPathKey
			r.Setup.LoginHelp, r.Setup.Updates = pr.Setup.LoginHelp, pr.Setup.Updates
			r.Setup.LoginNote = pr.Setup.LoginNote
		}
		if l, ok := harness.As[harness.Launcher](h); ok && !c.LaunchViaCLI {
			rec := l.LaunchRecipe()
			r.Launch = &Launch{Binary: rec.Binary, Args: rec.Args, ResumeArgs: rec.ResumeArgs, Prompt: rec.Prompt}
		}
		out = append(out, r)
	}
	return out
}

// orNull is v, or nil (null on the wire) when it is empty.
func orNull(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// Marshal is d as `agents --json` prints it: one line.
func Marshal(d Doc) ([]byte, error) { return json.Marshal(d) }

// capabilitiesComment heads the bundled file.
const capabilitiesComment = "Generated by `make gen-agents` (internal/harness/agentsjson) from the harness registry: do not edit. " +
	"\"kinds\" and \"agents\" are the workbench session agents' registry rows and session capabilities (spec " +
	"2026-11-05-llm-transport-independence §3.5); \"v\", \"default_agent\", \"default_provider\", \"primary_agent\", \"primary_provider\" and \"harnesses\" are " +
	"`watchtower agents --json` without this machine's state (spec 2026-12-13-harness-modules-design, \"Data to Swift\"). " +
	"internal/sessionagent/agent_capabilities.json and WatchtowerKit/Sources/WatchtowerKit/Resources/agent_capabilities.json " +
	"are the same bytes (make gen-interface-check)."

type kindRow struct {
	Kind        string `json:"kind"`
	Label       string `json:"label"`
	DisplayName string `json:"display_name"`
	WireAgent   string `json:"wire_agent"`
}

type capabilitiesFile struct {
	Comment         string                         `json:"comment"`
	Kinds           []kindRow                      `json:"kinds"`
	Agents          map[string]harness.SessionCaps `json:"agents"`
	V               int                            `json:"v"`
	DefaultAgent    string                         `json:"default_agent"`
	DefaultProvider string                         `json:"default_provider"`
	PrimaryAgent    string                         `json:"primary_agent"`
	PrimaryProvider string                         `json:"primary_provider"`
	Harnesses       []Row                          `json:"harnesses"`
}

// Capabilities is the bundled agent_capabilities.json: the session rows the
// Go and Swift readers keep reading ("kinds", "agents") and the static
// registry document beside them.
func Capabilities() ([]byte, error) {
	d := Static()
	f := capabilitiesFile{Comment: capabilitiesComment, Agents: map[string]harness.SessionCaps{}, V: d.V,
		DefaultAgent: d.DefaultAgent, DefaultProvider: d.DefaultProvider, PrimaryAgent: d.PrimaryAgent,
		PrimaryProvider: d.PrimaryProvider, Harnesses: d.Harnesses}
	for _, k := range agentkind.Registry() {
		a := sessionagent.MustFor(k.Kind)
		f.Kinds = append(f.Kinds, kindRow{Kind: string(k.Kind), Label: k.Label, DisplayName: k.DisplayName, WireAgent: a.WireAgent()})
		f.Agents[string(k.Kind)] = a.Caps()
	}
	return indented(f)
}

// CapabilitiesFiles are the bundled file's paths under the repository root.
var CapabilitiesFiles = []string{
	filepath.Join("internal", "sessionagent", "agent_capabilities.json"),
	filepath.Join("WatchtowerKit", "Sources", "WatchtowerKit", "Resources", "agent_capabilities.json"),
}

// ModuleRowsFile is the rows of the modules that declare their own provider
// row, by its path under the repository root.
var ModuleRowsFile = filepath.Join("internal", "providers", "caps", "module_rows.json")

// moduleRows is ModuleRowsFile's bytes: every registered module with the
// ProviderRow facet, in registration order.
func moduleRows() ([]byte, error) {
	rows := []caps.ModuleRow{}
	for _, h := range harness.With[harness.ProviderRow]() {
		p, _ := harness.As[harness.ProviderRow](h)
		r := p.ProviderRow()
		r.ID, r.Caps = string(h.ID()), h.Caps().LLM
		rows = append(rows, r)
	}
	return indented(rows)
}

func indented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// GeneratedFiles is every file `make gen-agents` writes, by its path under
// the repository root: both bundled JSON copies, the modules' provider rows,
// the Desktop's two Swift files and the chat's sign-in commands.
func GeneratedFiles() (map[string][]byte, error) {
	capabilities, err := Capabilities()
	if err != nil {
		return nil, err
	}
	bundled, err := swiftBundled(capabilities)
	if err != nil {
		return nil, err
	}
	fixture, err := swiftFixture(Static())
	if err != nil {
		return nil, err
	}
	rows, err := moduleRows()
	if err != nil {
		return nil, err
	}
	signIn, err := swiftSignIn(Static().PrimaryProvider)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{ModuleRowsFile: rows, SwiftBundledFile: bundled, SwiftFixtureFile: fixture,
		SwiftSignInFile: signIn}
	for _, rel := range CapabilitiesFiles {
		out[rel] = capabilities
	}
	return out, nil
}

// GeneratedPaths is GeneratedFiles' paths in Sync's order.
func GeneratedPaths() []string {
	return append(slices.Clone(CapabilitiesFiles), ModuleRowsFile, SwiftBundledFile, SwiftFixtureFile, SwiftSignInFile)
}

// Sync compares every generated file under root with GeneratedFiles and
// returns the stale ones; write rewrites them. A file is written whole to a
// temporary file and renamed, so a failure part-way leaves the old bytes.
func Sync(root string, write bool) (stale []string, err error) {
	files, err := GeneratedFiles()
	if err != nil {
		return nil, err
	}
	for _, rel := range GeneratedPaths() {
		want := files[rel]
		p := filepath.Join(root, rel)
		got, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if bytes.Equal(got, want) {
			continue
		}
		stale = append(stale, rel)
		if !write {
			continue
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, want, 0o644); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, p); err != nil {
			_ = os.Remove(tmp)
			return nil, err
		}
	}
	return stale, nil
}
