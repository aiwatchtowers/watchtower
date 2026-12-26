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

	"watchtower/internal/aiconsent"
	"watchtower/internal/chatsandbox"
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
// something else and the text does not look like a key. Below a field whose name
// says key nothing but references is copied. So a literal key is refused even
// in a field that Watchtower does not know; the price is that harmless text
// there is refused too.

// copyRule copies the value of the field at p; nil is a field that is left out.
type copyRule func(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal)

// place is where in a provider's definition a value is. Names that are not
// plain, or look like a key, are not in its text.
type place struct {
	of     string // `model "m", variant "high"`; "" is the provider itself
	field  string // "options.provider.order"
	secret bool   // a name on the way says key
	header bool   // it is in a list of headers
}

func (p place) String() string {
	switch {
	case p.of == "" && p.field == "":
		return "its definition"
	case p.of != "" && p.field != "":
		return p.of + ", " + p.field
	}
	return p.of + p.field
}

// in is the field key of p.
func (p place) in(key string) place {
	name := key
	if p.secret || !fieldName.MatchString(key) || keyLike(key) {
		key = "(a name that is not shown)"
	}
	p.secret = p.secret || saysKey(name)
	if p.field != "" {
		key = p.field + "." + key
	}
	p.field = key
	return p
}

// part is the model or variant called name of p.
func (p place) part(kind, name string) place {
	text := "a " + kind
	if literalText.MatchString(name) && !keyLike(name) {
		text = kind + ` "` + name + `"`
	}
	if p.of != "" {
		text = p.of + ", " + text
	}
	return place{of: text}
}

// mayBeKey refuses the value at p. It does not know that it is a key.
func (p place) mayBeKey() *refusal {
	what := " has a value that Watchtower does not know to be harmless, so it may be a key: "
	if p.secret {
		what = " is for a key and has something else than a reference (a placeholder counts too): "
	}
	return refuse(p.String() + what + "write it as {env:NAME} or {file:path}, or remove the field")
}

// unknown refuses a field that no rule copies.
func (p place) unknown() *refusal {
	return refuse(p.String() + " is a field that Watchtower does not know, and its text may be a key: remove the field")
}

// copier copies the providers of one config folder.
type copier struct {
	dir     string // {file:…} is relative to it
	env     func(name string) string
	secrets []string // the values of variables in the copies that may be keys
}

var (
	providerFields, modelFields, variantFields map[string]copyRule

	// notCopied are fields a call does not need, whatever is in them.
	notCopied = []string{"id", "name", "release_date", "releaseDate", "experimental", "realtime"}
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
		"whitelist": literals, "blacklist": literals,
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
// text is no key: names of places, modes, levels, durations and upstreams.
var plainSettings = nameSet(
	// opencode.ai/docs/providers, /docs/models, /docs/config and config.json.
	"region", "location", "project", "profile", "resourceName", "transport", "encoding", "service_tier", "application",
	"reasoningEffort", "reasoningSummary", "effort", "type", "mode", "ttl", "warming", "interval", "duration",
	// opencode.ai/v1/docs/models and /v1/docs/providers (OpenCode 1).
	"textVerbosity", "include", "order", "only",
	// The options of the AI SDK's packages that OpenCode passes through
	// (ai-sdk.dev), and the same fields of OpenAI's request body.
	"apiVersion", "thinkingLevel", "promptCacheRetention", "verbosity", "summary")

// addressSettings are the settings with a URL.
var addressSettings = nameSet("baseURL", "enterpriseUrl", "endpoint", "url", "instanceUrl")

// plainHeaders are the headers whose text is no key, and headerFamily the
// start of more of them (Helicone-Property-Session).
var plainHeaders = nameSet(
	// opencode.ai/docs/providers and /docs/models.
	"X-Gateway-Tenant", "X-Model-Tier", "X-Team", "x-bf-dim-team", "x-portkey-config",
	// opencode.ai/v1/docs/providers.
	"Helicone-User-Id", "Helicone-Prompt-Id", "Helicone-Session-Id", "Helicone-Session-Name",
	// Of the providers themselves: Anthropic, OpenAI, OpenRouter.
	"anthropic-version", "anthropic-beta", "openai-beta", "X-Title")

const headerFamily = "heliconeproperty"

func nameSet(names ...string) map[string]bool {
	set := map[string]bool{}
	for _, name := range names {
		set[plainName(name)] = true
	}
	return set
}

func plainName(name string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "").Replace(name))
}

