package inboxsetup

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"watchtower/internal/db"
)

// Directory is everything a name in the owner's words can mean, read before
// the model call: the numbered names the model is given and, behind them,
// everyone in the connected Slack workspaces, the recent mail senders and
// the synced channels (spec §1.5, D50, C54). Only the numbered names leave
// this Mac.
type Directory struct {
	// Listed are the names the model gets; number n is Listed[n-1].
	Listed []Candidate

	things map[string]*thing // by kind and id
	all    []*thing          // in a stable order
	// loading: the people of a connected workspace were never loaded yet.
	loading bool
}

// thing is one person, channel or project a name can mean. A person has
// every account that is known to be theirs (C56).
type thing struct {
	kind string
	ids  []string
	// unseen is the address of a Slack profile nobody wrote from lately: a
	// rule names it, a label does not count it as an account.
	unseen string
	name   string          // as a label shows it, a channel without its "#"
	also   string          // how Slack shows the person, when that differs
	where  string          // what tells it from another of the same name
	words  map[string]bool // of a person's names
	exact  map[string]bool // what fits only as a whole: addresses, user names, channel and project names
	listed bool
}

func thingKey(kind, id string) string { return kind + "\x00" + id }

// at is the thing number n of the model's list means.
func (dir Directory) at(n int, kind string) (*thing, bool) {
	if n < 1 || n > len(dir.Listed) || dir.Listed[n-1].Kind != kind {
		return nil, false
	}
	t := dir.things[thingKey(kind, dir.Listed[n-1].ID)]
	return t, t != nil
}

// LoadDirectory reads the names for one draft. It only reads.
func LoadDirectory(ctx context.Context, d *db.DB, now time.Time) (Directory, error) {
	listed, err := Candidates(ctx, d, now)
	if err != nil {
		return Directory{}, err
	}
	dir := Directory{Listed: listed, things: map[string]*thing{}}
	accounts, err := d.ListSlackAccounts()
	if err != nil {
		return Directory{}, err
	}
	workspaces := map[int64]string{} // the live ones
	for _, a := range accounts {
		if !a.Enabled || gone(a.Status) || a.CurrentUserID == "" {
			continue
		}
		workspaces[a.ID] = cmp.Or(a.Label, a.TeamName, a.TeamDomain)
		at, err := d.SlackRosterSyncedAt(a.ID)
		if err != nil {
			return Directory{}, err
		}
		dir.loading = dir.loading || at.IsZero()
	}
	if err := dir.addPeople(ctx, d, workspaces, now); err != nil {
		return Directory{}, err
	}
	channels, err := readChannels(ctx, d)
	if err != nil {
		return Directory{}, err
	}
	for _, id := range sortedKeys(channels) {
		if space, live := workspaces[accountOf(id)]; live && channels[id].name != "" {
			dir.add(&thing{kind: KindChannel, ids: []string{id}, name: channels[id].name, where: space, exact: set(plain(channels[id].name))})
		}
	}
	for _, c := range listed {
		if c.Kind == KindProject {
			tracker, _, _ := strings.Cut(c.ID, ":")
			dir.add(&thing{kind: KindProject, ids: []string{c.ID}, name: c.Name, where: map[string]string{"jira": "Jira", "linear": "Linear"}[tracker], exact: set(plain(c.Name))})
		}
	}
	for _, c := range listed {
		if t := dir.things[thingKey(c.Kind, c.ID)]; t != nil {
			t.listed = true
		}
	}
	return dir, nil
}

