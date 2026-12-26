package chatartifact

import (
	"slices"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	attrs := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	const at = "2026-09-30T10:00:00+03:00"
	for _, c := range []struct {
		name string
		a    Artifact
		ok   bool
	}{
		{"document", Artifact{Kind: "document", Text: "x"}, true},
		{"document empty", Artifact{Kind: "document", Text: " \n"}, false},
		{"html", Artifact{Kind: "html", Text: "<p>x</p>"}, true},
		{"html empty", Artifact{Kind: "html"}, false},
		{"code", Artifact{Kind: "code"}, true},
		{"slack", Artifact{Kind: "slack"}, true},
		{"table", Artifact{Kind: "table", Text: "a,b\n1,\"2,\n3\"\n4\n"}, true},
		{"table no header", Artifact{Kind: "table", Text: "\n"}, false},
		{"table wide row", Artifact{Kind: "table", Text: "a,b\n1,2,3\n"}, false},
		{"table open quote", Artifact{Kind: "table", Text: "a,b\n\"1,2\n"}, false},
		{"event", Artifact{Kind: "event", Attributes: attrs("start", at)}, true},
		{"event utc", Artifact{Kind: "event", Attributes: attrs("start", "2026-09-30T10:00:00Z")}, true},
		{"event days", Artifact{Kind: "event", Attributes: attrs("start", "2026-09-30", "end", "2026-09-30")}, true},
		{"event no start", Artifact{Kind: "event"}, false},
		{"event start no offset", Artifact{Kind: "event", Attributes: attrs("start", "2026-09-30T10:00:00")}, false},
		{"event bad start", Artifact{Kind: "event", Attributes: attrs("start", "tomorrow")}, false},
		{"event bad end", Artifact{Kind: "event", Attributes: attrs("start", at, "end", "later")}, false},
		{"event end in another offset", Artifact{Kind: "event", Attributes: attrs("start", at, "end", "2026-09-30T08:00:00Z")}, true},
		{"event end before start", Artifact{Kind: "event", Attributes: attrs("start", at, "end", "2026-09-30T06:00:00Z")}, false},
		{"event end day before", Artifact{Kind: "event", Attributes: attrs("start", at, "end", "2026-09-29")}, false},
		{"event time to day", Artifact{Kind: "event", Attributes: attrs("start", at, "end", "2026-09-30")}, false},
		{"event day to time", Artifact{Kind: "event", Attributes: attrs("start", "2026-09-30", "end", "2026-10-02T10:00:00Z")}, false},
		{"email bare", Artifact{Kind: "email"}, true},
		{"email", Artifact{Kind: "email", Attributes: attrs("to", "a@example.com, b@example.com", "cc", "c@example.com")}, true},
		{"email bad to", Artifact{Kind: "email", Attributes: attrs("to", "a@example.com, bob")}, false},
		{"email bad cc", Artifact{Kind: "email", Attributes: attrs("cc", "a@example.com;b@example.com")}, false},
	} {
		if err := Validate(c.a); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", c.name, err, c.ok)
		} else if err != nil && (strings.Contains(err.Error(), "bob") || strings.Contains(err.Error(), "tomorrow")) {
			t.Errorf("%s: the error quotes a value: %v", c.name, err)
		}
	}
}

func TestAttributeKeys(t *testing.T) {
	for kind, want := range map[string][]string{
		"event": {"start", "end", "attendees", "location"},
		"email": {"to", "cc", "subject"},
		"slack": {"channel", "thread_ts", "permalink"},
		"code":  {"language"},
		"table": nil, "document": nil, "html": nil,
	} {
		if got := AttributeKeys(kind); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", kind, got, want)
		}
	}
}
