package automations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/tools"
)

// Permission kinds that are not capability rows (spec §3.1).
const (
	kindTool  = "tool"
	kindMCP   = "mcp"
	kindShell = "shell"
)

// scopeRule is how a capability takes an "@scope".
type scopeRule int

const (
	scopeNone     scopeRule = iota // "@" refused
	scopeRequired                  // "@scope" required, "*" = all
	scopeOptional                  // "@kind" optional, none = every kind
)

// capabilitySpec is one row of the spec §3.1 capability table.
type capabilitySpec struct {
	verbs []string
	scope scopeRule
	// upperScope marks scopes normalised to upper case (Jira project keys,
	// Confluence space keys); every other scope is lower case.
	upperScope bool
	// scopeValues, when set, is the closed set an optional scope may take.
	scopeValues []string
	// workbenchOnly capabilities are refused in a personal recipe (D7).
	workbenchOnly bool
	// builtinOnly capabilities are refused outside a built-in automation.
	builtinOnly bool
	// personalOnly capabilities are refused in a workbench recipe and in a
	// built-in automation.
	personalOnly bool
	// unscopedVerbs take no @scope whatever the row's rule (slack:live).
	unscopedVerbs []string
}

var readWrite = []string{"read", "write"}

var capabilitySpecs = map[string]capabilitySpec{
	// slack:live (#1709) admits the owner's own Slack connector (Live) in
	// agent(): read tools only, unscoped, at most one run an hour (D15).
	"slack":       {verbs: []string{"read", "write", VerbLive}, scope: scopeRequired, unscopedVerbs: []string{VerbLive}},
	"gmail":       {verbs: readWrite, scope: scopeRequired},
	"calendar":    {verbs: readWrite, scope: scopeRequired},
	"jira":        {verbs: readWrite, scope: scopeRequired, upperScope: true},
	"confluence":  {verbs: readWrite, scope: scopeRequired, upperScope: true},
	"linear":      {verbs: readWrite, scope: scopeRequired, upperScope: true},
	"targets":     {verbs: readWrite},
	"tracks":      {verbs: readWrite},
	"ideas":       {verbs: readWrite},
	"digests":     {verbs: readWrite},
	"people":      {verbs: readWrite},
	"transcripts": {verbs: readWrite},
	"meetings":    {verbs: []string{"read"}},
	"dayplan":     {verbs: []string{"read"}},
	"llm":         {verbs: []string{"light", "strong"}},
	"agent":       {verbs: []string{"run"}},
	"ask":         {verbs: []string{"owner"}, workbenchOnly: true},
	"session":     {verbs: []string{"start"}, scope: scopeOptional, scopeValues: agentkind.LaunchableNames(), workbenchOnly: true},
	// inbox:reply lets the recipe's Inbox cards carry Reply actions; a
	// press queues a new run of the recipe (spec B3). It needs
	// outputs: [inbox] (ParseManifest).
	"inbox": {verbs: []string{"reply"}},
	// builtin:<primitive> admits one engine primitive of a built-in
	// automation (CapabilityForPrimitive).
	"builtin": {verbs: BuiltinPrimitiveNames, builtinOnly: true},
	// track:scan admits the track.scan primitive of a Personal watch recipe,
	// which runs on trigger: {sync: custom_tracks} (syncTriggerAllowed).
	"track": {verbs: []string{"scan"}, personalOnly: true},
}

// VerbLive is slack:live's verb; EntrySlackLive the normalised entry.
const (
	VerbLive       = "live"
	EntrySlackLive = "slack:live"
)

// BuiltinPrimitiveNames are the engine primitives a builtin: entry may name.
var BuiltinPrimitiveNames = []string{"brief.compose", "plan.compose", "tracks.extract", "ideas.consolidate", "reaction.compose",
	PrimitiveAttentionWaiting, PrimitiveApprovalsList}

// PrimitiveAttentionWaiting is Waiting for me's read of the open attention
// items (Inbox builder B).
const PrimitiveAttentionWaiting = "attention.waiting"

// PrimitiveApprovalsList is Needs approval's read of the open approvals
// (Inbox builder B).
const PrimitiveApprovalsList = "approvals.list"

// PrimitiveUsesAI declares, for every engine primitive, whether it calls a
// model (spec §4.2): a builtin: entry of an AI primitive makes the manifest
// grant AI, so its background runs hold while background AI is paused.
// TestBuiltin_EveryPrimitiveDeclaresAI fails on a primitive missing here.
var PrimitiveUsesAI = map[string]bool{
	"brief.compose": true, "plan.compose": true, "tracks.extract": true, "ideas.consolidate": true,
	"reaction.compose": true, "track.scan": true,
	PrimitiveAttentionWaiting: false, PrimitiveApprovalsList: false,
}

