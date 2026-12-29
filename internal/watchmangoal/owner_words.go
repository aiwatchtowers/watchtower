package watchmangoal

import (
	"regexp"
	"strings"

	"watchtower/internal/sessionfeed"
)

var (
	pasteOpenRe = regexp.MustCompile(`<pasted_content\b[^<>]*>`)
	// The lines chatstore writes around the passages the owner comments on
	// (commentBatch); a passage itself is a "> " quote.
	batchLineRe = regexp.MustCompile(`^(\d+\. (On this passage:|Under ".*":)|About these parts of your answers:` +
		`|Comments on the artifact ".*, version \d+\):|Please reply with a new version of this artifact under the same key.*)$`)
)

const (
	skillLineLead = "Use skill "
	skillLineTail = ": load it with load_skill first."
	refLineLead   = "REFERENCED: "
	answersLine   = "Answers:"
	answerArrow   = " → "
)

// ownerWords are the parts of an owner's chat message that the owner wrote,
// each a run of lines with nothing between them: without pastes, fenced
// blocks, quoted lines and the lines the app puts around them. Of an answered
// question card only the answers count, never the agent's questions. A message
// that holds a line of Watchtower's or of another agent has none. A few words
// of the owner's lost this way are the accepted cost; text pasted with no mark
// at all cannot be told from typing.
func ownerWords(text string) []string {
	if sessionfeed.TypedByOthers(text) {
		return nil
	}
	lines := strings.Split(withoutPastes(strings.ReplaceAll(text, "\r\n", "\n")), "\n")
	if strings.HasPrefix(lines[0], skillLineLead) && strings.HasSuffix(lines[0], skillLineTail) {
		lines = lines[1:]
	}
	var out, part []string
	flush := func() {
		if s := strings.TrimSpace(strings.Join(part, "\n")); s != "" {
			out = append(out, s)
		}
		part = nil
	}
	fence, answers, started := "", false, false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, refLineLead) {
			break // the message's last block
		}
		mark := fenceMark(l)
		switch {
		case fence != "":
			if mark == l && strings.HasPrefix(mark, fence) {
				fence = ""
			}
		case mark != "":
			flush()
			fence = mark
		case strings.HasPrefix(l, ">") || batchLineRe.MatchString(l):
			flush()
		case !started && l == answersLine:
			answers = true
		case answers:
			flush()
			if i := strings.LastIndex(l, answerArrow); i >= 0 {
				part = append(part, l[i+len(answerArrow):])
			}
		default:
			part = append(part, l)
		}
		started = started || l != ""
	}
	flush()
	return out
}

// withoutPastes puts a quoted line in place of each <pasted_content …> block.
// The closing tag carries the opening one's attributes, so a paste that holds
// another closing tag stays whole; a block that never closes runs to the end.
func withoutPastes(text string) string {
	var b strings.Builder
	for {
		loc := pasteOpenRe.FindStringIndex(text)
		if loc == nil {
			return b.String() + text
		}
		b.WriteString(text[:loc[0]] + "\n>\n")
		closing := "</" + text[loc[0]+1:loc[1]]
		end := strings.Index(text[loc[1]:], closing)
		if end < 0 {
			return b.String()
		}
		text = text[loc[1]+end+len(closing):]
	}
}

// fenceMark is the run of three or more backticks or tildes l starts with, ""
// when it starts with none.
func fenceMark(l string) string {
	for _, c := range []string{"`", "~"} {
		if n := len(l) - len(strings.TrimLeft(l, c)); n >= 3 {
			return l[:n]
		}
	}
	return ""
}
