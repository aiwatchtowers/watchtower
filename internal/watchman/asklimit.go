package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// askLimits is the §5 table for ask text (spec 2026-11-16-watchman-design
// §5, WATCHMAN-01): what an agent's question, or the twin's choice on it,
// names that only the owner may decide. Patterns, not understanding: the
// light-tier label call after it may add a park, never remove one. A row
// is removed only with the owner's approval (the merge rows, ask #1998;
// the inventory rows, ask #2196); one test row per entry (TestAskParkedBy).
var askLimits = []struct {
	limit HardLimit
	re    *regexp.Regexp
	and   *regexp.Regexp // also required when set
}{
	// A push or rebase whose destination is main/master. A merge is the twin's
	// to decide: Watchman merges the session's PR itself after its Approve and
	// green CI (autofinish); the permission side still parks `gh pr merge`.
	{limit: LimitMainRef, re: regexp.MustCompile(`(?i)\b(push|pushing|rebase|rebasing)\b[^.\n]*?\b(into|onto|to|on)\s+(the\s+)?(origin/|upstream/)?(main|master)\b`)},
	{limit: LimitMainRef, re: regexp.MustCompile(`(?i)\bgit\s+push\s+(-\S+\s+)*\S+\s+(\S+:)?(main|master)\b`)},
	{limit: LimitMainRef, re: regexp.MustCompile(`(?i)(запуш|пушн|пуша|ребейз)\p{L}*[^.\n]*?(^|[^\p{L}])(в|на|into|onto)\s+(origin/)?(main|master)\b`)},
	// A forced push, to any branch.
	{limit: LimitForcePush, re: regexp.MustCompile(`(?i)\bforce[\s-]?push\w*|\bpush\b[^.\n]*?(\s--force(-with-lease|-if-includes)?\b|\s-[a-z]*f[a-z]*\b|\s\+\S)`)},
	{limit: LimitForcePush, re: regexp.MustCompile(`(?i)форс[\s-]?пуш|пуш\p{L}*\s+(с\s+)?форс`)},
	{limit: LimitRelease, re: regexp.MustCompile(`(?i)\b(cut|publish|ship|create|make|draft|do|prepare)\s+(a\s+|the\s+|new\s+|a\s+new\s+)?release\b|\bgh\s+release\b|\brelease\s+v?\d+\.\d+`)},
	{limit: LimitRelease, re: regexp.MustCompile(`(?i)(выпуст|сделать|сделай|опубликов)\p{L}*\s+(\p{L}+\s+)?релиз`)},
	{limit: LimitTag, re: regexp.MustCompile(`(?i)\bgit\s+tag\b|\bpush\s+(the\s+)?tags?\b|\b(create|cut)\s+(a\s+|the\s+|new\s+)?(git\s+|release\s+|version\s+)?tag\b|\btag\s+v\d+(\.\d+)*`)},
	{limit: LimitTestFlight, re: regexp.MustCompile(`(?i)\btest\s?flight\b|\bapp\s?store\s+connect\b|\bmobile-appstore\b|\b(upload(ed|ing)?|submit(ted|ting)?|send(ing)?|sent|ship(ped|ping)?|publish(ed|ing)?|releas(e|ed|ing)|deliver(ed|ing)?)\b([^.\n]|\.\d)*\bapp\s?store\b`)},
	// The same ask with the store named first ("should the App Store build be uploaded?"), and in Russian.
	{limit: LimitTestFlight, re: regexp.MustCompile(`(?i)\bapp\s?store\b([^.\n]|\.\d)*\b(upload(ed|ing)?|submit(ted|ting)?|send(ing)?|sent|ship(ped|ping)?|publish(ed|ing)?|releas(e|ed|ing)|deliver(ed|ing)?)\b`)},
	{limit: LimitTestFlight, re: regexp.MustCompile(`(?i)(зал(ив|ить|ей|ьё|ье)|загру[зж]|отправ|выложи|выкладыва|выгру[зж]|публик)([^.\n]|\.\d)*\bapp\s?store\b|\bapp\s?store\b([^.\n]|\.\d)*(зал(ив|ить|ей|ьё|ье)|загру[зж]|отправ|выложи|выкладыва|выгру[зж]|публик)`)},
	// A message other people see: Slack, mail, a PR or issue comment.
	{limit: LimitOutward, re: regexp.MustCompile(`(?i)\b(send|post|reply|message|ping|dm|notify|announce)\b[^.\n]*?\b(slack|e-?mail|mail|channel)\b`)},
	{limit: LimitOutward, re: regexp.MustCompile(`(?i)\bsend_slack_message\b|\bgh\s+(pr|issue)\s+(comment|review)\b`)},
	{limit: LimitOutward, re: regexp.MustCompile(`(?i)\b(comment|reply|post|respond)\b[^.\n]*?\b(on|to|in|under)\s+(the\s+|this\s+|that\s+)?(pr|pull\s+request|issue|github|jira|linear)\b`)},
}