// PrimitiveRawSources declares, for every engine primitive, the sources whose
// raw text it hands to the script (ids of config ai.local_only.sources; nil =
// none: it returns ids, counts and statuses). The script needs the text for its
// own artifact, so the primitive returns it even for a source kept on this Mac;
// rawReads has what follows from it. An approval can quote any source.
// TestBuiltin_EveryPrimitiveDeclaresRawSources fails on a primitive missing here.
var PrimitiveRawSources = map[string][]string{
	"brief.compose": nil, "plan.compose": nil, "tracks.extract": nil, "ideas.consolidate": nil,
	"reaction.compose": nil, "track.scan": nil,
	PrimitiveAttentionWaiting: {config.LocalOnlySlack, config.LocalOnlyEmail},
	PrimitiveApprovalsList:    tools.AllLocalSources(),
}

// rawReads lists the sources whose raw text the run's script may hold, each with
// the first step that read it: what a primitive (PrimitiveRawSources) or a
// tool() read of its own can return, what an agent() was given before it
// answered, and what an earlier run had read when it kept a value state.get() or
// state.all() gave (raw_state.go). The script runs on this Mac, so it reads a source kept here; from
// then on, llm() aside, the run sends nothing to a cloud model while the owner
// keeps that source: agent()'s runner and session() refuse, a primitive's model calls carry
// the sources to the guard before the cloud (digest.WithCarriedSources), and
// llm() goes to the local model by its own tag, or to the cloud when the owner
// allowed that and the model is missing (localonly's send.go).
//
// It reads the journal: a step is there before its call runs, so an answer, an
// empty one and an error count alike, and a resumed run's stored steps are there
// too, so a restart does not forget it.
func rawReads(j *Journal, reg ToolRegistry) []rawRead {
	var out []rawRead
	for _, s := range j.Steps() {
		for _, src := range stepRawSources(s, reg) {
			if !slices.ContainsFunc(out, func(r rawRead) bool { return r.Source == src }) {
				out = append(out, rawRead{Source: src, By: readerLabel(s, reg)})
			}
		}
	}
	return out
}

// rawRead is one source the script may hold raw text of, and the step it came
// by. A waiting session() step stores the run's in its summary (sessionRawReads).
type rawRead struct {
	Source string `json:"source"`
	By     string `json:"by"`
}

func sourcesOf(reads []rawRead) []string {
	var out []string
	for _, r := range reads {
		out = append(out, r.Source)
	}
	return out
}

// carriedSources is sourcesOf for digest.WithCarriedSources.
func carriedSources(reads []rawRead) []digest.RawSource {
	var out []digest.RawSource
	for _, r := range reads {
		out = append(out, digest.RawSource(r.Source))
	}
	return out
}

// readerLabel names step s in a refusal. A tool's name is the script's own
// string until the registry knows it.
func readerLabel(s db.AutomationRunStep, reg ToolRegistry) string {
	if s.Kind == StepKindAgent {
		return "agent()"
	}
	if s.Kind == StepKindState {
		return "state." + s.Name + "()"
	}
	if KnownStepName(s.Name, reg) {
		return s.Name
	}
	return "a tool"
}

// keptRefusal is err as a refusal the owner can act on, when err says that text
// the script read must not leave this Mac: call names what was refused, and the
// reads say which step brought the text in. Nil for any other error.
func keptRefusal(name, call string, err error, reads []rawRead) error {
	var kept *tools.KeptText
	var cloudOnly *localonly.CloudOnly
	var sources []string
	switch {
	case errors.As(err, &kept):
		sources = kept.Sources
	case errors.As(err, &cloudOnly):
		sources = cloudOnly.Sources
	default:
		return nil
	}
	var by []string
	for _, r := range reads {
		if slices.Contains(sources, r.Source) && !slices.Contains(by, r.By) {
			by = append(by, r.By)
		}
	}
	if len(by) == 0 {
		return nil
	}
	return &SDKError{Name: name, Message: call + ": " + tools.KeptAfterRead(sources, by)}
}

// stepRawSources are the sources whose raw text step s can have handed to the
// script. A tool says so itself from the call's arguments (Tool.RawSourcesOf),
// whatever this one answer held; one the registry no longer knows (a run resumed
// after an update) counts as returning any.
func stepRawSources(s db.AutomationRunStep, reg ToolRegistry) []string {
	if sources, ok := PrimitiveRawSources[s.Name]; ok {
		return sources
	}
	switch s.Kind {
	case StepKindTool:
	case StepKindAgent:
		return agentStepRawSources(s.ResultSummary)
	case StepKindState:
		return stateStepRawSources(s)
	default:
		return nil
	}
	if reg != nil {
		if t, ok := reg.Get(s.Name); ok {
			return t.RawSourcesOf(json.RawMessage(s.ArgsJSON))
		}
	}
	return tools.AllLocalSources()
}

