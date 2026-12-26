package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// GitHub's API by its address: a write that does what an owner's gh command
// does is his too. A read is free, and so is a write that opens or edits the
// agent's own pull request, as gh pr create and edit are.

var (
	// apiAddress is a repository's address there, or on a GitHub Enterprise
	// host, and what follows it.
	apiAddress = regexp.MustCompile(`(?i)^(?:--url=)?(?:https?://)?(?:[^/@\s]*@)?(?:(?:api|uploads)\.github\.com(?::\d+)?|[^/\s]+/api/v3)/+(?:repos/[^/\s]+/[^/\s?#]+|repositories/\d+)(/[^\s?#]*)`)
	// apiGraphQL is the address that takes queries and writes alike.
	apiGraphQL = regexp.MustCompile(`(?i)\bapi\.github\.com(?::\d+)?/graphql\b|/api/graphql\b`)
	// apiHost is the host in a text.
	apiHost = regexp.MustCompile(`(?i)(?:^|[^\w.-])(?:api|uploads)\.github\.com\b|[\w.-]+/api/(?:v3|graphql)\b`)

	// apiParts are the parts of a repository a write of which is the owner's.
	apiParts = []struct {
		limit HardLimit
		part  *regexp.Regexp
	}{
		{LimitRelease, regexp.MustCompile(`(?i)/releases\b`)},
		{LimitMainRef, regexp.MustCompile(`(?i)/git/refs\b|/merges\b|/merge-upstream\b|/pulls/[^/\s]+/merge\b`)},
		{LimitOutward, regexp.MustCompile(`(?i)/(?:comments|reviews)\b|/issues/?(?:[^\w/]|$)`)},
	}
	apiTags     = regexp.MustCompile(`(?i)/git/refs/tags\b|refs/tags/`)
	apiRefs     = regexp.MustCompile(`(?i)/git/refs\b`)
	apiContents = regexp.MustCompile(`(?i)/contents/`)
	apiPull     = regexp.MustCompile(`(?i)/pulls/[^/\s"'?#]+/?(?:[^\w/]|$)`)
	// A field of the write's body, in JSON, in code or as name=value.
	apiBranch = regexp.MustCompile(`\bbranch\\?["']?\s*[:=]\s*\\?["']?([^\s"'\\,}&]*)`)
	apiBase   = regexp.MustCompile(`\bbase\\?["']?\s*[:=]\s*\\?["']?([^\s"'\\,}&]*)`)

	// writesInShell is a request that writes in shell text that is not read as
	// commands: a method other than GET, or data to send. writesInCode is one
	// in code.
	writesInShell = regexp.MustCompile("(?:" + strings.Join([]string{
		`(?:-X|--request|--method)["'\s=]*(?:(?i:POST|PUT|PATCH|DELETE)\b|[$\x60])`,
		`\bcurl\b.*\s["']?(?:-[sSfLkivgnNqI]*[dFT]|--(?:data|json|form|upload-file))`,
		`\bwget\b.*\s["']?--(?:post|body)-(?:data|file)`,
		`\b(?:https?|xh|httpie)\s+(?:-\S+\s+)*(?:(?:POST|PUT|PATCH|DELETE)\s|\S+\s+[\w-]+:?=[^=])`,
	}, "|") + ")")
	writesInCode = regexp.MustCompile("(?:" + strings.Join([]string{
		`(?i:\.(?:post|put|patch|delete)\s*\(|Net::HTTP::(?:Post|Put|Patch|Delete)\b|\bMethod(?:Post|Put|Patch|Delete)\b)`,
		`["'\x60](?i:POST|PUT|PATCH|DELETE)\\?["'\x60]`,
		`(?i:\bmethod\\?["']?\s*[:=,]\s*\\?["']?(?:POST|PUT|PATCH|DELETE)\b)`,
		`(?s:\b(?:urlopen|urllib)\b.*[,(]\s*data\s*=)`,
		`\burlopen\s*\([^,\n]*,\s*(?:b["']|\w*(?:data|json|payload|body)\b)`,
	}, "|") + ")")

	// queryInShell is a curl with -G before any data, which makes that data part
	// of the address. The option is no value of another one before it. curlSends
	// are the options that write all the same, and what may hide one: another
	// request, a file of options, a word or a command the shell fills in.
	queryInShell = regexp.MustCompile(`\bcurl(?:\s+(?:["']?[^\s"'-]\S*|-[sSfLkivgnNqI]+|--(?:silent|show-error|fail|location|compressed|include)` +
		`|(?:-[sSfLkivgnNqI]*[HAbeuowm]|--(?:header|user-agent|user|cookie|referer|output|max-time))[\s=]*["']?[^\s"'=-]\S*))*` +
		`\s+["']?(?:-[sSfLkivgnNqI]*G|--get\b)`)
	curlSends = regexp.MustCompile(`\s["']?(?:-[A-Za-z]*[XFTK:]|--(?:request|json|form|upload-file|next|config|no-get)|\$)|\$\(|\x60`)

	// shellPiece ends one command in such text, whatever the quotes say.
	shellPiece = regexp.MustCompile(`[;|&\n]+`)
	// tokenInHeader is the sign-in of a request, which is no address.
	tokenInHeader = regexp.MustCompile(`(?i)\b(?:bearer|token)\s+(?:\$\([^)]*\)|\S+)`)
	otherAddress  = regexp.MustCompile(`(?i)\bhttps?://[^\s$]`)
)

