// Package pathglob matches slash-separated paths against globs: each segment
// with path.Match, and a "**" segment matches any number of segments.
package pathglob

import (
	"path"
	"strings"
)

// Valid refuses a malformed segment and an empty, "." or ".." one (a
// leading or trailing "/", "a//b", "./x"): no clean relative path has such a
// segment, so the glob could never match.
func Valid(glob string) bool {
	for seg := range strings.SplitSeq(glob, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// Match reports whether the whole of filePath matches glob, a Valid one. It
// fills a table over (glob suffix, path suffix) pairs, so a glob of many
// "**" costs segments × segments steps, not exponential.
func Match(glob, filePath string) bool {
	globs, segs := strings.Split(glob, "/"), strings.Split(filePath, "/")
	// m[i][j]: globs[i:] matches segs[j:].
	m := make([][]bool, len(globs)+1)
	for i := range m {
		m[i] = make([]bool, len(segs)+1)
	}
	m[len(globs)][len(segs)] = true
	for i := len(globs) - 1; i >= 0; i-- {
		for j := len(segs); j >= 0; j-- {
			if globs[i] == "**" {
				m[i][j] = m[i+1][j] || (j < len(segs) && m[i][j+1])
				continue
			}
			if j < len(segs) {
				ok, _ := path.Match(globs[i], segs[j])
				m[i][j] = ok && m[i+1][j+1]
			}
		}
	}
	return m[0][0]
}
