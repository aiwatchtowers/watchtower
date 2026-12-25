package opencode

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/providers"
)

// The allowlist of a provider's definition. OpenCode reads two forms of it,
// `provider` (OpenCode 1) and `providers` (native), and their fields are
// listed here as one set (opencode.ai/config.json).
//
// A field on the list is copied by its rule. One that is not is left out, and
// when it has any text, which can be a key, the whole provider is refused. A
// place that takes a key (a setting, a header, the body) keeps text only as a
// reference, {env:NAME} or {file:path}, or when the field is known to hold
// something else and the text does not look like a key. So a literal key is
// refused even in a field that Watchtower does not know.

// copyRule copies the value of one field; nil is a field that is left out. place
// names the field for the owner.
type copyRule func(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal)

// copier copies the providers of one config folder.
type copier struct {
	dir   string // {file:…} is relative to it
	env   func(name string) string
	names []string // the variables the copies name
}

var (
	providerFields, modelFields, variantFields map[string]copyRule

	// notCopied are fields a call does not need, whatever is in them.
	notCopied = []string{"id", "name", "whitelist", "blacklist", "release_date", "releaseDate", "experimental", "realtime"}
)

func init() { // the rules of a model refer to each other
	variantFields = map[string]copyRule{"id": literal, "settings": settings, "headers": headers, "body": settings, "disabled": plain}
	modelFields = map[string]copyRule{
		"id": literal, "modelID": literal, "family": literal, "type": literal, "status": literal,
		"disabled": plain, "attachment": plain, "reasoning": plain, "temperature": plain, "tool_call": plain, "interleaved": plain,
		"cost": plain, "limit": plain, "modalities": plain, "capabilities": plain, "compatibility": plain,
		"package": packageName, "provider": fields(map[string]copyRule{"npm": packageName, "api": address}),
		"options": settings, "settings": settings, "headers": headers, "body": settings, "variants": variants,
	}
	providerFields = map[string]copyRule{
		"npm": packageName, "package": packageName, "api": address, "env": envNames, "canonical": literal,
		"compatibility": plain, "discovery": plain, "options": settings, "settings": settings, "headers": headers, "body": settings,
		"models": models, "identity": identity,
	}
	for _, name := range notCopied {
		providerFields[name] = nil
		if _, ok := modelFields[name]; !ok {
			modelFields[name] = nil
		}
	}
}

// plainFields are the fields inside those with the rule plain.
var plainFields = map[string]bool{}

func init() {
	for name := range strings.FieldsSeq(`reasoningField requireReasoning maxTokensField requireFinishReason
		requireAssistantAfterTool supportsPromptCacheKey streamUsage cacheFormat requireSignature mediaInput
		supportsThinkingBlockBinding supportsEffortUpdates supportsSystemUpdates
		format path field input output cache_read cache_write context_over_200k cache read write tier type size
		context tools freeform temperature reasoning supported toggle effort budget min max`) {
		plainFields[name] = true
	}
}

// plainSettings are the settings and body fields, as plainName has them, whose
// text is no key: names of places, modes and levels.
var plainSettings = map[string]bool{
	"region": true, "location": true, "project": true, "profile": true, "resourcename": true, "apiversion": true,
	"type": true, "mode": true, "effort": true, "reasoningeffort": true, "reasoningsummary": true, "summary": true,
	"thinkinglevel": true, "verbosity": true, "textverbosity": true, "servicetier": true, "include": true,
	"transport": true, "encoding": true, "ttl": true, "warming": true, "promptcacheretention": true,
}

// addressSettings are the settings with a URL.
var addressSettings = map[string]bool{"baseurl": true, "enterpriseurl": true, "endpoint": true, "url": true}

// plainHeaders are the headers whose text is no key.
var plainHeaders = map[string]bool{"anthropicversion": true, "anthropicbeta": true, "openaibeta": true, "xtitle": true}

func plainName(name string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
}

const (
	useReference = "write it as {env:NAME} or {file:path}, so that the key itself is not in opencode.json"
	keyWritten   = " has text that can be a key (a placeholder counts too): " + useReference
	unknownForm  = " has a form that Watchtower does not know"
)

func refuse(why string) *refusal { return &refusal{category: providers.Model, why: why} }

// provider is the copy of the definition raw of provider id.
func (c *copier) provider(id string, raw json.RawMessage) (json.RawMessage, *refusal) {
	name := ""
	if providerID.MatchString(id) && !keyLike(id) {
		name = id
	}
	if name == "" {
		return nil, refuse("its name is not letters, digits and . _ @ -, or looks like a key")
	}
	names := len(c.names)
	out, why := fields(providerFields)(c, "its definition", raw)
	if why != nil {
		c.names = c.names[:names]
		why.name = name
		return nil, why
	}
	return out, nil
}

