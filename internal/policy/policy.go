// Package policy reads the settings a company forces on Watchtower through its
// MDM (board #608, spec docs/superpowers/specs/2026-10-25-mdm-policy-design.md).
//
// A configuration profile for the preference domain Domain delivers the keys;
// only forced values count (POLICY-01). Normalize turns the raw forced values
// into a Policy, failing closed on a wrong type. The Swift twin is
// WatchtowerCore's ManagedPolicy; both run testdata/policy_cases.json
// (POLICY-02). Call sites ask the package helpers (SourceAllowed, …) only.
package policy

import (
	"math"
	"net/url"
	"slices"
	"strings"

	"watchtower/internal/companybundle"
	"watchtower/internal/providers/caps"
	"watchtower/internal/slackconnect"
)

// Domain is the preference domain an admin targets: the Desktop's bundle id.
// The CLI and daemon name it explicitly.
const Domain = "com.watchtower.desktop"

// The v1 keys, enforced.
const (
	KeyAllowedSources          = "AllowedSources"
	KeyMobileSync              = "MobileSync"
	KeyAllowedQuickConnections = "AllowedQuickConnections"
	KeyAllowAutomationShell    = "AllowAutomationShell"
	KeyAllowedAIProviders      = "AllowedAIProviders"
	KeyAllowClaudeAITools      = "AllowClaudeAITools"
	KeyPurgeRevokedData        = "PurgeRevokedData"
	KeyPurgeGraceHours         = "PurgeGraceHours"
	KeyAllowBackgroundAI       = "AllowBackgroundAI"
	KeySlackApps               = "SlackApps"
	// Company setup (#1887, spec 2026-11-17-company-setup-design.md D9, D24).
	KeyCompanyBundle          = "CompanyBundle"
	KeyAllowAtlassianAPIToken = "AllowAtlassianAPIToken"
	KeyAllowOwnGoogleProject  = "AllowOwnGoogleProject"
	// Whether ticked data may be sent while the local model is missing.
	KeyAllowCloudWhenLocalUnavailable = "AllowCloudWhenLocalUnavailable"
)

// The reserved keys: read and shown, not enforced in this version.
const (
	KeyRequireDatabaseEncryption = "RequireDatabaseEncryption"
	KeyRetentionDays             = "RetentionDays"
	KeyBulkReadLimits            = "BulkReadLimits"
)

// Keys are the v1 keys, in display order.
var Keys = []string{
	KeyAllowedSources, KeyMobileSync, KeyAllowedQuickConnections, KeyAllowAutomationShell,
	KeyAllowedAIProviders, KeyAllowClaudeAITools, KeyPurgeRevokedData, KeyPurgeGraceHours, KeyAllowBackgroundAI,
	KeySlackApps, KeyCompanyBundle, KeyAllowAtlassianAPIToken, KeyAllowOwnGoogleProject,
	KeyAllowCloudWhenLocalUnavailable,
}

// ReservedKeys are named now and enforced by their own boards later.
var ReservedKeys = []string{KeyRequireDatabaseEncryption, KeyRetentionDays, KeyBulkReadLimits}

// The closed value sets.
var (
	knownSources    = []string{"slack", "google", "imap", "caldav", "jira", "linear"}
	mobileSyncModes = []string{MobileAllowed, MobileWorkbenchOnly, MobileOff}
)

// The MobileSync modes.
const (
	MobileAllowed       = "allowed"
	MobileWorkbenchOnly = "workbench_only"
	MobileOff           = "off"
)

// The Problem kinds.
const (
	ProblemWrongType    = "wrong_type"
	ProblemUnknownValue = "unknown_value"
	ProblemInvalidEntry = "invalid_entry"
)

// Problem is one defect of the delivered profile.
type Problem struct {
	Key     string `json:"key"`
	Problem string `json:"problem"`
}

