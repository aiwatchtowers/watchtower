package chat

import (
	"regexp"
	"strings"
)

var httpStatusRe = regexp.MustCompile(`\b(401|403|429|529)\b`)

// ClassifyErrorText maps a provider error message onto a spec §5 code.
// Order matters: a rejected --resume is session_lost even if it also says
// "error"; an HTTP status is matched as a whole word so an issue key like
// PROJ-4291 is never mistaken for a 429.
func ClassifyErrorText(msg string) (code string, retryable bool) {
	m := strings.ToLower(msg)
	status := httpStatusRe.FindString(m)
	switch {
	case containsAny(m, "no conversation found", "session not found", "could not find session"):
		return CodeSessionLost, false
	case status == "401" || status == "403" ||
		containsAny(m, "not logged in", "/login", "invalid api key", "authentication_error", "oauth token has expired"):
		return CodeAuth, false
	case status == "429" || status == "529" ||
		containsAny(m, "rate limit", "rate_limit", "usage limit", "overloaded"):
		return CodeRateLimit, true
	case containsAny(m, "executable file not found", "cli not found", "no such file or directory"):
		return CodeProviderUnavailable, true
	}
	return CodeInternal, true
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