// engineStepWords are step names and permissions the engine itself writes for
// log() and llm().
var engineStepWords = []string{"log", "light", "strong", "llm:light", "llm:strong"}

// KnownStepName reports whether a step's name is a registered tool's, a
// primitive's or one of engineStepWords. Any other name can be the script's own
// words: tool(name) and mcp(server, tool) journal what they were given.
func KnownStepName(name string, reg ToolRegistry) bool {
	if slices.Contains(sdkPrimitiveNames, name) || slices.Contains(engineStepWords, name) {
		return true
	}
	if reg == nil {
		return false
	}
	_, ok := reg.Get(name)
	return ok
}

// KnownStepPermission is KnownStepName for a step's permission: a denied call
// journals the entry it lacked, made of the words it was given.
func KnownStepPermission(entry string, reg ToolRegistry) bool {
	if name, ok := strings.CutPrefix(entry, kindTool+":"); ok {
		return KnownStepName(name, reg)
	}
	return slices.Contains(engineStepWords, entry) || slices.ContainsFunc(sdkPrimitiveNames, func(name string) bool { return CapabilityForPrimitive(name) == entry })
}

// ReadPrimitiveNames are the built-in primitives that only read: they take
// no argument (no prompt), call no model and are journalled as a tool step,
// outside the run's meter (sdk_builtin.go callRead). A dry run calls them
// too, as it calls a read tool.
var ReadPrimitiveNames = []string{PrimitiveAttentionWaiting, PrimitiveApprovalsList}

// PrimitiveCapability maps a primitive to its capability entry when that is
// not builtin:<name>.
var PrimitiveCapability = map[string]string{"track.scan": entryTrackScan}

// CapabilityForPrimitive is the manifest entry that admits primitive name:
// its PrimitiveCapability entry, else "builtin:" + name.
func CapabilityForPrimitive(name string) string {
	if c, ok := PrimitiveCapability[name]; ok {
		return c
	}
	return "builtin:" + name
}

// entryInboxReply is the normalised inbox:reply entry.
const entryInboxReply = "inbox:reply"

// entryTrackScan is the normalised track:scan entry.
const entryTrackScan = "track:scan"

// removedCapabilities are capability names refused with a pointer to the
// tool: entries to list instead: their tools read across sources, so only an
// explicit tool:<name> admits each (spec §3.1, D21).
var removedCapabilities = map[string]string{
	"knowledge": "there is no knowledge capability; list the tools: " +
		"tool:search_knowledge, tool:get_knowledge_document, tool:get_task_context",
}

// outputKinds are the kinds a recipe may list under outputs (spec §2.3).
var outputKinds = []string{"inbox", "briefing", "report", "target", "slack"}

var toolNamePattern = regexp.MustCompile(`^[a-z0-9_]+$`)

// Permission is one parsed manifest entry (spec §3.1). Capability is the
// capability name for capability rows and "tool"/"mcp"/"shell" otherwise.
type Permission struct {
	Raw        string
	Capability string
	Verb       string
	Scope      string
	Tool       string
	MCPServer  string
	MCPGlob    string
	Shell      string
}

// ParsePermission parses one manifest entry.
func ParsePermission(s string) (Permission, error) {
	raw := s
	s = strings.TrimSpace(s)
	head, rest, ok := strings.Cut(s, ":")
	if !ok {
		return Permission{}, fmt.Errorf("invalid permission %q: want capability:verb[@scope], tool:<name>, mcp:<server>/<glob> or shell:\"<command>\"", raw)
	}
	var (
		p   Permission
		err error
	)
	switch strings.ToLower(head) {
	case kindTool:
		p, err = parseToolPermission(rest)
	case kindMCP:
		p, err = parseMCPPermission(rest)
	case kindShell:
		p, err = parseShellPermission(rest)
	default:
		p, err = parseCapabilityPermission(strings.ToLower(head), rest)
	}
	if err != nil {
		return Permission{}, fmt.Errorf("invalid permission %q: %w", raw, err)
	}
	p.Raw = raw
	return p, nil
}

func parseToolPermission(name string) (Permission, error) {
	if !toolNamePattern.MatchString(name) {
		return Permission{}, fmt.Errorf("tool name must match %s", toolNamePattern.String())
	}
	return Permission{Capability: kindTool, Tool: name}, nil
}