// addPeople adds the people of the live workspaces and the recent mail
// senders; those with one mail address are one person (C56).
func (dir *Directory) addPeople(ctx context.Context, d *db.DB, workspaces map[int64]string, now time.Time) error {
	profiles, err := readProfiles(ctx, d)
	if err != nil {
		return err
	}
	byMail := map[string]*thing{}
	person := func(id, address, name string, names ...string) *thing {
		address = strings.ToLower(strings.TrimSpace(address))
		t := byMail[address]
		if t == nil {
			t = &thing{kind: KindPerson, name: name, where: address, words: map[string]bool{}, exact: map[string]bool{}}
			if address != "" {
				byMail[address] = t
				t.exact[address] = true
			}
			dir.all = append(dir.all, t)
		}
		t.ids = append(t.ids, id)
		dir.things[thingKey(KindPerson, id)] = t
		for _, n := range names {
			for _, w := range wordsOf(n) {
				t.words[w] = true
			}
		}
		return t
	}
	for _, id := range sortedKeys(profiles) {
		space, live := workspaces[accountOf(id)]
		if !live {
			continue
		}
		p := profiles[id]
		t := person(id, p.email, p.fullName(), p.real, p.display)
		if p.email == "" {
			t.where = "@" + p.username + ", " + space
		} else {
			t.unseen = strings.ToLower(strings.TrimSpace(p.email))
		}
		t.exact[plain(p.username)] = true
		if p.display != "" && plain(p.display) != plain(t.name) {
			t.also = p.display
		}
	}
	senders, err := readMail(ctx, d, now)
	if err != nil {
		return err
	}
	for _, address := range sortedKeys(senders) {
		person(address, address, cmp.Or(senders[address].name, address), senders[address].name).unseen = ""
	}
	for _, t := range dir.all {
		if t.unseen != "" {
			t.ids = append(t.ids, t.unseen)
		}
	}
	return nil
}

func (dir *Directory) add(t *thing) {
	dir.all = append(dir.all, t)
	dir.things[thingKey(t.kind, t.ids[0])] = t
}

// nameRef is a person, a channel or a project as the model's answer names it.
type nameRef struct {
	Name      string   `json:"name"`
	Spellings []string `json:"spellings"`
	Numbers   []int    `json:"numbers"`
	All       bool     `json:"all"`
}

// UnmarshalJSON also takes a bare name: models shorten {"name": "random"} so.
func (ref *nameRef) UnmarshalJSON(b []byte) error {
	var name string
	if json.Unmarshal(b, &name) == nil {
		*ref = nameRef{Name: name}
		return nil
	}
	type object nameRef // without this method
	return json.Unmarshal(b, (*object)(ref))
}

// errNumber: a number that is not in the list, or of another kind.
var errNumber = fmt.Errorf("a number that is not in the list")