// fields is the rule of an object with only these fields.
func fields(rules map[string]copyRule) copyRule {
	return func(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
		in, off := parseObject(raw)
		if off >= 0 {
			return nil, refuse(place + unknownForm)
		}
		out := object{}
		for _, m := range in {
			r, known := rules[m.key]
			switch {
			case string(m.raw) == "null", known && r == nil:
				continue
			case !known:
				if hasText(m.raw) {
					return nil, refuse(place + " has a field that Watchtower does not know, and its text can be a key")
				}
				continue
			}
			v, why := r(c, "its "+m.key, m.raw)
			if why != nil {
				return nil, why
			}
			out = append(out, member{m.key, v})
		}
		return out.raw(), nil
	}
}

// hasText reports any text in raw, names of fields too.
func hasText(raw json.RawMessage) bool { return bytes.IndexByte(raw, '"') >= 0 }

// each is raw, an object, with every value copied by r, and its names checked.
func (c *copier) each(place string, raw json.RawMessage, name *regexp.Regexp, r func(key string, raw json.RawMessage) (json.RawMessage, *refusal)) (json.RawMessage, *refusal) {
	in, off := parseObject(raw)
	if off >= 0 {
		return nil, refuse(place + unknownForm)
	}
	out := object{}
	for _, m := range in {
		if !name.MatchString(m.key) || keyLike(m.key) {
			return nil, refuse(place + " has a name in it that is not plain, or looks like a key")
		}
		if string(m.raw) == "null" {
			continue
		}
		v, why := r(m.key, m.raw)
		if why != nil {
			return nil, why
		}
		out = append(out, member{m.key, v})
	}
	return out.raw(), nil
}

func models(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	return c.each(place, raw, literalText, func(_ string, raw json.RawMessage) (json.RawMessage, *refusal) {
		return fields(modelFields)(c, "one of its models", raw)
	})
}

// variants are an object of settings by name (OpenCode 1) or a list of objects.
func variants(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	items, ok := parseList(raw)
	if !ok {
		return c.each(place, raw, literalText, func(_ string, raw json.RawMessage) (json.RawMessage, *refusal) {
			return settings(c, place, raw)
		})
	}
	for i := range items {
		var why *refusal
		if items[i], why = fields(variantFields)(c, "one of its variants", items[i]); why != nil {
			return nil, why
		}
	}
	return listJSON(items), nil
}

// settings are options a provider's package reads, or fields of the request's
// body: any name can be in them, at any depth.
func settings(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	return c.each(place, raw, fieldName, func(key string, raw json.RawMessage) (json.RawMessage, *refusal) {
		return c.setting(place, key, raw)
	})
}

func (c *copier) setting(place, key string, raw json.RawMessage) (json.RawMessage, *refusal) {
	name := plainName(key)
	switch raw[0] {
	case '{':
		if name == "headers" {
			return headers(c, place, raw)
		}
		return settings(c, place, raw)
	case '[':
		items, _ := parseList(raw)
		for i := range items {
			var why *refusal
			if items[i], why = c.setting(place, key, items[i]); why != nil {
				return nil, why
			}
		}
		return listJSON(items), nil
	case '"':
		if addressSettings[name] {
			return address(c, place, raw)
		}
		return c.keyOr(place, raw, plainSettings[name])
	}
	if keyName.MatchString(name) { // a number can be a key too
		return nil, refuse(place + keyWritten)
	}
	return raw, nil
}

func headers(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	return c.each(place, raw, fieldName, func(key string, raw json.RawMessage) (json.RawMessage, *refusal) {
		name := plainName(key)
		if name == "httpreferer" {
			return address(c, place, raw)
		}
		return c.keyOr(place, raw, plainHeaders[name])
	})
}

// keyOr is text in a place that takes a key: a reference, nothing at all or,
// where known says that it is no key, plain text.
func (c *copier) keyOr(place string, raw json.RawMessage, known bool) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok {
		return nil, refuse(place + keyWritten)
	}
	ref, is, why := c.reference(place, s)
	switch {
	case why != nil:
		return nil, why
	case is:
		return quoteJSON(ref), nil
	case s == "", known && literalText.MatchString(s) && !keyLike(s):
		return quoteJSON(s), nil
	}
	return nil, refuse(place + keyWritten)
}