func parseMCPPermission(rest string) (Permission, error) {
	server, glob, ok := strings.Cut(rest, "/")
	switch {
	case !ok || server == "" || glob == "":
		return Permission{}, errors.New("want mcp:<server>/<tool-glob>")
	case strings.ContainsAny(server, `*?[\`):
		return Permission{}, errors.New("the server name is exact; a glob is allowed only in the tool part")
	case strings.Contains(glob, "/"):
		return Permission{}, errors.New("the tool glob cannot contain /")
	}
	if _, err := path.Match(glob, ""); err != nil {
		return Permission{}, fmt.Errorf("bad tool glob: %w", err)
	}
	return Permission{Capability: kindMCP, MCPServer: server, MCPGlob: glob}, nil
}

func parseShellPermission(rest string) (Permission, error) {
	if !strings.HasPrefix(rest, `"`) {
		return Permission{}, errors.New(`the command must be double-quoted, e.g. shell:"make release"`)
	}
	var cmd string
	if err := json.Unmarshal([]byte(rest), &cmd); err != nil {
		return Permission{}, fmt.Errorf("the command must be one JSON string: %w", err)
	}
	if strings.TrimSpace(cmd) == "" {
		return Permission{}, errors.New("the command is empty")
	}
	return Permission{Capability: kindShell, Shell: cmd}, nil
}

func parseCapabilityPermission(capability, rest string) (Permission, error) {
	if msg, ok := removedCapabilities[capability]; ok {
		return Permission{}, errors.New(msg)
	}
	spec, ok := capabilitySpecs[capability]
	if !ok {
		return Permission{}, fmt.Errorf("unknown capability %q", capability)
	}
	verb, scope, hasScope := strings.Cut(rest, "@")
	verb = strings.ToLower(verb)
	if !slices.Contains(spec.verbs, verb) {
		return Permission{}, fmt.Errorf("capability %s has no verb %q (want %s)", capability, verb, strings.Join(spec.verbs, "|"))
	}
	name := capability
	if slices.Contains(spec.unscopedVerbs, verb) {
		spec.scope, name = scopeNone, capability+":"+verb
	}
	scope, err := checkScope(name, spec, scope, hasScope)
	if err != nil {
		return Permission{}, err
	}
	return Permission{Capability: capability, Verb: verb, Scope: scope}, nil
}

// checkScope validates and normalises an entry's scope against its row.
func checkScope(capability string, spec capabilitySpec, scope string, hasScope bool) (string, error) {
	if err := checkScopePresence(capability, spec.scope, scope, hasScope); err != nil || !hasScope {
		return "", err
	}
	scope = normaliseScope(spec, scope)
	if len(spec.scopeValues) > 0 && !slices.Contains(spec.scopeValues, scope) {
		return "", fmt.Errorf("%s scope must be one of %s", capability, strings.Join(spec.scopeValues, "|"))
	}
	if _, err := path.Match(scope, ""); err != nil {
		return "", fmt.Errorf("bad scope glob %q: %w", scope, err)
	}
	return scope, nil
}

// checkScopePresence enforces the row's scope rule: refused, required or
// optional (but never empty after "@").
func checkScopePresence(capability string, rule scopeRule, scope string, hasScope bool) error {
	switch {
	case rule == scopeNone && hasScope:
		return fmt.Errorf("%s takes no @scope", capability)
	case rule == scopeRequired && (!hasScope || scope == ""):
		return fmt.Errorf("%s needs an @scope (an account, project or space; @* = all)", capability)
	case hasScope && scope == "":
		return fmt.Errorf("%s: empty @scope", capability)
	case strings.ContainsFunc(scope, unicode.IsSpace):
		return fmt.Errorf("%s: the @scope cannot contain whitespace", capability)
	case strings.ContainsAny(scope, "<>"):
		// A template placeholder left as installed (jira:read@<PROJECT>, spec §15).
		return fmt.Errorf("%s: @%s is a template placeholder; replace it with the real account, project or space", capability, scope)
	}
	return nil
}

func normaliseScope(spec capabilitySpec, scope string) string {
	if spec.upperScope {
		return strings.ToUpper(scope)
	}
	return strings.ToLower(scope)
}

// String is the normalised form (spec §3.1): lower-case capability, verb and
// scope (Jira and Confluence scopes upper-case); a shell command re-quoted as
// JSON without HTML escaping.
func (p Permission) String() string {
	switch p.Capability {
	case kindTool:
		return "tool:" + p.Tool
	case kindMCP:
		return "mcp:" + p.MCPServer + "/" + p.MCPGlob
	case kindShell:
		return "shell:" + quoteJSON(p.Shell)
	}
	s := p.Capability + ":" + p.Verb
	if p.Scope != "" {
		s += "@" + normaliseScope(capabilitySpecs[p.Capability], p.Scope)
	}
	return s
}

func quoteJSON(s string) string {
	var buf bytes.Buffer
	writeCanonical(&buf, s)
	return buf.String()
}

// ManifestError is a manifest entry ParseManifest refuses; Field is
// "permissions" or "outputs" and Index the entry's position in it.
type ManifestError struct {
	Field string
	Index int
	Msg   string
}

func (e *ManifestError) Error() string { return e.Msg }

// Manifest is a recipe's validated permissions and outputs.
type Manifest struct {
	entries []Permission
	outputs []string
}

// ParseManifest validates a recipe's permissions and outputs (spec §3.1).
// Duplicates are folded; every refusal is a *ManifestError.
func ParseManifest(entries []string, outputs []string, scope Scope) (*Manifest, error) {
	m := &Manifest{entries: []Permission{}, outputs: []string{}}
	seen := map[string]bool{}
	for i, e := range entries {
		p, err := ParsePermission(e)
		if err != nil {
			return nil, &ManifestError{Field: "permissions", Index: i, Msg: err.Error()}
		}
		if scope.Kind != ScopeWorkbench && workbenchOnly(p) {
			return nil, &ManifestError{Field: "permissions", Index: i,
				Msg: fmt.Sprintf("%q is allowed only in a workbench recipe, not a personal one", e)}
		}
		if !scope.IsBuiltin() && capabilitySpecs[p.Capability].builtinOnly {
			return nil, &ManifestError{Field: "permissions", Index: i,
				Msg: fmt.Sprintf("%q is allowed only in a built-in automation", e)}
		}
		if scope.IsBuiltin() && p.String() == EntrySlackLive {
			return nil, &ManifestError{Field: "permissions", Index: i,
				Msg: fmt.Sprintf("%q is not allowed in a built-in automation: its runs are not held to Live Slack's once an hour", e)}
		}
		if (scope.Kind != ScopePersonal || scope.IsBuiltin()) && capabilitySpecs[p.Capability].personalOnly {
			return nil, &ManifestError{Field: "permissions", Index: i,
				Msg: fmt.Sprintf("%q is allowed only in a personal automation", e)}
		}
		if n := p.String(); !seen[n] {
			seen[n] = true
			m.entries = append(m.entries, p)
		}
	}
	for i, o := range outputs {
		if !slices.Contains(outputKinds, o) {
			return nil, &ManifestError{Field: "outputs", Index: i,
				Msg: fmt.Sprintf("unknown output %q (want %s)", o, strings.Join(outputKinds, "|"))}
		}
		if !slices.Contains(m.outputs, o) {
			m.outputs = append(m.outputs, o)
		}
	}
	slices.Sort(m.outputs)
	if !slices.Contains(m.outputs, outputKindInbox) {
		for i, e := range entries {
			if p, _ := ParsePermission(e); p.String() == entryInboxReply {
				return nil, &ManifestError{Field: "permissions", Index: i,
					Msg: fmt.Sprintf("%q needs outputs: [inbox]", e)}
			}
		}
	}
	return m, nil
}

func workbenchOnly(p Permission) bool {
	return p.Capability == kindShell || capabilitySpecs[p.Capability].workbenchOnly
}

// Normalized returns the normalised entries, sorted and deduplicated (never
// nil) — what ApprovalHash binds.
func (m *Manifest) Normalized() []string {
	out := make([]string, 0, len(m.entries))
	for _, p := range m.entries {
		out = append(out, p.String())
	}
	slices.Sort(out)
	return out
}

// FeedsSourcesToLLM reports whether the recipe may pass data from the
// owner's sources to llm() or agent(): it has an llm: entry and an entry
// that brings data in (a read capability, a tool:, mcp:, shell: or
// session: entry — a session's summary can carry external text).
// The confirmation sheet's warning about auto grants on External writes
// uses it (#559).
func (m *Manifest) FeedsSourcesToLLM() bool {
	hasLLM := slices.ContainsFunc(m.entries, func(p Permission) bool { return p.Capability == "llm" })
	return hasLLM && slices.ContainsFunc(m.entries, func(p Permission) bool {
		switch p.Capability {
		case kindTool, kindMCP, kindShell, "session":
			return true
		}
		return p.Verb == "read" || p.Verb == VerbLive
	})
}

// BackgroundAIPausedMessage is the error a background run of an AI recipe
// ends with when the executor holds it (aiconsent.ErrPaused's text).
const BackgroundAIPausedMessage = "Background AI is paused"

// UsesAI reports whether the manifest grants a model call: llm:, agent:run,
// session:start[@kind], track:scan, or builtin:<p> of an AI primitive
// (PrimitiveUsesAI). Its background runs hold while background AI is paused.
func (m *Manifest) UsesAI() bool {
	return m != nil && slices.ContainsFunc(m.entries, func(p Permission) bool { return entryUsesAI(p.Capability, p.Verb) })
}

// PermissionsUseAI is UsesAI over raw manifest entries, the rule the
// Desktop mirrors (shared fixture testdata/uses_ai_cases.json). An entry is
// read by its capability and verb alone, so one that does not parse counts
// only when it names an AI capability.
func PermissionsUseAI(entries []string) bool {
	return slices.ContainsFunc(entries, func(e string) bool {
		head, rest, _ := strings.Cut(strings.TrimSpace(e), ":")
		verb, _, _ := strings.Cut(rest, "@")
		return entryUsesAI(strings.ToLower(head), strings.ToLower(verb))
	})
}

// entryUsesAI is the per-entry rule of UsesAI.
func entryUsesAI(capability, verb string) bool {
	switch capability {
	case "llm":
		return true
	case "agent":
		return verb == "run"
	case "session":
		return verb == "start"
	case "track":
		return verb == "scan"
	case "builtin":
		return PrimitiveUsesAI[verb]
	}
	return false
}

// AutomationUsesAI reports whether a's indexed manifest grants AI; a
// permissions_json that does not decode reads as AI (fail closed).
func AutomationUsesAI(a *db.Automation) bool {
	var entries []string
	if err := json.Unmarshal([]byte(a.PermissionsJSON), &entries); err != nil {
		return true
	}
	return PermissionsUseAI(entries)
}

// SlackLive reports whether the manifest lists slack:live: agent() may see
// the owner's Slack connector read tools, and the recipe runs at most once
// an hour.
func (m *Manifest) SlackLive() bool { return m != nil && m.has(EntrySlackLive) }

// Outputs returns the declared output kinds, sorted and deduplicated.
func (m *Manifest) Outputs() []string { return slices.Clone(m.outputs) }

// normalizedPermissions is the hash form of raw entries: each normalised when
// it parses, kept verbatim when it does not (such a recipe is never runnable,
// so its hash binds nothing), sorted and deduplicated.
func normalizedPermissions(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if p, err := ParsePermission(e); err == nil {
			e = p.String()
		}
		out = append(out, e)
	}
	return sortedCopy(out)
}