// resolve is who or what ref means, or the line that says why it is unclear.
// The comparison decides; a number alone never does. words are the owner's.
func (dir Directory) resolve(kind string, ref nameRef, words string) (found []*thing, line string, err error) {
	var pointed []*thing
	for _, n := range ref.Numbers {
		t, ok := dir.at(n, kind)
		if !ok {
			return nil, "", errNumber
		}
		if !slices.Contains(pointed, t) {
			pointed = append(pointed, t)
		}
	}
	name := clip(ref.Name)
	if name == "" {
		return nil, "", errNumber
	}
	// What the owner wrote in full means itself: no spelling and no number
	// of the model's turns it into something else.
	if exact, full := dir.writtenInFull(kind, ref.Name, words); full {
		pointed, ref = nil, nameRef{Name: ref.Name, All: ref.All}
		if len(exact) > 0 {
			return pick(kind, name, exact, ref.All)
		}
	}
	whole, unsure := true, false // the owner wrote all of the name; none of it
	var parts []string           // what they wrote of it
	if mailAddress(ref.Name) == "" {
		if kind == KindPerson { // a spelling without the last name, or with one the name has not
			ref.Spellings = slices.DeleteFunc(slices.Clone(ref.Spellings), func(way string) bool {
				return mailAddress(way) == "" && (shorter(way, ref.Name) || shorter(ref.Name, way))
			})
		}
		whole, parts = ref.asWritten(words)
		unsure = !whole && (len(parts) == 0 || kind != KindPerson)
	}
	var near, far []*thing
	for _, t := range dir.all {
		if t.kind != kind || !t.fits(ref, words) {
			continue
		}
		if t.listed {
			near = append(near, t)
		} else {
			far = append(far, t)
		}
	}
	if unsure { // the owner did not write this name: the model may only suggest
		pointed = append(near, far...)
		near, far = nil, nil
	}
	fit := near
	if len(near) == 0 || ref.All { // "both" asks about everybody
		fit = append(fit, far...)
	}
	if len(near) > 0 && !ref.All {
		for _, t := range pointed {
			if !slices.Contains(fit, t) {
				fit = append(fit, t)
			}
		}
	}
	if !whole && !unsure {
		// The model added a part of the name, or its case form is too far
		// from it: if what was written fits others too, it is not our choice.
		others := dir.sharing(parts, len(near) > 0)
		if line := partLine(asNamed(ref.Name, parts), fit, others); line != "" {
			return nil, line, nil
		}
	}
	if len(fit) > 0 {
		return pick(kind, name, fit, ref.All)
	}
	if address := mailAddress(ref.Name); kind == KindPerson && address != "" && written(address, words) {
		return []*thing{{kind: KindPerson, ids: []string{address}, name: address}}, "", nil
	}
	if len(pointed) > 0 {
		return nil, maybeLine(name, pointed), nil
	}
	switch {
	case kind == KindChannel:
		return nil, fmt.Sprintf("No channel called “%s” was found.", strings.TrimPrefix(name, "#")), nil
	case kind == KindProject:
		return nil, fmt.Sprintf("No project called “%s” was found.", name), nil
	case dir.loading:
		return nil, fmt.Sprintf("Nobody called “%s” was found yet: Slack is still loading. Try again later.", name), nil
	}
	return nil, fmt.Sprintf("Nobody called “%s” was found in your Slack and recent mail. Check the name in your words.", name), nil
}

// pick is the one thing that fits, or all of them when the owner means all.
func pick(kind, name string, fit []*thing, all bool) ([]*thing, string, error) {
	if len(fit) == 1 || all {
		return fit, "", nil
	}
	return nil, severalLine(kind, name, fit), nil
}

// writtenInFull is what name means as a whole, listed or not, when the owner
// wrote it so: an address, a user name with its "@", a channel or a project.
func (dir Directory) writtenInFull(kind, name, words string) (exact []*thing, full bool) {
	whole := plain(strings.TrimLeft(strings.TrimSpace(name), "#@"))
	if address := mailAddress(name); address != "" {
		whole, full = address, written(address, words)
	} else if kind == KindPerson {
		full = standsIn("@"+whole, words)
	} else {
		full = standsIn(whole, words)
	}
	if !full || whole == "" {
		return nil, false
	}
	for _, t := range dir.all {
		if t.kind == kind && t.exact[whole] {
			exact = append(exact, t)
		}
	}
	// Without one the name may still be known by another spelling; an
	// address has none.
	return exact, len(exact) > 0 || strings.Contains(whole, "@")
}

// asWritten compares the name with the owner's words. whole: they wrote all
// of it, in some form, spelling or alphabet, the words of a longer name side
// by side. Else written are the words of the name that stand there alone.
func (ref nameRef) asWritten(words string) (whole bool, written []string) {
	have := wordsOf(words)
	at := func(w string) (places []int) {
		for i, h := range have {
			if sameStem(w, h) {
				places = append(places, i)
			}
		}
		return places
	}
	parts := wordsOf(ref.Name)
	for _, way := range append([]string{ref.Name}, ref.Spellings...) {
		if p := wordsOf(way); mailAddress(way) == "" && len(p) > 0 && !shorter(way, ref.Name) && sideBySide(p, at) {
			return true, parts
		}
	}
	for _, w := range parts {
		if len(at(w)) > 0 {
			written = append(written, w)
		}
	}
	return false, written
}