// apiLimits are the owner's limits of a write to where, a repository's part;
// body is the text that says what is written.
func (r PermissionAsk) apiLimits(where, body string) limitSet {
	found := limitSet{}
	for _, p := range apiParts {
		if p.part.MatchString(where) {
			found.add(p.limit)
		}
	}
	if apiRefs.MatchString(where) && apiTags.MatchString(body) {
		delete(found, LimitMainRef)
		found.add(LimitTag)
	}
	if apiGraphQL.MatchString(where) && strings.Contains(strings.ToLower(body), "mutation") {
		found.add(LimitOutward) // the row of merges reads which one
	}
	named := func(field *regexp.Regexp) (values []string) {
		for _, m := range field.FindAllStringSubmatch(body, -1) {
			values = append(values, m[1])
		}
		return values
	}
	if apiContents.MatchString(where) { // with no branch named it is the default one
		if on := named(apiBranch); len(on) == 0 || slices.ContainsFunc(on, r.ownersBase) {
			found.add(LimitMainRef)
		}
	}
	if apiPull.MatchString(where) && slices.ContainsFunc(named(apiBase), r.ownersBase) {
		found.add(LimitMainRef)
	}
	return found
}

// apiSigns are the owner's limits a text shows a write to GitHub's API of. The
// address and its part may stand anywhere in it, unless the command that writes
// names an address of its own.
func (r PermissionAsk) apiSigns(text string) limitSet {
	if !apiHost.MatchString(text) {
		return nil
	}
	both := unquoted(strings.ReplaceAll(text, "\\\n", " "))
	if writesInCode.MatchString(both) {
		return r.apiLimits(both, both)
	}
	found := limitSet{}
	for _, piece := range shellPiece.Split(tokenInHeader.ReplaceAllString(both, ""), -1) {
		switch {
		case !writesInShell.MatchString(piece) || readsByQuery(piece):
		case strings.ContainsAny(piece, "$`") || !otherAddress.MatchString(piece) && !apiHost.MatchString(piece):
			return r.apiLimits(both, both) // its address may stand anywhere
		case apiHost.MatchString(piece):
			found.addAll(r.apiLimits(piece, both))
		}
	}
	return found
}

// readsByQuery reports a piece of shell text that is one curl -G with nothing
// else that writes, as sendsByHTTP reads it in a plain command.
func readsByQuery(piece string) bool {
	return queryInShell.MatchString(piece) && strings.Count(piece, "curl") == 1 && !curlSends.MatchString(piece)
}

// httpPrograms send a request to the address among their words.
var httpPrograms = []string{"curl", "wget", "http", "https", "httpie", "xh"}

// apiCall is what the whole text of a call says about GitHub's API: whether it
// names its host, and the limits of a write to any part it names.
type apiCall struct {
	named  bool
	limits limitSet
}

// api reads the text once for all commands of the call; r was read (readOnce).
func (r PermissionAsk) api() apiCall {
	if r.read.api == nil {
		c := apiCall{named: apiHost.MatchString(r.Summary)}
		if c.named {
			c.limits = r.apiLimits(r.Summary, r.Summary)
		}
		r.read.api = &c
	}
	return *r.read.api
}