// PermissionDenied is a check the manifest refuses; Needed is the entry that
// would have admitted the call (thrown to the script as needed, AUTO-11).
type PermissionDenied struct {
	// Needed is empty when no entry can admit the call (Reason says why).
	Needed string
	// Reason, when set, replaces the default message.
	Reason string
	// Cause is the scope lookup error behind a denial (a DB or context
	// error, undecodable args), for the executor's log; the script only
	// sees Needed.
	Cause error
}

func (e *PermissionDenied) Error() string {
	msg := "permission denied: the recipe needs " + e.Needed
	if e.Reason != "" {
		msg = "permission denied: " + e.Reason
	}
	if e.Cause != nil {
		msg += " (" + e.Cause.Error() + ")"
	}
	return msg
}

func (e *PermissionDenied) Unwrap() error { return e.Cause }

func denied(needed string) error { return &PermissionDenied{Needed: needed} }

// AllowTool checks one registry tool call (spec §3.2). d resolves account
// ids/addresses to labels; it may be nil for tools whose scope needs no
// lookup (a lookup on a nil d is denied, never a panic).
func (m *Manifest) AllowTool(ctx context.Context, d *db.DB, t *tools.Tool, args json.RawMessage) (string, error) {
	toolEntry := "tool:" + t.Name
	if !t.VisibleOn(tools.AutomationSurface) {
		return "", &PermissionDenied{Reason: t.Name + " is not available to automations"}
	}
	if m.has(toolEntry) {
		return toolEntry, nil
	}
	c, ok := ToolCapabilities[t.Name]
	if !ok {
		return "", denied(toolEntry)
	}
	spec := capabilitySpecs[c.Capability]
	if spec.scope != scopeRequired {
		return m.allowUnscoped(c.Capability, c.Verb)
	}
	units, err := c.scopes(ctx, d, args)
	if err != nil {
		return "", &PermissionDenied{Needed: Permission{Capability: c.Capability, Verb: c.Verb, Scope: "*"}.String(), Cause: err}
	}
	return m.allowUnits(c.Capability, c.Verb, units)
}