// literal is a name: of a model, a family, a state.
func literal(_ *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok || !literalText.MatchString(s) || keyLike(s) {
		return nil, refuse(place + " is not a plain name, or looks like a key")
	}
	return quoteJSON(s), nil
}

// plain is a value of limits, prices and abilities: numbers, yes or no, and
// names, in plainFields.
func plain(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	switch raw[0] {
	case '"':
		return literal(c, place, raw)
	case '[':
		items, _ := parseList(raw)
		for i := range items {
			var why *refusal
			if items[i], why = plain(c, place, items[i]); why != nil {
				return nil, why
			}
		}
		return listJSON(items), nil
	case '{':
		in, _ := parseObject(raw)
		out := object{}
		for _, m := range in {
			if !plainFields[m.key] {
				if hasText(m.raw) {
					return nil, refuse(place + " has a field that Watchtower does not know, and its text can be a key")
				}
				continue
			}
			v, why := plain(c, place, m.raw)
			if why != nil {
				return nil, why
			}
			out = append(out, member{m.key, v})
		}
		return out.raw(), nil
	}
	return raw, nil
}

// identity is a sign-in defined elsewhere in the owner's config, some of them
// by a command; none is copied.
func identity(*copier, string, json.RawMessage) (json.RawMessage, *refusal) {
	return nil, refuse("it signs in with an identity of your opencode.json, which Watchtower does not copy")
}

// packagePattern is the code that OpenCode loads for a provider: only what it
// documents for one. Any other package, a version of one, a path and a file:
// URL would run code that nobody chose for Watchtower's calls.
var packagePattern = regexp.MustCompile(`^(?:(?:aisdk:)?@ai-sdk/[a-z0-9][a-z0-9-]{0,63}` +
	`|@opencode/ai/protocols/openai-transcription` +
	`|@opencode/ai/providers/(?:openai(?:/chat|/responses)?|openai-compatible(?:/responses)?|anthropic(?:-compatible)?` +
	`|google|google-vertex(?:/gemini|/chat|/responses|/messages)?|azure(?:/chat|/responses)?` +
	`|amazon-bedrock(?:/mantle(?:/chat|/messages|/responses)?)?|openrouter|xai))$`)

func packageName(_ *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok || !packagePattern.MatchString(s) || keyLike(s) {
		return nil, refuse(place + " is not one of the provider packages that OpenCode documents (@ai-sdk/…, @opencode/ai/providers/…)")
	}
	return quoteJSON(s), nil
}

func envNames(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	items, ok := parseList(raw)
	if !ok {
		return nil, refuse(place + unknownForm)
	}
	for i, it := range items {
		name, _ := stringOf(it)
		if why := checkEnvName(place, name); why != nil {
			return nil, why
		}
		c.names = append(c.names, name)
		items[i] = quoteJSON(name)
	}
	return listJSON(items), nil
}

// address is an http(s) URL without a user, a query or a fragment, where keys
// go. It can be a reference, or have {env:NAME} in it.
func address(c *copier, place string, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok {
		return nil, refuse(place + unknownForm)
	}
	ref, is, why := c.reference(place, s)
	switch {
	case why != nil:
		return nil, why
	case is:
		return quoteJSON(ref), nil
	case s == "":
		return quoteJSON(s), nil
	}
	plain := envRef.ReplaceAllStringFunc(s, func(ref string) string {
		if _, _, bad := c.reference(place, ref); bad != nil && why == nil {
			why = bad
		}
		return "x"
	})
	if why != nil {
		return nil, why
	}
	u, err := url.Parse(plain)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil ||
		strings.ContainsAny(plain, "?#{}$\"\\<> ") || keyLike(plain) || keyLike(u.Path) {
		return nil, refuse(place + " has an address that is not plain http(s), or with a part that can be a key: write that part, or all of it, as {env:NAME}")
	}
	return quoteJSON(s), nil
}

var (
	// refPattern is text that is one reference, alone or behind the scheme of
	// an Authorization header.
	refPattern = regexp.MustCompile(`^((?i:bearer |basic |token )?)\{(env|file):([^{}"\\\x00-\x1f]+)\}$`)
	envRef     = regexp.MustCompile(`\{env:[^{}]*\}`)
)

