package chatartifact

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func doc(text string) Artifact { return Artifact{Kind: "document", Title: "Plan", Text: text} }

func TestApply_Edits(t *testing.T) {
	for _, c := range []struct {
		name  string
		base  string
		edits []Edit
		want  string
		lines []LineRange
	}{
		{"one edit", "a\nb\nc\n", []Edit{{"b", "B"}}, "a\nB\nc\n", []LineRange{{2, 2}}},
		{"one edit over three lines", "a\nb\nc\n", []Edit{{"b\n", "x\ny\nz\n"}}, "a\nx\ny\nz\nc\n", []LineRange{{2, 4}}},
		{"the second matches what the first made", "a\nb\nc\nd\ne\n", []Edit{{"b", "one"}, {"one", "two"}}, "a\ntwo\nc\nd\ne\n", []LineRange{{2, 2}}},
		{"a later edit above moves the lines of the first", "a\nb\nc\nd\ne\nf\n", []Edit{{"e", "E"}, {"a\n", "a\nnew\n"}}, "a\nnew\nb\nc\nd\nE\nf\n", []LineRange{{1, 2}, {6, 6}}},
		{"deletion", "a\nb\nc\n", []Edit{{"b\n", ""}}, "a\nc\n", []LineRange{{2, 2}}},
		{"deletion of the last line", "a\nb\n", []Edit{{"b\n", ""}}, "a\n", []LineRange{{1, 1}}},
		{"insertion", "a\nc\n", []Edit{{"a\n", "a\nb\n"}}, "a\nb\nc\n", []LineRange{{1, 2}}},
		{"first byte", "abc", []Edit{{"a", "x"}}, "xbc", []LineRange{{1, 1}}},
		{"last byte", "a\nbc", []Edit{{"c", "x"}}, "a\nbx", []LineRange{{2, 2}}},
		{"touching ranges are one", "a\nb\nc\nd\n", []Edit{{"c", "C"}, {"b", "B"}}, "a\nB\nC\nd\n", []LineRange{{2, 3}}},
		{"ranges apart stay two", "a\nb\nc\nd\n", []Edit{{"d", "D"}, {"a", "A"}}, "A\nb\nc\nD\n", []LineRange{{1, 1}, {4, 4}}},
		{"not latin", "план\nсрок\n", []Edit{{"срок", "дата"}}, "план\nдата\n", []LineRange{{2, 2}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, lines, err := Apply(doc(c.base), Change{Edits: c.edits})
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != c.want {
				t.Errorf("text = %q, want %q", got.Text, c.want)
			}
			if !slices.Equal(lines, c.lines) {
				t.Errorf("lines = %v, want %v", lines, c.lines)
			}
			if got.Title != "Plan" || got.Kind != "document" {
				t.Errorf("title or kind changed: %+v", got)
			}
		})
	}
}

func TestApply_Matches(t *testing.T) {
	for _, c := range []struct{ old, want string }{
		{"zzz", "edit 2: old_text matches 0 times, must match exactly once; nothing was changed"},
		{"b", "edit 2: old_text matches 2 times, must match exactly once; nothing was changed"},
	} {
		base := doc("a\nb\nb\n")
		_, _, err := Apply(base, Change{Edits: []Edit{{"a", "A"}, {c.old, "x"}}})
		if err == nil || err.Error() != c.want {
			t.Errorf("err = %v, want %q", err, c.want)
		}
		if base.Text != "a\nb\nb\n" {
			t.Errorf("base changed: %q", base.Text)
		}
	}
	if _, _, err := Apply(doc("a"), Change{Edits: []Edit{{"", "x"}}}); err == nil {
		t.Error("an empty old_text was accepted")
	}
}

func TestApply_OverlappingMatches(t *testing.T) {
	_, _, err := Apply(doc("aaa"), Change{Edits: []Edit{{"aa", "b"}}})
	if err == nil || !strings.Contains(err.Error(), "matches 2 times") {
		t.Fatalf("err = %v, want two matches", err)
	}
	// Long runs stay linear: a quadratic count would not end in test time.
	_, _, err = Apply(doc(strings.Repeat("a", MaxBytes)), Change{Edits: []Edit{{strings.Repeat("a", MaxBytes/2), "b"}}})
	if err == nil || !strings.Contains(err.Error(), "matches 524289 times") {
		t.Fatalf("err = %v, want 524289 matches", err)
	}
}