// Keyset holds the effective v1 values. nil = the key is absent (no
// restriction); an empty slice is a real, most restrictive value.
type Keyset struct {
	AllowedSources          []string `json:"AllowedSources"`
	MobileSync              *string  `json:"MobileSync"`
	AllowedQuickConnections []string `json:"AllowedQuickConnections"`
	AllowAutomationShell    *bool    `json:"AllowAutomationShell"`
	AllowedAIProviders      []string `json:"AllowedAIProviders"`
	AllowClaudeAITools      *bool    `json:"AllowClaudeAITools"`
	PurgeRevokedData        *bool    `json:"PurgeRevokedData"`
	// PurgeGraceHours is kept only when it is an integer in
	// 0…MaxPurgeGraceHours; anything else is absent (the standard notice).
	PurgeGraceHours   *int       `json:"PurgeGraceHours"`
	AllowBackgroundAI *bool      `json:"AllowBackgroundAI"`
	SlackApps         []SlackApp `json:"SlackApps"`
	// CompanyBundle is the forced bundle's wire form as delivered, kept only
	// when companybundle.Parse accepts it for MDM.
	CompanyBundle          *string `json:"CompanyBundle"`
	AllowAtlassianAPIToken *bool   `json:"AllowAtlassianAPIToken"`
	AllowOwnGoogleProject  *bool   `json:"AllowOwnGoogleProject"`

	AllowCloudWhenLocalUnavailable *bool `json:"AllowCloudWhenLocalUnavailable"`
}

// SlackApp is one Slack app a company provisions: the workspace it belongs to
// and its OAuth client id.
type SlackApp struct {
	TeamID   string `json:"team_id"`
	ClientID string `json:"client_id"`
}

// Policy is the normalized policy, also the pinned `policy show --json`
// document.
type Policy struct {
	Managed             bool      `json:"managed"`
	Domain              string    `json:"domain"`
	Keys                Keyset    `json:"keys"`
	ReservedNotEnforced []string  `json:"reserved_not_enforced"`
	Errors              []Problem `json:"errors"`
}

// Normalize turns raw forced values (only forced keys, as the reader delivers
// them) into a Policy. Pure. A wrong type gives the key's most restrictive
// value; unknown or invalid array entries are dropped. Every defect lands in
// Errors.
func Normalize(raw map[string]any) Policy {
	n := normalizer{p: Policy{Domain: Domain, ReservedNotEnforced: []string{}, Errors: []Problem{}}}
	for _, keys := range [][]string{Keys, ReservedKeys} {
		for _, k := range keys {
			if _, ok := raw[k]; ok {
				n.p.Managed = true
			}
		}
	}
	ks := &n.p.Keys
	if v, ok := raw[KeyAllowedSources]; ok {
		ks.AllowedSources = n.list(KeyAllowedSources, v, closedSet(knownSources))
	}
	if v, ok := raw[KeyMobileSync]; ok {
		ks.MobileSync = n.mobileSync(v)
	}
	if v, ok := raw[KeyAllowedQuickConnections]; ok {
		ks.AllowedQuickConnections = n.list(KeyAllowedQuickConnections, v, connectionEntry)
	}
	if v, ok := raw[KeyAllowAutomationShell]; ok {
		ks.AllowAutomationShell = n.boolean(KeyAllowAutomationShell, v, false)
	}
	if v, ok := raw[KeyAllowedAIProviders]; ok {
		ks.AllowedAIProviders = n.list(KeyAllowedAIProviders, v, knownProvider)
	}
	if v, ok := raw[KeyAllowClaudeAITools]; ok {
		ks.AllowClaudeAITools = n.boolean(KeyAllowClaudeAITools, v, false)
	}
	if v, ok := raw[KeyPurgeRevokedData]; ok {
		ks.PurgeRevokedData = n.boolean(KeyPurgeRevokedData, v, true)
	}
	if v, ok := raw[KeyPurgeGraceHours]; ok {
		ks.PurgeGraceHours = n.graceHours(v)
	}
	if v, ok := raw[KeyAllowBackgroundAI]; ok {
		ks.AllowBackgroundAI = n.boolean(KeyAllowBackgroundAI, v, false)
	}
	if v, ok := raw[KeySlackApps]; ok {
		ks.SlackApps = n.slackApps(v)
	}
	if v, ok := raw[KeyCompanyBundle]; ok {
		ks.CompanyBundle = n.companyBundle(v)
	}
	if v, ok := raw[KeyAllowAtlassianAPIToken]; ok {
		ks.AllowAtlassianAPIToken = n.boolean(KeyAllowAtlassianAPIToken, v, false)
	}
	if v, ok := raw[KeyAllowOwnGoogleProject]; ok {
		ks.AllowOwnGoogleProject = n.boolean(KeyAllowOwnGoogleProject, v, false)
	}
	if v, ok := raw[KeyAllowCloudWhenLocalUnavailable]; ok {
		ks.AllowCloudWhenLocalUnavailable = n.boolean(KeyAllowCloudWhenLocalUnavailable, v, false)
	}
	n.reserved(raw)
	return n.p
}