// outputTools are the write tools an output kind is sugar for (spec §5):
// the output.target/output.slack shortcuts run these tools, gated by the
// kind under outputs (output.slack also by its capability, see
// outputNeedsCapability).
var outputTools = map[string]string{
	"create_target":      "target",
	"send_slack_message": "slack",
}

// outputNeedsCapability marks the output shortcuts whose call must also pass
// the tool's capability scope (D28, ask #315): output.slack writes only to a
// Slack account the manifest's slack:write@<account> covers. outputs is the
// whole gate of output.target.
var outputNeedsCapability = map[string]bool{"slack": true}

// AllowOutputTool checks an output.<kind> shortcut call of t (one of
// outputTools): outputs:[<kind>], and for a kind in outputNeedsCapability
// also AllowTool's check of the call. The admitting entries are returned
// joined by ", ".
func (m *Manifest) AllowOutputTool(ctx context.Context, d *db.DB, kind string, t *tools.Tool, args json.RawMessage) (string, error) {
	entry, err := m.AllowOutput(kind)
	if err != nil || !outputNeedsCapability[kind] {
		return entry, err
	}
	capEntry, err := m.AllowTool(ctx, d, t, args)
	if err != nil {
		return "", err
	}
	return entry + ", " + capEntry, nil
}

// AdmitsTool reports whether a tool() call of t can be admitted by name: t
// is on the automation surface and the manifest lists tool:<name> or an
// entry of the tool's ToolCapabilities capability+verb. A scoped capability
// is matched by any entry's scope, since AllowTool checks the scope per call
// — except for a tool whose call carries no scope at all (list_messages,
// list_upcoming_events, list_jira_projects), which only @* admits. Outputs
// admit no tool() call.
func (m *Manifest) AdmitsTool(t *tools.Tool) bool {
	if !t.VisibleOn(tools.AutomationSurface) {
		return false
	}
	if m.has("tool:" + t.Name) {
		return true
	}
	c, ok := ToolCapabilities[t.Name]
	if !ok {
		return false
	}
	unscopedCall := capabilitySpecs[c.Capability].scope == scopeRequired && c.ScopeArg == "" && c.ScopeOf == nil
	return slices.ContainsFunc(m.entries, func(p Permission) bool {
		return p.Capability == c.Capability && p.Verb == c.Verb && (!unscopedCall || p.Scope == "*")
	})
}