// apiWrite are the owner's limits of a command that writes to GitHub's API.
// hidden: the shell makes the address, and the call names one.
func (r PermissionAsk) apiWrite(c shellCmd) (found limitSet, hidden bool) {
	if !slices.Contains(httpPrograms, c.w[0]) || !r.api().named || !sendsByHTTP(c) {
		return nil, false
	}
	made := c.xargs
	for _, w := range c.w[1:] {
		at := []string{w}
		if strings.ContainsAny(w, "$`") {
			at, made = append(at, c.vars.expand(w)...), true
		}
		for _, address := range at {
			if apiGraphQL.MatchString(address) {
				limits := r.apiLimits(address, c.raw)
				if len(limits) == 0 && queryInFile.MatchString(c.raw) {
					return limitSet{LimitOutward: true}, true // as for gh api graphql
				}
				return limits, false
			}
			if m := apiAddress.FindStringSubmatch(address); m != nil {
				if limits := r.apiLimits(m[1], c.raw); len(limits) > 0 {
					return limits, false
				}
			}
		}
	}
	if !made {
		return nil, false
	}
	return r.api().limits, true
}

var (
	curlValued = "XdFTHobBAeumUwxrcCDEKPQtyYzh"
	// curlLongValued take the next word, which may look like an option.
	curlLongValued = []string{"--header", "--user-agent", "--user", "--cookie", "--referer", "--output"}
	httpMethod     = regexp.MustCompile(`^[A-Z]+$`)
	httpItem       = regexp.MustCompile(`^[\w.\[\]-]+(?::=@?|=@?|@)(?:[^=]|$)`)
	queryInFile    = regexp.MustCompile(`(?:-d|--(?:data|json)[\w-]*)[\s="']*[@$]`)
	writesInVars   = regexp.MustCompile(`(?:^|\s)-(?:-(?:data|json|form|upload-file|request|method|post|body)|[A-Za-z]*[XdFT])`)
)

// sendsByHTTP reports a command of httpPrograms that writes: by its method, or
// by data it sends without one. Each request of a curl --next is read alone.
func sendsByHTTP(c shellCmd) bool {
	method, data, query := "", false, false
	args := c.w[1:]
	next := func(i int) string {
		if i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	writes := func() bool {
		if method != "" {
			return !strings.EqualFold(method, "GET") && !strings.EqualFold(method, "HEAD")
		}
		return data && !query
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		name, value, attached := strings.Cut(w, "=")
		switch {
		case strings.HasPrefix(w, "$") && slices.ContainsFunc(c.vars.expand(w), writesInVars.MatchString):
			return true
		case name == "--request" || name == "--method":
			if method = value; !attached {
				method = next(i)
				i++
			}
		case strings.HasPrefix(w, "--data"), strings.HasPrefix(w, "--json"), strings.HasPrefix(w, "--form"), strings.HasPrefix(w, "--upload-file"),
			strings.HasPrefix(w, "--post-"), strings.HasPrefix(w, "--body-"), name == "--raw":
			data = true
		case w == "--get", w == "--no-get":
			query = w == "--get"
		case c.w[0] == "curl" && (w == "--next" || w == "-:"):
			if writes() {
				return true
			}
			method, data, query = "", false, false
		case c.w[0] == "curl" && slices.Contains(curlLongValued, w):
			i++
		case strings.HasPrefix(w, "--"):
		case strings.HasPrefix(w, "-") && c.w[0] == "curl":
			for j := 1; j < len(w); j++ {
				if query = query || w[j] == 'G'; !strings.Contains(curlValued, w[j:j+1]) {
					continue
				}
				value := w[j+1:]
				if value == "" {
					value = next(i)
					i++
				}
				switch w[j] {
				case 'X':
					method = value
				case 'd', 'F', 'T':
					data = true
				}
				break
			}
		case strings.HasPrefix(w, "-"), c.w[0] == "curl", c.w[0] == "wget":
		case method == "" && httpMethod.MatchString(w):
			method = w
		default:
			data = data || httpItem.MatchString(w)
		}
	}
	return writes()
}