type normalizer struct{ p Policy }

func (n *normalizer) report(key, problem string) {
	pr := Problem{Key: key, Problem: problem}
	if !slices.Contains(n.p.Errors, pr) {
		n.p.Errors = append(n.p.Errors, pr)
	}
}

// entryCheck classifies one string entry of an array key: "" = keep, else
// the problem kind it is dropped with.
type entryCheck func(string) string

func closedSet(set []string) entryCheck {
	return func(s string) string {
		if slices.Contains(set, s) {
			return ""
		}
		return ProblemUnknownValue
	}
}

// knownProvider accepts an AI provider this binary knows (the capability
// table and the registered harness modules), not a hand-written list.
func knownProvider(s string) string {
	if caps.Known(s) {
		return ""
	}
	return ProblemUnknownValue
}

func connectionEntry(s string) string {
	if isAbsPath(s) {
		return ""
	}
	if _, ok := parseEntry(s); ok {
		return ""
	}
	return ProblemInvalidEntry
}

func (n *normalizer) list(key string, v any, check entryCheck) []string {
	arr, ok := v.([]any)
	if !ok {
		n.report(key, ProblemWrongType)
		return []string{}
	}
	out := []string{}
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			n.report(key, ProblemInvalidEntry)
			continue
		}
		if problem := check(s); problem != "" {
			n.report(key, problem)
			continue
		}
		out = append(out, s)
	}
	return out
}

// slackApps reads an array of dictionaries. An entry that is not a dictionary,
// lacks a field or fails the id patterns is dropped; a repeated team_id keeps
// the first. Unknown dictionary keys are ignored.
func (n *normalizer) slackApps(v any) []SlackApp {
	arr, ok := v.([]any)
	if !ok {
		n.report(KeySlackApps, ProblemWrongType)
		return []SlackApp{}
	}
	out := []SlackApp{}
	seen := map[string]bool{}
	for _, e := range arr {
		m, ok := e.(map[string]any)
		if !ok {
			n.report(KeySlackApps, ProblemInvalidEntry)
			continue
		}
		team, _ := m["team_id"].(string)
		client, _ := m["client_id"].(string)
		if !slackconnect.TeamIDPattern.MatchString(team) || !slackconnect.ClientIDPattern.MatchString(client) || seen[team] {
			n.report(KeySlackApps, ProblemInvalidEntry)
			continue
		}
		seen[team] = true
		out = append(out, SlackApp{TeamID: team, ClientID: client})
	}
	return out
}

func (n *normalizer) mobileSync(v any) *string {
	off := MobileOff
	s, ok := v.(string)
	if !ok {
		n.report(KeyMobileSync, ProblemWrongType)
		return &off
	}
	if !slices.Contains(mobileSyncModes, s) {
		n.report(KeyMobileSync, ProblemUnknownValue)
		return &off
	}
	return &s
}

// boolean accepts only a real boolean; anything else (an integer 1 included)
// is a wrong type and gives restrictive.
func (n *normalizer) boolean(key string, v any, restrictive bool) *bool {
	b, ok := v.(bool)
	if !ok {
		n.report(key, ProblemWrongType)
		return &restrictive
	}
	return &b
}

// MaxPurgeGraceHours is the longest notice PurgeGraceHours may set (30 days).
const MaxPurgeGraceHours = 720

// graceHours keeps an integer in 0…MaxPurgeGraceHours. Anything else is
// absent — the standard notice, the safest value: a wrong type for a
// non-integer, an unknown value for one out of range.
func (n *normalizer) graceHours(v any) *int {
	if !isIntegral(v) {
		n.report(KeyPurgeGraceHours, ProblemWrongType)
		return nil
	}
	var f float64
	switch x := v.(type) {
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case float64:
		f = x
	}
	if f < 0 || f > MaxPurgeGraceHours {
		n.report(KeyPurgeGraceHours, ProblemUnknownValue)
		return nil
	}
	h := int(f)
	return &h
}

