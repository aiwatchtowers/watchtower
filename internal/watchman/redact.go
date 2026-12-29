package watchman

import (
	"regexp"
	"strings"
)

const secretMark = "[secret]"

// startsWord is a word boundary, or the two characters \n, \t or \r of an
// escape left in the text (JSON or code pasted as text), whose letter would
// hide the boundary. It is a group: the escape stays.
const startsWord = `(\\[ntr]|\b)`

// wholeSecrets match a secret in full; the whole match but a startsWord is
// replaced.
var wholeSecrets = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`xox[abprs]-[A-Za-z0-9-]{8,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(startsWord + `sk-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(startsWord + `AKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(startsWord + `eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`),
}

// secretValue is a value written out. It ends where a shell substitution
// starts, "$(" or a backtick: that part runs, so it is shown.
const secretValue = `(?:[^\s&"'<>$` + "`" + `]|\$+(?:[^\s&"'<>$(` + "`" + `]|$))+`

// prefixedSecrets keep their label (group 1) and replace only the value.
var prefixedSecrets = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(\b[A-Za-z0-9_.-]*(?:key|token|secret|password|passwd)=)` + secretValue),
}

// bearer matches "Bearer <token>"; the token is redacted only when it looks
// like one (16+ chars with a digit or mixed case), so prose such as
// "Bearer authentication" stays.
var bearer = regexp.MustCompile(`((?:\\[ntr]|\b)Bearer\s+)([A-Za-z0-9._~+/=-]{16,})`)

var (
	hasDigit = regexp.MustCompile(`[0-9]`)
	hasLower = regexp.MustCompile(`[a-z]`)
	hasUpper = regexp.MustCompile(`[A-Z]`)
)

func looksLikeToken(t string) bool {
	return hasDigit.MatchString(t) || (hasLower.MatchString(t) && hasUpper.MatchString(t))
}

// Redact replaces every secret in s with "[secret]". Bearer tokens and
// key|token|secret|password=<value> pairs keep their label and lose the value,
// but for what a shell would run in it (secretValue).
func Redact(s string) string {
	for _, re := range wholeSecrets {
		s = re.ReplaceAllString(s, "${1}"+secretMark) // no group: ${1} is empty
	}
	for _, re := range prefixedSecrets {
		s = re.ReplaceAllString(s, "${1}"+secretMark)
	}
	return bearer.ReplaceAllStringFunc(s, func(m string) string {
		g := bearer.FindStringSubmatch(m)
		if !looksLikeToken(g[2]) {
			return m
		}
		return g[1] + secretMark
	})
}

// Clip cuts s to at most limit runes, ending in "…" when it was cut.
func Clip(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return strings.TrimRight(string(r[:limit-1]), " ") + "…"
}

// OneLine is s redacted, on one line, at most limit runes.
func OneLine(s string, limit int) string {
	return Clip(strings.Join(strings.Fields(Redact(s)), " "), limit)
}

// ItemQuestionLimit caps a work item's question (watchman_items.question).
const ItemQuestionLimit = 2048

// ItemQuestion is the question a work item stores for text: secrets
// redacted, at most ItemQuestionLimit runes.
func ItemQuestion(text string) string {
	return Clip(Redact(strings.TrimSpace(text)), ItemQuestionLimit)
}