// reference reports whether s is a reference, and gives it as it goes in the
// copy: a relative path in full, since the copy is in another folder. "~/"
// stays: OpenCode reads it as the home folder. What it refers to must be
// there, because OpenCode takes a missing one for an empty text. The file is
// not read.
func (c *copier) reference(place, s string) (string, bool, *refusal) {
	m := refPattern.FindStringSubmatch(s)
	if m == nil {
		return "", false, nil
	}
	if m[2] == "env" {
		name := m[3]
		if why := checkEnvName(place, name); why != nil {
			return "", false, why
		}
		switch v := c.env(name); {
		case v == "":
			return "", false, &refusal{category: providers.Auth, why: place + " needs the environment variable " + name +
				", which this call does not have. Watchtower does not read your shell's startup files, and an automation gets no key: a {file:path} works for both"}
		case strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == '"' || r == '\\' }):
			// OpenCode puts the value into the text of the file, permissions
			// and all, before it reads the JSON.
			return "", false, &refusal{category: providers.Auth, why: place + " needs the environment variable " + name +
				", and its value has a quote, a backslash or a line break, which breaks OpenCode's config"}
		}
		c.names = append(c.names, name)
		return s, true, nil
	}
	path := m[3]
	var full string
	switch rest, home := strings.CutPrefix(path, "~/"); {
	case home:
		dir := c.env("HOME")
		if dir == "" {
			dir, _ = os.UserHomeDir()
		}
		full = filepath.Join(dir, rest)
	case filepath.IsAbs(path):
		full = path
	default:
		full = filepath.Join(c.dir, path)
		path = full
	}
	if strings.ContainsAny(path, "{}\"\\") {
		return "", false, refuse(place + " names a file whose path has a brace, a quote or a backslash")
	}
	if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
		return "", false, &refusal{category: providers.Auth, why: place + " names a file for the key that is not there or cannot be read"}
	}
	return m[1] + "{file:" + path + "}", true, nil
}

// ownEnv and ownEnvPrefixes are variables no provider may name. OpenCode sends
// the value of a named one to the provider's server, and they are the
// system's, OpenCode's own, Watchtower's, or the sign-in of another agent:
// never a key of this provider. The API keys of other providers
// (ANTHROPIC_API_KEY, OPENAI_API_KEY) may be named: that is how a gateway for
// them is set up, and the owner wrote it.
var (
	ownEnv = []string{"PATH", "HOME", "SHELL", "USER", "LOGNAME", "PWD", "OLDPWD", "TMPDIR", "LANG", "TERM", "IFS", "ENV", "BASH_ENV",
		"ZDOTDIR", "SSH_AUTH_SOCK"}
	ownEnvPrefixes = []string{"LD_", "DYLD_", "NODE_", "BUN_", "NPM_", "XDG_", "LC_", "OPENCODE_", "WATCHTOWER_", "CLAUDE", "CODEX_"}
	envName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
)

func checkEnvName(place, name string) *refusal {
	if !envName.MatchString(name) || keyLike(name) {
		return refuse(place + " has something that is no name of an environment variable, or looks like a key")
	}
	upper := strings.ToUpper(name)
	if slices.Contains(ownEnv, upper) || slices.ContainsFunc(ownEnvPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) }) {
		return refuse(place + " names the environment variable " + name + ", which is not a provider's key")
	}
	return nil
}

var (
	providerID  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	fieldName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	literalText = regexp.MustCompile(`^[A-Za-z0-9/@][A-Za-z0-9 ._:,/@+~-]{0,199}$`)
	// keyName is a plainName that says key.
	keyName = regexp.MustCompile(`apikey|accesskey|secret|passw|passphrase|credential|authorization|cookie|(?:access|auth|bearer|session|refresh|api)token|^token$|^key$`)

	alnumRun = regexp.MustCompile(`[A-Za-z0-9]{20,}`)
	tokenRun = regexp.MustCompile(`[A-Za-z0-9_+=]{32,}`)
	uuid     = regexp.MustCompile(`(?i)[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)
)

// keyLike reports text that has the shape of a key: one of a known vendor, or
// a long run that no name has. A short or worded secret passes, so it is only
// the second check, in fields that are not for keys.
func keyLike(s string) bool {
	const digits, lower, upper = "0123456789", "abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	return secretShapes.MatchString(s) || uuid.MatchString(s) ||
		slices.ContainsFunc(alnumRun.FindAllString(s, -1), func(run string) bool {
			return len(run) >= 32 || strings.ContainsAny(run, digits)
		}) ||
		slices.ContainsFunc(tokenRun.FindAllString(s, -1), func(run string) bool {
			return strings.ContainsAny(run, digits) && strings.ContainsAny(run, lower) && strings.ContainsAny(run, upper)
		})
}

func stringOf(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}