var (
	// nameWord is a word of a camelCase, snake_case, kebab-case or dotted name.
	nameWord = regexp.MustCompile(`[A-Z]+[a-z]*|[a-z]+`)
	// keyWords say key alone, keyEnds at the end of a word (gatewaytoken), and
	// keyParts anywhere in a name.
	keyWords = nameSet("pass", "pwd", "pin", "pins", "pat", "sas", "sig", "cred", "creds", "auth", "oauth", "bearer", "cookie", "cookies",
		"jwt", "otp", "authentication")
	keyEnds  = regexp.MustCompile(`(?:key|token)(?:value)?s?$|^(?:user|client|card|device|login|access|account)(?:pin|pat|sig|sas)$`)
	keyParts = regexp.MustCompile(`apikey|accesskey|privatekey|secret|passw|passcode|accesscode|passphrase|credential|authorization|signature`)
	// noKeys end so and are no key: a prompt cache's key, a gateway's name and
	// a count of model tokens.
	noKeys = regexp.MustCompile(`cachekeys?$|^portkey$|^(?:max|min|budget|num|total|input|output)\w*tokens$`)
	// urlScheme is what stands before the :// of an address.
	urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)
	// countWords make a name with "token" in it a count of model tokens,
	// textWords one with "tokens", and measures at its end one
	// with "token" or "key" a time.
	countWords = nameSet("max", "min", "budget", "limit", "count")
	textWords  = nameSet("total", "input", "output", "reasoning", "thinking", "completion", "prompt", "cached", "num", "context", "per")
	measures   = nameSet("day", "days", "hour", "hours", "minute", "minutes", "second", "seconds", "ms", "ttl", "interval")
)

// words are the words of name in lower case. The last capital of several
// starts the next word: APIKey is api, key.
func words(name string) []string {
	var out []string
	for _, w := range nameWord.FindAllString(name, -1) {
		caps := len(w) - len(strings.TrimLeft(w, "ABCDEFGHIJKLMNOPQRSTUVWXYZ"))
		if caps > 1 && caps < len(w) {
			out = append(out, strings.ToLower(w[:caps-1]))
			w = w[caps-1:]
		}
		out = append(out, strings.ToLower(w))
	}
	return out
}

// saysKey reports a name of a field, a header or a variable whose value is a
// key. A count of tokens is none, nor a token's number in the model's
// vocabulary (token_id; an id_token is a key), nor what is about a prompt
// cache's key.
func saysKey(name string) bool {
	if keyParts.MatchString(plainName(name)) {
		return true
	}
	all := words(name)
	has := func(set map[string]bool) bool { return slices.ContainsFunc(all, func(w string) bool { return set[w] }) }
	for i, w := range all {
		switch {
		case w == "pass" && i+1 < len(all) && all[i+1] == "through":
			continue
		case keyWords[w]:
			return true
		case !keyEnds.MatchString(w), noKeys.MatchString(w),
			w == "key" && i > 0 && all[i-1] == "cache",
			measures[all[len(all)-1]],
			w == "token" && has(countWords),
			w == "token" && i+1 < len(all) && (all[i+1] == "id" || all[i+1] == "ids"),
			w == "tokens" && (has(countWords) || has(textWords)):
			continue
		}
		return true
	}
	return false
}

const unknownForm = " has a form that Watchtower does not know"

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
	secrets := len(c.secrets)
	out, why := fields(providerFields)(c, place{}, raw)
	if why != nil {
		c.secrets = c.secrets[:secrets]
		why.name = name
		return nil, why
	}
	return out, nil
}

