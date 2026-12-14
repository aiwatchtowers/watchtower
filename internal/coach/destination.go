package coach

import (
	"slices"

	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// coach_proposals keeps a destination as a neutral pair (migration 00235):
// the destination (instructions_user, skill_repo, settings_allow, …) and the
// harness id that owns it, "" for the destinations no harness owns. The
// coach's tools, prompt and CLI output keep the names they always had
// (claude_md_user, repo_agents_md, …); each harness module's Coach facet
// lists its names, and the two functions below translate between them. The
// db package stores pairs through them: internal/harness/all installs
// DestinationCodec next to the kind validator, so every process that has the
// harness modules — and only then can a name be translated — also reads and
// writes coach rows by name, whether or not it imports this package.

// DestinationCodec is the db codec over LegacyDestination and LegacyName.
func DestinationCodec() db.CoachDestinationCodec {
	return db.CoachDestinationCodec{
		Encode: func(name string) (string, string, bool) {
			dest, h, ok := LegacyDestination(name)
			return dest, h, ok && h != ""
		},
		Decode: func(dest, h string) (string, bool) {
			name := LegacyName(dest, h)
			return name, name != ""
		},
	}
}

// LegacyDestination is the neutral pair of a destination name: a
// harness-free destination is itself with harness ""; a harness name is the
// registered module's pair. ok false = no destination has that name.
func LegacyDestination(name string) (dest, harnessID string, ok bool) {
	if slices.Contains(db.CoachNeutralDestinations, name) {
		return name, "", true
	}
	for _, h := range harness.With[harness.Coach]() {
		c, _ := harness.As[harness.Coach](h)
		for d, n := range c.CoachDestinations() {
			if n == name {
				return d, string(h.ID()), true
			}
		}
	}
	return "", "", false
}

// LegacyName is the destination name of a neutral pair, the inverse of
// LegacyDestination; "" when the pair names no known destination.
func LegacyName(dest, harnessID string) string {
	if harnessID == "" {
		if slices.Contains(db.CoachNeutralDestinations, dest) {
			return dest
		}
		return ""
	}
	h, err := harness.Lookup(harness.ID(harnessID))
	if err != nil {
		return ""
	}
	c, ok := harness.As[harness.Coach](h)
	if !ok {
		return ""
	}
	return c.CoachDestinations()[dest]
}