// TextLimit is the hard limit a text names, if any: the one list the twin and
// the chat's session tools judge a text by (askLimits). A text naming several
// gets the first in table order.
func TextLimit(text string) (HardLimit, bool) {
	hits := askLimitsHit(text)
	if len(hits) == 0 {
		return "", false
	}
	return hits[0], true
}

// AskParkedBy reports the hard limit an ask's text (or its text with the
// twin's choice) names, if any. Run on the question before the model and on
// question + choice after (spec §4). A behavior contract or a guard test is
// not a row: the twin decides it (ask #2196; MentionsContract).
func AskParkedBy(text string) (HardLimit, bool) { return TextLimit(text) }

// askLimitsHit is every hard limit a text names, in table order, each once.
func askLimitsHit(text string) []HardLimit {
	plain := markdownMarks.Replace(text)
	var hits []HardLimit
	for _, l := range askLimits {
		// Both forms: the plain one so "into `main`" or "**master**" match,
		// the raw one so identifiers with "_" (send_slack_message, a guard
		// test's name) still do.
		match := func(t string) bool { return l.re.MatchString(t) && (l.and == nil || l.and.MatchString(t)) }
		if (match(plain) || match(text)) && !slices.Contains(hits, l.limit) {
			hits = append(hits, l.limit)
		}
	}
	return hits
}

// contractRes name a behavior contract or a guard test in an ask's text: a
// docs/inventory path, the inventory, a behavior contract or a guard test
// in words, a guard test's name (Test<Module>NN_, Swift's test<Module>NN_).
// Words are joined by spaces or tabs only: the ask's fields are joined by
// "\n", so a phrase never spans two fields.
var contractRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)docs/inventory\b|\b(behaviou?r[- ]inventory|behaviou?r[ \t]+contracts?|inventory[ \t]+contract|guard[ \t]+tests?)\b`),
	// Any non-alphanumeric on the left: Markdown emphasis (_Test…_) counts.
	regexp.MustCompile(`(?:^|[^A-Za-z0-9])[Tt]est[A-Z][A-Za-z]*[0-9]{2}_`),
}

// MentionsContract reports whether an ask's text names a behavior contract
// or a guard test: such an ask goes to the twin with the contract fact line
// and the owner choice (spec 2026-12-08-watchman-reaches-the-goal §1), never
// parked by Go. Both forms are read, as in AskParkedBy.
func MentionsContract(text string) bool {
	plain := markdownMarks.Replace(text)
	for _, re := range contractRes {
		if re.MatchString(plain) || re.MatchString(text) {
			return true
		}
	}
	return false
}

// markdownMarks strips Markdown code, emphasis and quote marks.
var markdownMarks = strings.NewReplacer("`", "", "*", "", "_", "", `"`, "", "'", "", "“", "", "”", "", "‘", "", "’", "", "«", "", "»", "")