// companyBundle keeps the forced bundle only when it is a string that
// companybundle.Parse accepts from MDM; anything else is absent (no company,
// the most restrictive value) with a problem: a wrong type, or an invalid
// entry for a bundle Parse refuses (damaged, too long, personal, newer).
func (n *normalizer) companyBundle(v any) *string {
	s, ok := v.(string)
	if !ok {
		n.report(KeyCompanyBundle, ProblemWrongType)
		return nil
	}
	if _, err := companybundle.Parse(s, companybundle.OriginMDM); err != nil {
		n.report(KeyCompanyBundle, ProblemInvalidEntry)
		return nil
	}
	return &s
}

// reserved lists the present reserved keys and reports a wrong type; their
// values are not enforced in this version.
func (n *normalizer) reserved(raw map[string]any) {
	for _, k := range ReservedKeys {
		v, ok := raw[k]
		if !ok {
			continue
		}
		n.p.ReservedNotEnforced = append(n.p.ReservedNotEnforced, k)
		var typeOK bool
		switch k {
		case KeyRequireDatabaseEncryption:
			_, typeOK = v.(bool)
		case KeyRetentionDays:
			typeOK = isIntegral(v)
		case KeyBulkReadLimits:
			_, typeOK = v.(map[string]any)
		}
		if !typeOK {
			n.report(k, ProblemWrongType)
		}
	}
}

func isIntegral(v any) bool {
	switch x := v.(type) {
	case int, int64:
		return true
	case float64:
		return x == math.Trunc(x) && !math.IsInf(x, 0)
	}
	return false
}

func isAbsPath(s string) bool { return strings.HasPrefix(s, "/") }

// httpsURL parses an https:// URL with a host.
func httpsURL(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, false
	}
	return u, true
}

// parseEntry parses an AllowedQuickConnections URL entry: https with a host,
// no user info, no query or fragment (a bare "#" included), and a path that
// pathSafe accepts.
func parseEntry(s string) (*url.URL, bool) {
	if strings.Contains(s, "#") {
		return nil, false
	}
	u, ok := httpsURL(s)
	if !ok || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return nil, false
	}
	if !pathSafe(u.EscapedPath()) {
		return nil, false
	}
	return u, true
}

// SourceAllowed reports whether src may be connected and synced.
func (p Policy) SourceAllowed(src string) bool {
	return p.Keys.AllowedSources == nil || slices.Contains(p.Keys.AllowedSources, src)
}

// MobileSyncMode returns the MobileSync mode; MobileAllowed when absent.
func (p Policy) MobileSyncMode() string {
	if p.Keys.MobileSync == nil {
		return MobileAllowed
	}
	return *p.Keys.MobileSync
}

// ConnectionAllowed reports whether a Quick Connection may be mounted, added,
// enabled or called. kind "http" matches rawURL against the https:// entries
// (https only, host incl. port ASCII-case-insensitive, path on a "/" boundary or a
// plain prefix when the entry path ends in "/"); kind "stdio" matches command
// byte-equal to an absolute-path entry.
func (p Policy) ConnectionAllowed(kind, rawURL, command string) bool {
	allowed := p.Keys.AllowedQuickConnections
	if allowed == nil {
		return true
	}
	switch kind {
	case "http":
		return slices.ContainsFunc(allowed, func(e string) bool { return httpMatches(e, rawURL) })
	case "stdio":
		return isAbsPath(command) && slices.Contains(allowed, command)
	}
	return false
}

func httpMatches(entry, rawURL string) bool {
	eu, ok := parseEntry(entry)
	if !ok {
		return false
	}
	cu, ok := httpsURL(rawURL)
	if !ok || !asciiEqualFold(eu.Host, cu.Host) {
		return false
	}
	cp := cu.EscapedPath()
	if !pathSafe(cp) {
		return false
	}
	ep := eu.EscapedPath()
	if ep == "" {
		ep = "/"
	}
	if cp == "" {
		cp = "/"
	}
	if strings.HasSuffix(ep, "/") {
		return strings.HasPrefix(cp, ep)
	}
	return cp == ep || strings.HasPrefix(cp, ep+"/")
}