// sideBySide: every word has a place, next to the place of another one.
func sideBySide(parts []string, at func(string) []int) bool {
	for i, w := range parts {
		if !slices.ContainsFunc(at(w), func(p int) bool {
			return len(parts) == 1 || slices.ContainsFunc(parts, func(o string) bool {
				return o != parts[i] && slices.ContainsFunc(at(o), func(q int) bool { return q == p-1 || q == p+1 })
			})
		}) {
			return false
		}
	}
	return true
}

// shorter: way has lost a word of name, as "Boris" has of "Boris K". One word
// for two ("Annamaria") has not: it is as long as both, and no word of the
// name is as long as it.
func shorter(way, name string) bool {
	w, n := wordsOf(way), wordsOf(name)
	letters := len(latin.Replace(strings.Join(w, "")))
	about := func(a, b int) bool { return 5*a >= 4*b }
	return len(w) < len(n) && (!about(letters, len(latin.Replace(strings.Join(n, "")))) ||
		slices.ContainsFunc(n, func(one string) bool { return about(len(latin.Replace(one)), letters) }))
}

// sharing are the people with one of these words in their name, in any form;
// only the listed ones when the name already fits a listed person (D50).
func (dir Directory) sharing(parts []string, listed bool) []*thing {
	var out []*thing
	for _, t := range dir.all {
		if t.kind != KindPerson || (listed && !t.listed) {
			continue
		}
		for w := range t.words {
			if slices.ContainsFunc(parts, func(p string) bool { return sameStem(p, w) || sameStem(w, p) }) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// asNamed are these plain words as name writes them.
func asNamed(name string, parts []string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(clip(name)), func(f string) bool {
		return !slices.ContainsFunc(wordsOf(f), func(w string) bool { return slices.Contains(parts, w) })
	}), " ")
}

// partLine is the line when others share the part of a name the owner wrote,
// "" when nobody else does.
func partLine(part string, fit, others []*thing) string {
	all := slices.Clone(fit)
	for _, t := range others {
		if !slices.Contains(all, t) {
			all = append(all, t)
		}
	}
	switch {
	case len(all) == len(fit) && len(fit) <= 1:
		return ""
	case len(all) == 1:
		return maybeLine(part, all)
	}
	names := make([]string, len(all))
	for i, t := range all {
		names[i] = t.shown()
	}
	return fmt.Sprintf("“%s” fits %s. Write the full name as it is here.", part, listed(names))
}

func maybeLine(name string, who []*thing) string {
	names := []string{}
	for _, t := range who[:min(len(who), maxNamed)] {
		names = append(names, t.shown())
	}
	return fmt.Sprintf("“%s” may be %s. If so, write the name that way in your words.", name, strings.Join(names, " or "))
}

// sameStem: written may be a form of the plain word name, in either alphabet.
// Latin words have no cases, so there only an ending "s" may differ. Else the
// words share the first half or the consonants ("Лев" and "Льва", "Швець" and
// "Шевця").
func sameStem(name, written string) bool {
	if name == written {
		return true
	}
	x, y := latin.Replace(name), latin.Replace(written)
	if x == name && y == written {
		return y == x+"s" || y == x+"es" || x == y+"s" || x == y+"es"
	}
	if utf8.RuneCountInString(written) < 2 || x == "" || y == "" {
		return false
	}
	if x == y {
		return true
	}
	if rest, ok := strings.CutPrefix(consonants(y), consonants(x)); ok && len(rest) <= 1 && x[0] == y[0] {
		return true
	}
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return len(x) > 3 && n >= (len(x)+1)/2
}

func consonants(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune("aeiouy", r) {
			return -1
		}
		return r
	}, s)
}

// latin writes plain Russian and Ukrainian letters in Latin ones.
var latin = strings.NewReplacer("а", "a", "б", "b", "в", "v", "г", "g", "ґ", "g", "д", "d", "е", "e", "є", "ye", "ж", "zh", "з", "z",
	"и", "i", "і", "i", "к", "k", "л", "l", "м", "m", "н", "n", "о", "o", "п", "p", "р", "r", "с", "s", "т", "t", "у", "u", "ф", "f",
	"х", "kh", "ц", "ts", "ч", "ch", "ш", "sh", "щ", "shch", "ъ", "", "ы", "y", "ь", "", "э", "e", "ю", "yu", "я", "ya")