// AdmitsWrite reports whether an auto grant may be set for t: a write that
// may ever run without a per-call Approve (not AlwaysAsk), on the
// automation surface, admitted by name (AdmitsTool) or as the tool behind
// a declared output shortcut whose gate is outputs alone (outputs:[target]
// → create_target). outputs:[slack] alone admits no grant on
// send_slack_message: output.slack also needs slack:write (D28), which
// AdmitsTool already covers, so a grant never exceeds the recipe's scope.
func (m *Manifest) AdmitsWrite(t *tools.Tool) bool {
	return !t.AlwaysAsk && m.AdmitsWriteTool(t)
}

// AdmitsWriteTool is AdmitsWrite without the AlwaysAsk refusal: t is a
// write on the automation surface the manifest admits by name or through an
// output shortcut. The edit form lists these tools, an AlwaysAsk one as
// "Always asks" (show --json auto_tools).
func (m *Manifest) AdmitsWriteTool(t *tools.Tool) bool {
	if t.Access != tools.AccessWrite || !t.VisibleOn(tools.AutomationSurface) {
		return false
	}
	return m.AdmitsTool(t) || m.admitsAsOutput(t)
}

// admitsAsOutput reports whether t is the tool behind a declared output
// shortcut whose gate is outputs alone (outputs:[target] → create_target)
// and is on the automation surface.
func (m *Manifest) admitsAsOutput(t *tools.Tool) bool {
	kind, isOutput := outputTools[t.Name]
	return isOutput && t.VisibleOn(tools.AutomationSurface) && !outputNeedsCapability[kind] && slices.Contains(m.outputs, kind)
}

func (m *Manifest) has(normalised string) bool {
	return slices.ContainsFunc(m.entries, func(p Permission) bool { return p.String() == normalised })
}

func (m *Manifest) allowUnscoped(capability, verb string) (string, error) {
	e := Permission{Capability: capability, Verb: verb}.String()
	if m.has(e) {
		return e, nil
	}
	return "", denied(e)
}

// allowUnits admits a scoped call when every unit is covered by some entry
// of the capability+verb; no unit (an absent scope) is covered only by @*.
func (m *Manifest) allowUnits(capability, verb string, units []CallScope) (string, error) {
	need := func(scope string) error {
		return denied(Permission{Capability: capability, Verb: verb, Scope: scope}.String())
	}
	if len(units) == 0 {
		star := Permission{Capability: capability, Verb: verb, Scope: "*"}.String()
		if m.has(star) {
			return star, nil
		}
		return "", need("*")
	}
	var by []string
	for _, u := range units {
		e, ok := m.entryCovering(capability, verb, u)
		if !ok {
			return "", need(u.Values[0])
		}
		if !slices.Contains(by, e) {
			by = append(by, e)
		}
	}
	return strings.Join(by, ", "), nil
}

func (m *Manifest) entryCovering(capability, verb string, u CallScope) (string, bool) {
	for _, p := range m.entries {
		if p.Capability != capability || p.Verb != verb {
			continue
		}
		if slices.ContainsFunc(u.Values, func(v string) bool { return scopeMatches(p.Scope, v) }) {
			return p.String(), true
		}
	}
	return "", false
}

// scopeMatches is spec §3.2 scope matching: "*" covers everything, else
// case-insensitive equality or a path.Match glob.
func scopeMatches(pattern, value string) bool {
	if pattern == "*" {
		return true
	}
	if value == "" {
		return false
	}
	ok, err := path.Match(strings.ToLower(pattern), strings.ToLower(value))
	return err == nil && ok
}