// asciiEqualFold compares hosts folding ASCII letters only, as the Swift
// twin does: Unicode folding would make "\u212A" (KELVIN SIGN) equal "k".
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// pathSafe refuses an escaped path a server could resolve out of an allowed
// prefix: a "." or ".." segment (also percent-encoded, e.g. %2e%2e or .%2E),
// an encoded separator (%2f, %5c) or a backslash, or a bad escape.
func pathSafe(escaped string) bool {
	for _, seg := range strings.Split(escaped, "/") {
		dec, err := url.PathUnescape(seg)
		if err != nil || dec == "." || dec == ".." || strings.ContainsAny(dec, "/\\") {
			return false
		}
	}
	return true
}

// ShellAllowed reports whether automations may call shell().
func (p Policy) ShellAllowed() bool {
	return p.Keys.AllowAutomationShell == nil || *p.Keys.AllowAutomationShell
}

// ProviderAllowed reports whether the LLM provider id may be used.
func (p Policy) ProviderAllowed(id string) bool {
	return p.Keys.AllowedAIProviders == nil || slices.Contains(p.Keys.AllowedAIProviders, id)
}

// ClaudeAIToolsAllowed reports whether the main chat may offer claude.ai
// publish and connectors.
func (p Policy) ClaudeAIToolsAllowed() bool {
	return p.Keys.AllowClaudeAITools == nil || *p.Keys.AllowClaudeAITools
}

// PurgeRevokedData returns the forced purge switch; set is false when the key
// is absent.
func (p Policy) PurgeRevokedData() (on, set bool) {
	if p.Keys.PurgeRevokedData == nil {
		return false, false
	}
	return *p.Keys.PurgeRevokedData, true
}

// PurgeGraceHours returns the forced notice before a purge, in hours; set is
// false when the key is absent or its value was refused.
func (p Policy) PurgeGraceHours() (hours int, set bool) {
	if p.Keys.PurgeGraceHours == nil {
		return 0, false
	}
	return *p.Keys.PurgeGraceHours, true
}

// CompanyBundle returns the forced company bundle's wire form; "" when the
// key is absent or its value was refused.
func (p Policy) CompanyBundle() string {
	if p.Keys.CompanyBundle == nil {
		return ""
	}
	return *p.Keys.CompanyBundle
}

// AtlassianAPITokenAllowed reports whether Jira may be connected (and
// synced) with an Atlassian API token.
func (p Policy) AtlassianAPITokenAllowed() bool {
	return p.Keys.AllowAtlassianAPIToken == nil || *p.Keys.AllowAtlassianAPIToken
}

// OwnGoogleProjectAllowed reports whether a person may connect (and sync)
// Google through their own Google Cloud project.
func (p Policy) OwnGoogleProjectAllowed() bool {
	return p.Keys.AllowOwnGoogleProject == nil || *p.Keys.AllowOwnGoogleProject
}

// CloudWhenLocalUnavailableAllowed reports whether a person may choose that
// data kept on this Mac goes to Claude or Codex while the local model is
// missing.
func (p Policy) CloudWhenLocalUnavailableAllowed() bool {
	return p.Keys.AllowCloudWhenLocalUnavailable == nil || *p.Keys.AllowCloudWhenLocalUnavailable
}

// SlackApps returns the Slack apps the profile provisions; nil when the key
// is absent. No Go code acts on the key (the Desktop's connect section offers
// the apps); it is the Go twin of Swift ManagedPolicy.slackApps, kept so the
// policy tests pin how the key is read on this side too.
func (p Policy) SlackApps() []SlackApp { return p.Keys.SlackApps }

// AllowedList returns the effective list of an array key (nil when absent or
// not an array key), for error copy.
func (p Policy) AllowedList(key string) []string {
	switch key {
	case KeyAllowedSources:
		return p.Keys.AllowedSources
	case KeyAllowedQuickConnections:
		return p.Keys.AllowedQuickConnections
	case KeyAllowedAIProviders:
		return p.Keys.AllowedAIProviders
	}
	return nil
}