// standsIn: name stands in the owner's words, not as a part of a longer one.
func standsIn(name, words string) bool {
	inName := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' }
	text := plain(words)
	for from := 0; name != ""; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if !inName(before) && !inName(after) {
			return true
		}
		from = end
	}
	return false
}

// fits: one way to write the name is the thing's. Every word of it has to be
// a whole word of the person's names; an address, a user name, a channel or
// a project fits as a whole. An address counts only when the owner wrote it.
func (t *thing) fits(ref nameRef, words string) bool {
	for _, way := range append([]string{ref.Name}, ref.Spellings...) {
		if address := mailAddress(way); address != "" {
			if t.exact[address] && written(address, words) {
				return true
			}
			continue
		}
		if whole := plain(strings.TrimLeft(strings.TrimSpace(way), "#@")); whole != "" && t.exact[whole] {
			return true
		}
		parts := wordsOf(way)
		if len(parts) > 0 && len(t.words) > 0 && !slices.ContainsFunc(parts, func(w string) bool { return !t.words[w] }) {
			return true
		}
	}
	return false
}

// shown is the name in a line: a channel with its "#".
func (t *thing) shown() string {
	if t.kind == KindChannel {
		return "#" + t.name
	}
	return t.name
}

// maxNamed is how many of several people a line names.
const maxNamed = 3

// severalLine is D51: the name fits several. Those a last name cannot tell
// apart are shown with what can.
func severalLine(kind, name string, fit []*thing) string {
	count := map[string]int{}
	for _, t := range fit {
		count[plain(t.name)]++
	}
	var names []string
	for _, t := range fit {
		shown := t.shown()
		if t.where != "" && plain(t.where) != plain(t.name) && (count[plain(t.name)] > 1 || kind == KindPerson && len(wordsOf(t.name)) == 1) {
			shown += " (" + t.where + ")"
		}
		names = append(names, shown)
	}
	both := "both"
	if len(fit) > 2 {
		both = "all of them"
	}
	advice := "Add a last name to your words."
	switch {
	case kind != KindPerson:
		advice = "Say in your words that you mean " + both + ", or name one in full."
	case len(count) == 1 && slices.ContainsFunc(fit, func(t *thing) bool { return strings.HasPrefix(t.where, "@") }):
		advice = "Write the address or the @name, or say that you mean " + both + "."
	case len(count) == 1:
		advice = "Write the address, or say that you mean " + both + "."
	}
	return fmt.Sprintf("“%s” fits %s. %s", strings.TrimPrefix(name, "#"), listed(names), advice)
}

// listed is "A and B", with only the first maxNamed of more.
func listed(names []string) string {
	if more := len(names) - maxNamed; more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamed], ", "), more)
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// plain is s for comparing: letter case and accents do not count.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(strings.TrimSpace(s)))
}

// wordsOf are the folded words of a name.
func wordsOf(s string) []string {
	return strings.FieldsFunc(plain(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// mailAddress is s in lower case when it is a bare mail address, else "".
func mailAddress(s string) string {
	s = strings.TrimSpace(s)
	if a, err := mail.ParseAddress(s); err != nil || a.Address != s {
		return ""
	}
	return strings.ToLower(s)
}

// written: address stands in the owner's words, not as a part of a longer one.
func written(address, words string) bool {
	return slices.Contains(strings.FieldsFunc(strings.ToLower(words), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`,;:!?()<>[]{}"'«»“”„`, r)
	}), address) || slices.ContainsFunc(strings.Fields(strings.ToLower(words)), func(w string) bool {
		return strings.TrimRight(strings.Trim(w, `,;:!?()<>[]{}"'«»“”„`), ".") == address
	})
}

func set(values ...string) map[string]bool {
	out := map[string]bool{}
	for _, v := range values {
		out[v] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
