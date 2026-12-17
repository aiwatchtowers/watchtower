// Package workbenchguide holds the watchtower-workbench skill's guide topics:
// the detail an agent needs only at a particular step, read on demand through
// the workbench_guide tool instead of riding in the skill's core (spec
// 2026-12-15-lean-agent-context-design §1, §2). The texts are embedded at
// build time and read-only at run time.
package workbenchguide

import "embed"

//go:embed topics/*.md
var topicFiles embed.FS

// Topic is one guide topic.
type Topic struct {
	// Name is the topic's id, the base name of its file.
	Name string
	// When is one line: when to read the topic.
	When string
	// Text is the topic's Markdown, starting with its section heading.
	Text string
}

// table is every topic in the order Topics lists them, with its "read it
// when" line; TestTopics_EveryFileHasAnEntryAndBack pins it to topics/.
var table = []struct{ name, when string }{
	{"setup", "the owner asks you to set the workbench up, or workbench_info shows an empty description"},
	{"asks", "a spec or plan review loop, a review re-round, a question from the owner's review thread, " +
		"withdrawing an ask, or an ask raised from chat"},
	{"review-rounds", "before you hand work back, and when a `Review round #N` line arrives"},
	{"finishing", "before you call finish_session"},
	{"images", "the owner shared an image for a target"},
	{"git", "the Stop hook reports board drift, a branch merged only in part, or a done_but_unmerged or stale finding"},
	{"blocked", "before you file an ask because you are blocked or need an owner decision"},
	{"board-language", "when unsure which language to write on the board in"},
	{"agents", "before you first post to or read a channel, claim a resource or message a stopped session"},
}

// Topics returns every topic, in a fixed order.
func Topics() []Topic {
	out := make([]Topic, 0, len(table))
	for _, e := range table {
		out = append(out, Topic{Name: e.name, When: e.when, Text: text(e.name)})
	}
	return out
}

// Lookup returns the topic named name; false when there is none.
func Lookup(name string) (Topic, bool) {
	for _, e := range table {
		if e.name == name {
			return Topic{Name: e.name, When: e.when, Text: text(e.name)}, true
		}
	}
	return Topic{}, false
}

// Known reports whether name is a topic; it reads the table only, never a
// topic's text.
func Known(name string) bool {
	for _, e := range table {
		if e.name == name {
			return true
		}
	}
	return false
}

// text is the embedded file of a table entry. A missing file is a build
// defect the package's tests catch, so it panics instead of serving "".
func text(name string) string {
	b, err := topicFiles.ReadFile("topics/" + name + ".md")
	if err != nil {
		panic("workbenchguide: no file for topic " + name + ": " + err.Error())
	}
	return string(b)
}