// fields is the rule of an object with only these fields.
func fields(rules map[string]copyRule) copyRule {
	return func(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
		in, off := parseObject(raw)
		if off >= 0 {
			return nil, refuse(p.String() + unknownForm)
		}
		out := object{}
		for _, m := range in {
			r, known := rules[m.key]
			switch {
			case string(m.raw) == "null", known && r == nil:
				continue
			case !known:
				if hasText(m.raw) {
					return nil, p.in(m.key).unknown()
				}
				continue
			}
			v, why := r(c, p.in(m.key), m.raw)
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
func (c *copier) each(p place, raw json.RawMessage, name *regexp.Regexp, r func(key string, raw json.RawMessage) (json.RawMessage, *refusal)) (json.RawMessage, *refusal) {
	in, off := parseObject(raw)
	if off >= 0 {
		return nil, refuse(p.String() + unknownForm)
	}
	out := object{}
	for _, m := range in {
		if !name.MatchString(m.key) || keyLike(m.key) || p.secret && !letters.MatchString(m.key) {
			return nil, refuse(p.String() + " has a name in it that is not plain, or looks like a key")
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

func models(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	return c.each(p, raw, literalText, func(name string, raw json.RawMessage) (json.RawMessage, *refusal) {
		return fields(modelFields)(c, p.part("model", name), raw)
	})
}

// variants are an object of settings by name (OpenCode 1) or a list of objects.
func variants(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	items, ok := parseList(raw)
	if !ok {
		return c.each(p, raw, literalText, func(name string, raw json.RawMessage) (json.RawMessage, *refusal) {
			return settings(c, p.part("variant", name), raw)
		})
	}
	for i := range items {
		id := ""
		if in, off := parseObject(items[i]); off < 0 {
			raw, _ := in.get("id")
			id, _ = stringOf(raw)
		}
		var why *refusal
		if items[i], why = fields(variantFields)(c, p.part("variant", id), items[i]); why != nil {
			return nil, why
		}
	}
	return listJSON(items), nil
}

// settings are options a provider's package reads, or fields of the request's
// body: any name can be in them, at any depth.
func settings(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	return c.each(p, raw, fieldName, func(key string, raw json.RawMessage) (json.RawMessage, *refusal) {
		return c.setting(p.in(key), plainName(key), raw)
	})
}

func (c *copier) setting(p place, name string, raw json.RawMessage) (json.RawMessage, *refusal) {
	switch raw[0] {
	case '{':
		if name == "headers" {
			return headers(c, p, raw)
		}
		return settings(c, p, raw)
	case '[':
		items, _ := parseList(raw)
		for i := range items {
			var why *refusal
			if items[i], why = c.setting(p, name, items[i]); why != nil {
				return nil, why
			}
		}
		return listJSON(items), nil
	case '"':
		if addressSettings[name] {
			return address(c, p, raw)
		}
		return c.keyOr(p, raw, plainSettings[name])
	case 't', 'f', 'n':
		return raw, nil
	}
	if p.secret { // a number can be a key too
		return nil, p.mayBeKey()
	}
	return raw, nil
}

func headers(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	p.header = true
	return c.each(p, raw, fieldName, func(key string, raw json.RawMessage) (json.RawMessage, *refusal) {
		name, p := plainName(key), p.in(key)
		if name == "httpreferer" {
			return address(c, p, raw)
		}
		return c.keyOr(p, raw, plainHeaders[name] || strings.HasPrefix(name, headerFamily))
	})
}

// keyOr is text in a place that can take a key: a reference, nothing at all or,
// when no name says key, true, false and, where known says that it is no key,
// plain text.
func (c *copier) keyOr(p place, raw json.RawMessage, known bool) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok {
		return nil, p.mayBeKey()
	}
	known = known && !p.secret
	ref, is, why := c.reference(p, s)
	switch {
	case why != nil:
		return nil, why
	case is:
		c.hide(s, known && !p.header)
		return quoteJSON(ref), nil
	case s == "", !p.secret && (s == "true" || s == "false"), known && literalText.MatchString(s) && !keyLike(s):
		return quoteJSON(s), nil
	}
	return nil, p.mayBeKey()
}

// literal is a name: of a model, a family, a state.
func literal(_ *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok || !literalText.MatchString(s) || keyLike(s) {
		return nil, refuse(p.String() + " is not a plain name, or looks like a key")
	}
	return quoteJSON(s), nil
}

// literals are names of models.
func literals(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	items, ok := parseList(raw)
	if !ok {
		return nil, refuse(p.String() + unknownForm)
	}
	for i := range items {
		var why *refusal
		if items[i], why = literal(c, p, items[i]); why != nil {
			return nil, why
		}
	}
	return listJSON(items), nil
}

// plain is a value of limits, prices and abilities: numbers, yes or no, and
// names, in plainFields.
func plain(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	switch raw[0] {
	case '"':
		return literal(c, p, raw)
	case '[':
		items, _ := parseList(raw)
		for i := range items {
			var why *refusal
			if items[i], why = plain(c, p, items[i]); why != nil {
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
					return nil, p.in(m.key).unknown()
				}
				continue
			}
			v, why := plain(c, p.in(m.key), m.raw)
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
func identity(*copier, place, json.RawMessage) (json.RawMessage, *refusal) {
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

func packageName(_ *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok || !packagePattern.MatchString(s) || keyLike(s) {
		return nil, refuse(p.String() + " is not one of the provider packages that OpenCode documents (@ai-sdk/…, @opencode/ai/providers/…)")
	}
	return quoteJSON(s), nil
}

func envNames(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	items, ok := parseList(raw)
	if !ok {
		return nil, refuse(p.String() + unknownForm)
	}
	for i, it := range items {
		name, _ := stringOf(it)
		if why := checkEnvName(p, name); why != nil {
			return nil, why
		}
		c.secrets = append(c.secrets, c.env(name))
		items[i] = quoteJSON(name)
	}
	return listJSON(items), nil
}

// address is an http(s) URL without a user, a query or a fragment, where keys
// go. It can be a reference, or have {env:NAME} in it.
func address(c *copier, p place, raw json.RawMessage) (json.RawMessage, *refusal) {
	s, ok := stringOf(raw)
	if !ok {
		return nil, refuse(p.String() + unknownForm)
	}
	ref, is, why := c.reference(p, s)
	switch {
	case why != nil:
		return nil, why
	case is:
		c.hideInURL(p, s)
		return quoteJSON(ref), nil
	case s == "":
		return quoteJSON(s), nil
	case p.secret:
		return nil, p.mayBeKey()
	}
	plain := braces.ReplaceAllStringFunc(s, func(part string) string {
		if !strings.HasPrefix(part, "{env:") {
			return part // refused below
		}
		_, is, bad := c.reference(p, part)
		if why == nil {
			why = bad
		}
		if !is {
			return part
		}
		return "x"
	})
	if why != nil {
		return nil, why
	}
	u, err := url.Parse(plain)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil ||
		strings.ContainsAny(plain, "?#{}$\"\\<> ") || keyLike(plain) || keyLike(u.Path) {
		return nil, refuse(p.String() + " has an address that is not plain http(s), or with a part that may be a key: write that part, or all of it, as {env:NAME}, or remove the field")
	}
	c.hideInURL(p, s)
	return quoteJSON(s), nil
}

var (
	// envRef is a reference to a variable in a text whose references are valid.
	envRef = regexp.MustCompile(`\{env:(\w+)\}`)
	// refPattern is text that is one reference, alone or behind the scheme of
	// an Authorization header.
	refPattern = regexp.MustCompile(`^((?i:bearer |basic |token )?)\{(env|file):([^{}"\\\x00-\x1f]+)\}$`)
	braces     = regexp.MustCompile(`\{[^{}]*\}`)
)

// reference reports whether s is a reference, and gives it as it goes in the
// copy: a relative path in full, since the copy is in another folder. "~/"
// stays: OpenCode reads it as the home folder. What it refers to must be
// there, because OpenCode takes a missing one for an empty text. The file is
// not read.
func (c *copier) reference(p place, s string) (string, bool, *refusal) {
	m := refPattern.FindStringSubmatch(s)
	if m == nil {
		return "", false, nil
	}
	if m[2] == "file" {
		path, why := c.keyFile(p, m[3])
		return m[1] + "{file:" + path + "}", why == nil, why
	}
	name := m[3]
	if why := checkEnvName(p, name); why != nil {
		return "", false, why
	}
	switch v := c.env(name); {
	case v == "":
		return "", false, &refusal{category: providers.Auth, why: p.String() + " needs the environment variable " + name +
			", which this call does not have. Watchtower does not read your shell's startup files, and an automation's agent step gets no key: a {file:path} works for both"}
	case strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == '"' || r == '\\' }):
		// OpenCode puts the value into the text of the file, permissions
		// and all, before it reads the JSON.
		return "", false, &refusal{category: providers.Auth, why: p.String() + " needs the environment variable " + name +
			", and its value has a quote, a backslash or a line break, which breaks OpenCode's config"}
	}
	return s, true, nil
}

// hide takes the value of the variable in s out of OpenCode's errors, unless
// the place is harmless and neither its name nor the value looks like a key.
func (c *copier) hide(s string, harmless bool) {
	for _, m := range envRef.FindAllStringSubmatch(s, -1) {
		if v := c.env(m[1]); !harmless || saysKey(m[1]) || keyLike(v) || strings.ContainsAny(v, "@?") {
			c.secrets = append(c.secrets, v)
		}
	}
}

// hideInURL takes what the variables put into the address s out of OpenCode's
// errors, except in its scheme, host and port. In a header, with an @, which
// can end a user's name, and in what is no URL, all of it goes.
func (c *copier) hideInURL(p place, s string) {
	refs := envRef.FindAllStringSubmatchIndex(s, -1)
	full, last := "", 0 // s with the values in it
	ends := make([]int, len(refs))
	for i, m := range refs {
		full += s[last:m[0]] + c.env(s[m[2]:m[3]])
		ends[i], last = len(full), m[1]
	}
	full += s[last:]
	host := 0 // its end
	if scheme, rest, ok := strings.Cut(full, "://"); ok && urlScheme.MatchString(scheme) && !p.header && !p.secret && !strings.Contains(full, "@") {
		host = len(scheme) + len("://") + len(hostText.FindString(rest))
	}
	for i, m := range refs {
		name := s[m[2]:m[3]]
		start := ends[i] - len(c.env(name))
		from := min(max(start, host), ends[i])
		if saysKey(name) || keyLike(full[start:from]) {
			from = start
		}
		// Without its slash, which would make a file's path of it.
		c.secrets = append(c.secrets, strings.TrimLeft(full[from:ends[i]], "/?#"))
	}
}

// keyFile is the path of a {file:path} as it goes in the copy.
func (c *copier) keyFile(p place, path string) (string, *refusal) {
	full := filepath.Clean(path)
	if rest, home := strings.CutPrefix(path, "~/"); home {
		dir := c.env("HOME")
		if dir == "" {
			dir, _ = os.UserHomeDir()
		}
		full = filepath.Join(dir, rest)
	} else if !filepath.IsAbs(path) {
		full = filepath.Join(c.dir, path)
	}
	if !strings.HasPrefix(path, "~/") || strings.Contains(path, "..") {
		path = full // the file that is checked here is the one OpenCode opens
	}
	if secretShapes.MatchString(path) || secretShapes.MatchString(full) {
		return "", refuse(p.String() + " names a file whose path looks like a key: write the key into the file and give the file another name")
	}
	if strings.ContainsAny(path, "{}\"\\") {
		return "", refuse(p.String() + " names a file whose path has a brace, a quote or a backslash")
	}
	info, err := os.Stat(full)
	target, lerr := filepath.EvalSymlinks(full)
	if c.foreign(full) || lerr == nil && c.foreign(target) {
		return "", refuse(p.String() + " names a file of another agent's sign-in, of another program's keys or of Watchtower, which is not a provider's key: put the key into a file of its own")
	}
	if err != nil || lerr != nil || !info.Mode().IsRegular() {
		return "", &refusal{category: providers.Auth, why: p.String() + " names a file for the key that is not there or cannot be read"}
	}
	return path, nil
}

// foreignFiles are, in the home folder, the sign-ins of the other agents that
// chatsandbox's list of secret paths lacks; foreignHomes the variables that
// move an agent's folder. OpenCode would send such a file to the provider's
// server.
var (
	foreignFiles = []string{".codex", ".claude", ".copilot", ".gemini", ".config/github-copilot", ".local/share/opencode"}
	foreignHomes = []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME"}
)

// foreign reports whether path is a secret of the home folder, another
// agent's or Watchtower's, or in one, whatever its case and where a link
// leads. Nothing is read.
func (c *copier) foreign(path string) bool {
	homes := append(chatsandbox.AccountHomes(), c.env("HOME"))
	list := chatsandbox.ExpandSecrets(homes)
	add := func(path string, family bool) {
		if filepath.IsAbs(path) {
			list = append(list, chatsandbox.SecretPath{Path: filepath.Clean(path), Prefix: family})
		}
	}
	for _, home := range homes {
		for _, name := range foreignFiles {
			add(filepath.Join(home, name), false)
		}
		add(filepath.Join(home, ".claude.json"), true) // and its backups
	}
	moved := func(dir string) {
		// One that holds the whole home folder says nothing.
		if !slices.ContainsFunc(homes, func(h string) bool { return chatsandbox.Within(h, filepath.Clean(dir), true) }) {
			add(dir, false)
		}
	}
	for _, env := range []func(string) string{c.env, os.Getenv} {
		for _, name := range foreignHomes {
			moved(env(name))
		}
		moved(filepath.Join(env(dataHomeEnv), "opencode"))
	}
	if config, err := filepath.Abs(aiconsent.ConfigPath()); err == nil && aiconsent.ConfigPath() != "" {
		add(config, true)
	}
	for _, s := range list {
		if target, err := filepath.EvalSymlinks(s.Path); err == nil {
			add(target, s.Prefix)
		}
	}
	_, found := chatsandbox.MatchSecret(list, path)
	return found
}

// ownEnv and ownEnvPrefixes are variables no provider may name. OpenCode sends
// the value of a named one to the provider's server, and they are the
// system's, OpenCode's own, Watchtower's, or the sign-in of another agent:
// never a key of this provider. GITHUB_TOKEN stays allowed: it is the key of
// GitHub Models. The API keys of other providers
// (ANTHROPIC_API_KEY, OPENAI_API_KEY) may be named: that is how a gateway for
// them is set up, and the owner wrote it.
var (
	ownEnv = []string{"PATH", "HOME", "SHELL", "USER", "LOGNAME", "PWD", "OLDPWD", "TMPDIR", "LANG", "TERM", "IFS", "ENV", "BASH_ENV",
		"ZDOTDIR", "SSH_AUTH_SOCK", "GH_TOKEN"}
	ownEnvPrefixes = []string{"LD_", "DYLD_", "NODE_", "BUN_", "NPM_", "XDG_", "LC_", "OPENCODE_", "WATCHTOWER_", "CLAUDE", "CODEX_", "COPILOT_"}
	envName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,99}$`)
)

func checkEnvName(p place, name string) *refusal {
	if !envName.MatchString(name) || keyLike(name) {
		return refuse(p.String() + " has something that is no name of an environment variable, or looks like a key")
	}
	upper := strings.ToUpper(name)
	if slices.Contains(ownEnv, upper) || slices.ContainsFunc(ownEnvPrefixes, func(p string) bool { return strings.HasPrefix(upper, p) }) {
		return refuse(p.String() + " names the environment variable " + name + ", which is not a provider's key")
	}
	return nil
}

var (
	providerID  = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)
	fieldName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	literalText = regexp.MustCompile(`^[A-Za-z0-9/@][A-Za-z0-9 ._:,/@+~-]{0,199}$`)
	hostText    = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]*`)
	letters     = regexp.MustCompile(`^[A-Za-z_-]+$`)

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