// AllowLLM checks an llm() call of tier "light" or "strong"; llm:strong
// implies llm:light.
func (m *Manifest) AllowLLM(tier string) (string, error) {
	want := "llm:" + tier
	if m.has(want) {
		return want, nil
	}
	if tier == "light" && m.has("llm:strong") {
		return "llm:strong", nil
	}
	return "", denied(want)
}

// AllowOutput checks an output.<kind> call against outputs.
func (m *Manifest) AllowOutput(kind string) (string, error) {
	if slices.Contains(m.outputs, kind) {
		return "output:" + kind, nil
	}
	return "", denied("output:" + kind)
}

// AllowPrimitive checks a built-in engine primitive call against its
// CapabilityForPrimitive entry.
func (m *Manifest) AllowPrimitive(name string) (string, error) {
	e := CapabilityForPrimitive(name)
	if m.has(e) {
		return e, nil
	}
	return "", denied(e)
}

// AllowInboxReply checks a Reply action on an output.inbox card.
func (m *Manifest) AllowInboxReply() (string, error) {
	return m.allowUnscoped("inbox", "reply")
}

// AllowCapability checks a non-tool capability call (agent:run, ask:owner,
// session:start[@kind]). An entry without a scope on an optional-scope
// capability covers every scope.
func (m *Manifest) AllowCapability(capability, verb, scope string) (string, error) {
	capability, verb = strings.ToLower(capability), strings.ToLower(verb)
	spec := capabilitySpecs[capability]
	for _, p := range m.entries {
		if p.Capability != capability || p.Verb != verb {
			continue
		}
		if spec.scope == scopeNone || (spec.scope == scopeOptional && p.Scope == "") || scopeMatches(p.Scope, scope) {
			return p.String(), nil
		}
	}
	return "", denied(Permission{Capability: capability, Verb: verb, Scope: scope}.String())
}

// AllowMCP checks a Quick Connection tool call: exact server name, tool name
// matched against the entry's glob. QC-02's allowed-list verdict is the
// caller's second check.
func (m *Manifest) AllowMCP(server, tool string) (string, error) {
	for _, p := range m.entries {
		if p.Capability != kindMCP || p.MCPServer != server {
			continue
		}
		if ok, err := path.Match(p.MCPGlob, tool); err == nil && ok {
			return p.String(), nil
		}
	}
	return "", denied("mcp:" + server + "/" + tool)
}

// AllowShell checks a shell() command: byte-exact equality with one entry.
func (m *Manifest) AllowShell(cmd string) (string, error) {
	for _, p := range m.entries {
		if p.Capability == kindShell && p.Shell == cmd {
			return p.String(), nil
		}
	}
	return "", denied("shell:" + quoteJSON(cmd))
}

// Covers returns the entries of next not covered by old (spec §3.3), in
// next's order, normalised and deduplicated; never nil. An entry of next that
// does not parse is reported verbatim; one of old that does not parse covers
// nothing.
func Covers(old, next []string) []string {
	var olds []Permission
	for _, e := range old {
		if p, err := ParsePermission(e); err == nil {
			olds = append(olds, p)
		}
	}
	out := []string{}
	for _, e := range next {
		p, err := ParsePermission(e)
		if err != nil {
			if !slices.Contains(out, e) {
				out = append(out, e)
			}
			continue
		}
		if !slices.ContainsFunc(olds, func(o Permission) bool { return permissionCovers(o, p) }) && !slices.Contains(out, p.String()) {
			out = append(out, p.String())
		}
	}
	return out
}

// permissionCovers reports whether entry o grants everything entry p grants.
func permissionCovers(o, p Permission) bool {
	if o.String() == p.String() {
		return true
	}
	switch {
	case o.Capability != p.Capability, o.Capability == kindTool, o.Capability == kindShell:
		// tool: and shell: entries cover only their exact twin (checked above).
		return false
	case o.Capability == kindMCP:
		return o.MCPServer == p.MCPServer && mcpGlobCovers(o.MCPGlob, p.MCPGlob)
	case o.Capability == "llm":
		return o.Verb == "strong"
	case o.Verb != p.Verb:
		return false
	case capabilitySpecs[o.Capability].scope == scopeOptional:
		return o.Scope == ""
	}
	return globCovers(o.Scope, p.Scope)
}

// mcpGlobCovers is globCovers for MCP tool globs, case-sensitive like
// AllowMCP.
func mcpGlobCovers(o, p string) bool {
	if o == "*" || o == p {
		return true
	}
	if strings.ContainsAny(p, `*?[\`) {
		return false
	}
	ok, err := path.Match(o, p)
	return err == nil && ok
}

// globCovers reports whether pattern o covers pattern p: "*" covers all, a
// literal p is covered by a matching glob, otherwise only equality.
func globCovers(o, p string) bool {
	if o == "*" || strings.EqualFold(o, p) {
		return true
	}
	if strings.ContainsAny(p, `*?[\`) {
		return false
	}
	return scopeMatches(o, p)
}
