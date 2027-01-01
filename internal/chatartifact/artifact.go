// Package chatartifact changes a chat artifact by passages: the pure half of
// the artifact_edit tool (docs/features/chat-redesign-artifacts.md). It knows nothing of
// the database.
package chatartifact

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	// MaxEdits is the most edits one call may hold.
	MaxEdits = 50
	// MaxBytes is the longest text an edit may leave, in UTF-8 bytes: the
	// last one and each before it.
	MaxBytes = 1 << 20
)

var errTooLarge = errors.New("the artifact would be larger than 1 MB")

// Artifact is one version of a chat artifact.
type Artifact struct {
	Kind, Title, Text string
	Attributes        map[string]string
}

// Edit replaces the one place where OldText stands with NewText.
type Edit struct {
	OldText string `json:"old_text"`
	NewText string `json:"new_text"`
}

// Change is what one call asks for. A nil Title keeps the title; an empty
// attribute value removes the attribute.
type Change struct {
	Edits      []Edit
	Title      *string
	Attributes map[string]string
}

// LineRange is the first and the last changed line of the new text, from 1.
type LineRange [2]int

// Apply returns base with change made, and the changed lines of the new text
// (sorted, touching ranges joined). Edits run in order, each on the text the
// ones before it left. On an error nothing is changed; base never is. A check
// of Validate that base already fails does not refuse the change.
func Apply(base Artifact, change Change) (Artifact, []LineRange, error) {
	if len(change.Edits) > MaxEdits {
		return Artifact{}, nil, fmt.Errorf("%d edits, at most %d in one call", len(change.Edits), MaxEdits)
	}
	next := base
	var spans []span
	for i, e := range change.Edits {
		if e.OldText == "" {
			return Artifact{}, nil, fmt.Errorf("edit %d: old_text is empty; nothing was changed", i+1)
		}
		at, n := find(next.Text, e.OldText)
		if n != 1 {
			return Artifact{}, nil, fmt.Errorf("edit %d: old_text matches %d times, must match exactly once; nothing was changed", i+1, n)
		}
		// Checked before the text is built: 50 edits that grow it must not
		// cost far more than the limit. A longer base may still shrink.
		if size := len(next.Text) - len(e.OldText) + len(e.NewText); size > max(MaxBytes, len(next.Text)) {
			if i == len(change.Edits)-1 {
				return Artifact{}, nil, errTooLarge
			}
			return Artifact{}, nil, fmt.Errorf("edit %d: the text would be larger than 1 MB at that step; nothing was changed", i+1)
		}
		next.Text = next.Text[:at] + e.NewText + next.Text[at+len(e.OldText):]
		for j := range spans {
			spans[j] = spans[j].moved(at, len(e.OldText), len(e.NewText))
		}
		spans = append(spans, span{at, at + len(e.NewText)})
	}
	if change.Title != nil {
		if strings.TrimSpace(*change.Title) == "" {
			return Artifact{}, nil, errors.New("title is empty; leave it out to keep the title")
		}
		next.Title = *change.Title
	}
	var err error
	if next.Attributes, err = withAttributes(base, change.Attributes); err != nil {
		return Artifact{}, nil, err
	}
	if len(next.Text) > MaxBytes {
		return Artifact{}, nil, errTooLarge
	}
	if next.Text == base.Text && next.Title == base.Title && maps.Equal(next.Attributes, base.Attributes) {
		return Artifact{}, nil, errors.New("nothing to change")
	}
	before := failures(base)
	for _, f := range failures(next) {
		if !slices.ContainsFunc(before, func(b failure) bool { return b.check == f.check }) {
			return Artifact{}, nil, f.err
		}
	}
	return next, lineRanges(next.Text, spans), nil
}

func withAttributes(base Artifact, set map[string]string) (map[string]string, error) {
	allowed := AttributeKeys(base.Kind)
	out := maps.Clone(base.Attributes)
	if out == nil {
		out = map[string]string{}
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if !slices.Contains(allowed, name) {
			list := "none"
			if len(allowed) > 0 {
				list = strings.Join(allowed, ", ")
			}
			// Never the name itself: a model wrote it, so it may hold text of a
			// private source, and the error is stored with the action (LIVE-01).
			return nil, fmt.Errorf("%s artifact has no such attribute; allowed: %s", withArticle(base.Kind), list)
		}
		if set[name] != "" {
			out[name] = set[name]
			continue
		}
		if base.Kind == "event" && name == "start" {
			return nil, errors.New("an event must keep its start")
		}
		delete(out, name)
	}
	return out, nil
}

func withArticle(kind string) string {
	if kind != "" && strings.ContainsRune("aeiou", rune(kind[0])) {
		return "an " + kind
	}
	return "a " + kind
}

// find returns where pattern first stands in text and how many times it
// stands there, overlapping ones counted ("aa" is twice in "aaa"). Linear
// (Knuth-Morris-Pratt): both strings come from a model.
func find(text, pattern string) (first, count int) {
	first = -1
	fallback := make([]int, len(pattern))
	for i, k := 1, 0; i < len(pattern); i++ {
		for k > 0 && pattern[i] != pattern[k] {
			k = fallback[k-1]
		}
		if pattern[i] == pattern[k] {
			k++
		}
		fallback[i] = k
	}
	for i, k := 0, 0; i < len(text); i++ {
		for k > 0 && text[i] != pattern[k] {
			k = fallback[k-1]
		}
		if text[i] == pattern[k] {
			k++
		}
		if k == len(pattern) {
			if count == 0 {
				first = i + 1 - len(pattern)
			}
			count++
			k = fallback[k-1]
		}
	}
	return first, count
}

// span is a changed half-open byte range of the text.
type span struct{ from, to int }

// moved is s after oldLen bytes at `at` became newLen bytes.
func (s span) moved(at, oldLen, newLen int) span {
	shift := func(pos, inside int) int {
		switch {
		case pos <= at:
			return pos
		case pos >= at+oldLen:
			return pos + newLen - oldLen
		default:
			return inside
		}
	}
	return span{shift(s.from, at), shift(s.to, at+newLen)}
}

func lineRanges(text string, spans []span) []LineRange {
	last := strings.Count(text, "\n")
	if !strings.HasSuffix(text, "\n") {
		last++
	}
	last = max(last, 1)
	line := func(pos int) int { return min(strings.Count(text[:pos], "\n")+1, last) }
	ranges := make([]LineRange, 0, len(spans))
	for _, s := range spans {
		r := LineRange{line(s.from), line(s.from)}
		if s.to > s.from {
			r[1] = line(s.to - 1) // a line break belongs to the line it ends
		}
		ranges = append(ranges, r)
	}
	slices.SortFunc(ranges, func(a, b LineRange) int { return a[0] - b[0] })
	var out []LineRange
	for _, r := range ranges {
		if n := len(out); n > 0 && r[0] <= out[n-1][1]+1 {
			out[n-1][1] = max(out[n-1][1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}