func TestApply_Limits(t *testing.T) {
	var text strings.Builder
	var edits []Edit
	for i := range MaxEdits + 1 {
		mark := "<" + strings.Repeat("i", i+1) + ">"
		text.WriteString(mark + "\n")
		edits = append(edits, Edit{mark, "x"})
	}
	if _, _, err := Apply(doc(text.String()), Change{Edits: edits[:MaxEdits]}); err != nil {
		t.Errorf("%d edits: %v", MaxEdits, err)
	}
	if _, _, err := Apply(doc(text.String()), Change{Edits: edits}); err == nil || err.Error() != "51 edits, at most 50 in one call" {
		t.Errorf("51 edits: err = %v", err)
	}

	if _, _, err := Apply(doc("a"), Change{Edits: []Edit{{"a", strings.Repeat("b", 1_048_576)}}}); err != nil {
		t.Errorf("1 MB: %v", err)
	}
	if _, _, err := Apply(doc("a"), Change{Edits: []Edit{{"a", strings.Repeat("b", 1_048_577)}}}); err == nil || err.Error() != "the artifact would be larger than 1 MB" {
		t.Errorf("over 1 MB: err = %v", err)
	}

	// Each step is held to the limit: many edits cannot grow the text far
	// past it on the way, even when the last one would make it small again.
	big := strings.Repeat("b", MaxBytes)
	_, _, err := Apply(doc("a1"), Change{Edits: []Edit{{"a", big}, {big, "c"}}})
	if want := "edit 1: the text would be larger than 1 MB at that step; nothing was changed"; err == nil || err.Error() != want {
		t.Errorf("over 1 MB on the way: err = %v, want %q", err, want)
	}
	if got, _, err := Apply(doc("a"), Change{Edits: []Edit{{"a", big}, {big, "c"}}}); err != nil || got.Text != "c" {
		t.Errorf("exactly 1 MB on the way: %v", err)
	}
	// A base already over the limit may be made shorter in steps.
	if _, _, err := Apply(doc(big+"123"), Change{Edits: []Edit{{"1", ""}, {"2", ""}, {"3", ""}}}); err != nil {
		t.Errorf("shortening a text over 1 MB: %v", err)
	}

	same := "Plan"
	for name, ch := range map[string]Change{
		"empty":      {},
		"same text":  {Edits: []Edit{{"a", "a"}}},
		"same title": {Title: &same},
	} {
		if _, _, err := Apply(doc("a"), ch); err == nil || err.Error() != "nothing to change" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestApply_Title(t *testing.T) {
	title := "New"
	got, lines, err := Apply(doc("a"), Change{Title: &title})
	if err != nil || got.Title != "New" || got.Text != "a" || len(lines) != 0 {
		t.Fatalf("got %+v %v %v", got, lines, err)
	}
	blank := " "
	if _, _, err := Apply(doc("a"), Change{Title: &blank}); err == nil {
		t.Error("a blank title was accepted")
	}
}

func TestApply_Attributes(t *testing.T) {
	event := Artifact{Kind: "event", Text: "agenda", Attributes: map[string]string{
		"start": "2026-09-30T10:00:00+03:00", "end": "2026-09-30T11:00:00+03:00", "location": "Room 4",
	}}
	before := maps.Clone(event.Attributes)

	_, _, err := Apply(event, Change{Attributes: map[string]string{"color": "red"}})
	if err == nil || err.Error() != `an event artifact has no attribute "color"; allowed: start, end, attendees, location` {
		t.Errorf("unknown name: err = %v", err)
	}
	_, _, err = Apply(doc("a"), Change{Attributes: map[string]string{"start": "x"}})
	if err == nil || err.Error() != `a document artifact has no attribute "start"; allowed: none` {
		t.Errorf("a kind with none: err = %v", err)
	}

	got, _, err := Apply(event, Change{Attributes: map[string]string{"location": "", "attendees": "a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Attributes["location"]; ok || got.Attributes["attendees"] != "a@example.com" {
		t.Errorf("attributes = %v", got.Attributes)
	}
	if _, _, err := Apply(event, Change{Attributes: map[string]string{"start": ""}}); err == nil || err.Error() != "an event must keep its start" {
		t.Errorf("start removed: err = %v", err)
	}
	if _, _, err := Apply(event, Change{Attributes: map[string]string{"attendees": ""}}); err == nil || err.Error() != "nothing to change" {
		t.Errorf("removing what is not there: err = %v", err)
	}
	if !maps.Equal(event.Attributes, before) {
		t.Errorf("the base's attributes changed: %v", event.Attributes)
	}
}

func TestApply_BaseAlreadyInvalid(t *testing.T) {
	uneven := Artifact{Kind: "table", Text: "a,b\n1,2,3\n"}
	if _, _, err := Apply(uneven, Change{Edits: []Edit{{"1", "9"}}}); err != nil {
		t.Errorf("an uneven table cannot be edited: %v", err)
	}
	if _, _, err := Apply(uneven, Change{Edits: []Edit{{"1", `"1`}}}); err == nil {
		t.Error("an uneven table was made unreadable")
	}
	good := Artifact{Kind: "table", Text: "a,b\n1,2\n"}
	if _, _, err := Apply(good, Change{Edits: []Edit{{"1,2", "1,2,3"}}}); err == nil {
		t.Error("a good table was made uneven")
	}
	// Mending the quote shows the uneven row under it: the base was no better.
	broken := Artifact{Kind: "table", Text: "a,b\n\"1,2,3\n"}
	if _, _, err := Apply(broken, Change{Edits: []Edit{{`"1`, "1"}}}); err != nil {
		t.Errorf("a broken table cannot be mended: %v", err)
	}
	// Local time without an offset: the owner's other fields stay editable.
	local := Artifact{Kind: "event", Attributes: map[string]string{"start": "2026-09-30T10:00"}}
	if _, _, err := Apply(local, Change{Attributes: map[string]string{"location": "Room 4"}}); err != nil {
		t.Errorf("an event with a local start cannot be edited: %v", err)
	}
	if _, _, err := Apply(local, Change{Attributes: map[string]string{"end": "2026-09-30T11:00:00Z"}}); err != nil {
		t.Errorf("an event with a local start cannot be given an end: %v", err)
	}
}

// The calendar link reads an end only in its start's format, so a day with a
// time would be exported as a one-day event.
func TestApply_EventFormats(t *testing.T) {
	const day, at = "2026-09-30", "2026-09-30T10:00:00Z"
	event := func(start, end string) Artifact {
		return Artifact{Kind: "event", Attributes: map[string]string{"start": start, "end": end}}
	}
	set := func(name, value string) Change { return Change{Attributes: map[string]string{name: value}} }
	for name, c := range map[string]struct {
		base   Artifact
		change Change
		ok     bool
	}{
		"end becomes a time":           {event(day, day), set("end", "2026-10-02T10:00:00Z"), false},
		"start becomes a day":          {event(at, "2026-09-30T11:00:00Z"), set("start", day), false},
		"both become days":             {event(at, "2026-09-30T11:00:00Z"), Change{Attributes: map[string]string{"start": day, "end": "2026-10-02"}}, true},
		"mixed before, another change": {event(day, "2026-10-02T10:00:00Z"), set("location", "Room 4"), true},
		"mixed before, mended":         {event(day, "2026-10-02T10:00:00Z"), set("end", "2026-10-02"), true},
	} {
		_, _, err := Apply(c.base, c.change)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok %v", name, err, c.ok)
		}
		if want := "event start and end must both be times or both be days"; !c.ok && (err == nil || err.Error() != want) {
			t.Errorf("%s: err = %v, want %q", name, err, want)
		}
	}
}

// An event whose order could not be compared has not failed it: the change
// that makes the two comparable is refused when they are reversed.
func TestApply_EventMendedToReversed(t *testing.T) {
	const day, at, bad = "2026-09-30", "2026-09-30T10:00:00Z", "next week"
	const reversed = "the event ends before it starts"
	const mixed = "event start and end must both be times or both be days"
	event := func(start, end string) Artifact {
		return Artifact{Kind: "event", Attributes: map[string]string{"start": start, "end": end}}
	}
	set := func(name, value string) Change { return Change{Attributes: map[string]string{name: value}} }
	for name, c := range map[string]struct {
		base   Artifact
		change Change
		want   string // "" passes
	}{
		"mixed to reversed days":             {event(day, "2026-10-01T10:00:00Z"), set("end", "2026-09-29"), reversed},
		"mixed to reversed times":            {event(day, "2026-10-01T10:00:00Z"), set("start", "2026-10-01T11:00:00Z"), reversed},
		"unreadable end to reversed":         {event(at, bad), set("end", "2026-09-30T09:00:00Z"), reversed},
		"unreadable start to reversed":       {event(bad, at), set("start", "2026-09-30T11:00:00Z"), reversed},
		"both unreadable to reversed":        {event(bad, bad), Change{Attributes: map[string]string{"start": day, "end": "2026-09-29"}}, reversed},
		"unreadable end to mixed":            {event(day, bad), set("end", "2026-10-01T10:00:00Z"), mixed},
		"unreadable start to mixed":          {event(bad, day), set("start", at), mixed},
		"mixed to good times":                {event(day, "2026-10-01T10:00:00Z"), set("start", at), ""},
		"mixed and reversed, another change": {event(day, "2026-09-28T10:00:00Z"), set("location", "Room 4"), ""},
		"reversed before, another change":    {event(day, "2026-09-29"), set("location", "Room 4"), ""},
		"unreadable end, another change":     {event(day, bad), set("location", "Room 4"), ""},
		"unreadable start, another change":   {event(bad, day), set("location", "Room 4"), ""},
		"unreadable end to good":             {event(day, bad), set("end", "2026-10-01"), ""},
		"unreadable start to good":           {event(bad, day), set("start", "2026-09-29"), ""},
		"both unreadable, start mended":      {event(bad, bad), set("start", day), ""},
		"both unreadable, end mended":        {event(bad, bad), set("end", day), ""},
	} {
		got := ""
		if _, _, err := Apply(c.base, c.change); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: err = %q, want %q", name, got, c.want)
		}
	}
}
