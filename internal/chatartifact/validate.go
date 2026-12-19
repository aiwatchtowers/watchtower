package chatartifact

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
)

// AttributeKeys names the attributes of a kind that an edit may change; nil
// for a kind that has none.
func AttributeKeys(kind string) []string {
	switch kind {
	case "event":
		return []string{"start", "end", "attendees", "location"}
	case "email":
		return []string{"to", "cc", "subject"}
	case "slack":
		return []string{"channel", "thread_ts", "permalink"}
	case "code":
		return []string{"language"}
	}
	return nil
}

// Validate reports the first check of the artifact's kind that it fails.
func Validate(a Artifact) error {
	if f := failures(a); len(f) > 0 {
		return f[0].err
	}
	return nil
}

// An error never quotes the artifact's text or an attribute's value: it is
// kept in the action row, which holds no artifact text.

// failure is one failed check; check names it, so Apply can tell a new
// failure from one the base already had.
type failure struct {
	check string
	err   error
}

// failures lists every check a fails. A table's check that cannot run because
// an earlier one failed is listed as failed too: mending the first must not be
// refused for what it uncovers.
func failures(a Artifact) []failure {
	switch a.Kind {
	case "table":
		return tableFailures(a.Text)
	case "event":
		return eventFailures(a.Attributes)
	case "email":
		var out []failure
		for _, name := range []string{"to", "cc"} {
			if err := checkAddresses(name, a.Attributes[name]); err != nil {
				out = append(out, failure{name, err})
			}
		}
		return out
	case "document", "html":
		if strings.TrimSpace(a.Text) == "" {
			return []failure{{"text", fmt.Errorf("the text of %s artifact cannot be empty", withArticle(a.Kind))}}
		}
	}
	return nil
}

func tableFailures(text string) []failure {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		err = fmt.Errorf("the table is not valid CSV: %w", err)
		return []failure{{"csv", err}, {"header", err}, {"width", err}}
	}
	if len(rows) == 0 || strings.TrimSpace(strings.Join(rows[0], "")) == "" {
		err = errors.New("the table has no header row")
		return []failure{{"header", err}, {"width", err}}
	}
	for i, row := range rows[1:] {
		if len(row) > len(rows[0]) {
			return []failure{{"width", fmt.Errorf("table row %d has %d cells, more than the %d of the header", i+2, len(row), len(rows[0]))}}
		}
	}
	return nil
}

// eventFailures lists only what it compared: an event whose start and end
// cannot be compared fails neither "format" nor "order", so a change that
// mends it into a mixed or a reversed one is refused.
func eventFailures(attrs map[string]string) []failure {
	start, startDay, startErr := parseWhen("start", attrs["start"])
	var out []failure
	if startErr != nil {
		out = append(out, failure{"start", startErr})
	}
	if strings.TrimSpace(attrs["end"]) == "" {
		return out
	}
	end, endDay, endErr := parseWhen("end", attrs["end"])
	if endErr != nil {
		return append(out, failure{"end", endErr})
	}
	if startErr != nil {
		return out
	}
	// The app's calendar link (ArtifactLinks.calendarDates) reads the end only
	// in the start's format, so a mixed event is exported with another end.
	if startDay != endDay {
		return append(out, failure{"format", errors.New("event start and end must both be times or both be days")})
	}
	if end.Before(start) {
		out = append(out, failure{"order", errors.New("the event ends before it starts")})
	}
	return out
}

// parseWhen reads an event's time: ISO 8601 with an offset, or a day.
func parseWhen(name, value string) (at time.Time, day bool, err error) {
	value = strings.TrimSpace(value)
	if at, err = time.Parse(time.DateOnly, value); err == nil {
		return at, true, nil
	}
	if at, err = time.Parse(time.RFC3339, value); err == nil {
		return at, false, nil
	}
	return time.Time{}, false, fmt.Errorf("event %s is neither a time with an offset (2026-09-30T10:00:00+03:00) nor a day (2026-09-30)", name)
}

func checkAddresses(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	for i, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if a, err := mail.ParseAddress(part); err != nil || a.Address != part {
			return fmt.Errorf("email %s: entry %d is not an address; give addresses separated by commas", name, i+1)
		}
	}
	return nil
}
