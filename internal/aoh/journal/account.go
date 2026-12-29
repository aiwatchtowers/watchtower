package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// BatchAccount is one entry of a record's account directory: a writer-local
// account id of a source and its workspace account key (spec §5.1: the
// source plus the provider identity, accounts.AccountKey). The receiver
// cannot invert the writer's ids, so every record names the keys of the
// accounts its rows reference, and Apply maps each through this host's
// account map (handback_account_map) to its own id.
//
// The directory sits inside the sealed record, so it leaves the relay with
// the record: a purge deletes the records named by the purged account's
// tag (internal/aoh/purge) and the purge's key-epoch rotation makes any
// copy left unreadable (spec §6.3 "The relay's copies of a purged
// account"). A record whose rows name another account's ids (a briefing's
// team pulse across workspaces) also names that account's key; it carries
// its own account's tag, so that other account's purge does not delete it
// and only the rotation reaches it (v1 limit).
//
// Gone marks an account the writer no longer has (removed, purged or
// deleted there, its key unmapped, AccountKeys' ErrAccountKeyGone): it
// carries no key, and the receiver treats the reference as gone.
//
// Via is the writer's local account the key is mapped to when it is not
// ID (a removed account whose identity a live account holds now,
// AccountKeys.Key, refreshed by Pack's write recheck); 0 otherwise. It
// ships inside the sealed record (the receiver sees the writer's local id
// but never acts on it: translateAccounts resolves by Key alone); the
// writer reads it so its purge of Via strips the entry too (PURGE-02 step
// "aoh account directories").
type BatchAccount struct {
	Source string `json:"source"`
	ID     int64  `json:"id"`
	Key    string `json:"key"`
	Gone   bool   `json:"gone,omitempty"`
	Via    int64  `json:"via,omitempty"`
}

// accountSources are the sources an account map covers: a value naming
// another kind (a transcript, a calendar feed of no account) passes as is.
var accountSources = []string{"slack", "google", "imap", "jira", "linear", "calendar"}

// errAccountGone: an account a value names is gone (here, AccountGone, or
// on the writer, a Gone directory entry). mapRowAccounts removes the value
// where it can; where it cannot, the row is dropped (translateAccounts).
var errAccountGone = errors.New("account gone here")

// accountFn maps one account reference (source, writer id) to the id the
// row should carry: the same id (collecting) or this host's.
type accountFn func(source string, id int64) (int64, error)

// slackIDRe matches a namespaced Slack id inside JSON: "<account>:<Slack
// id>" (U…, C…, D…, G…, W…, B…, T…), with anything after it.
var slackIDRe = regexp.MustCompile(`^([0-9]+):([A-Z][A-Z0-9]+)`)

// mapRowAccounts returns r with every account reference its table's
// AccountRef names passed through fn (spec §5.1: "apply rewrites account_id
// columns and namespaced strings"): id columns, namespaced Slack ids, the
// ids inside JSON columns, the "@<rule>" values (inbox source keys, learned
// rule scopes, CalDAV/ICS calendar ids, media parents, agent action
// contexts and arguments), in the columns and the natural key alike.
// Columns go in sorted order, so the first error is always the same one.
//
// fn answering errAccountGone (Apply, for an account gone here or on the
// writer) removes that reference where it can: the JSON element holding
// it (mapEmbedded), or, when nullable says the column takes NULL, the
// column's value. Anywhere else (a NOT NULL column, the natural key, a
// projection's id) the error ends it and the caller drops the row.
// nullable nil: any error ends it.
func mapRowAccounts(r Row, fn accountFn, nullable func(col string) (bool, error)) (Row, error) {
	spec, ok := Spec(r.Table)
	if !ok {
		return r, nil
	}
	if p, ok := ProjectionFor(r.Table); ok && r.Op == opProject {
		return mapProjectionRow(r, p, fn)
	}
	out := r
	if r.Owner != nil {
		id, err := fn(r.Owner.Source, r.Owner.ID)
		if err != nil {
			return Row{}, err
		}
		out.Owner = &BatchAccount{Source: r.Owner.Source, ID: id}
	}
	if spec.Account == nil && !hasAccountRemap(spec) {
		return out, nil
	}
	if r.Cols != nil {
		out.Cols = make(map[string]any, len(r.Cols))
		for _, c := range slices.Sorted(maps.Keys(r.Cols)) {
			v := r.Cols[c]
			nv, err := mapColumn(spec, c, v, r.Cols, fn)
			if errors.Is(err, errAccountGone) && nullable != nil {
				ok, nerr := nullable(c)
				if nerr != nil {
					return Row{}, nerr
				}
				if ok {
					nv, err = nil, nil
				}
			}
			if err != nil {
				return Row{}, err
			}
			out.Cols[c] = nv
		}
	}
	if !hostOrigin(spec) && !automationKey(spec) && len(r.NKey) > 0 {
		elems, err := keyElems(spec, r.NKey)
		if err != nil {
			return Row{}, err
		}
		if elems != nil {
			ctxCols := contextCols(spec, r, elems)
			changed := false
			for i, c := range spec.NaturalKey {
				nv, err := mapColumn(spec, c, elems[i], ctxCols, fn)
				if err != nil {
					return Row{}, err
				}
				if nv != elems[i] {
					elems[i], changed = nv, true
				}
			}
			if changed {
				raw, err := encodeJSON(elems)
				if err != nil {
					return Row{}, err
				}
				out.NKey = raw
			}
		}
	}
	return out, nil
}

// keyElems decodes a natural key; nil when it does not have the table's
// natural key's length (kept as written).
func keyElems(spec TableSpec, nkey []byte) ([]any, error) {
	var elems []any
	d := json.NewDecoder(bytes.NewReader(nkey))
	d.UseNumber()
	if err := d.Decode(&elems); err != nil {
		return nil, fmt.Errorf("malformed key: %w", err)
	}
	if len(elems) != len(spec.NaturalKey) {
		return nil, nil
	}
	return elems, nil
}

// contextCols is the columns the rules reading a row's other columns (an
// "@<col>" source, a by-kind column) read: the row's own, or, for a
// delete, which carries none, the natural key's fields.
func contextCols(spec TableSpec, r Row, elems []any) map[string]any {
	if r.Cols != nil {
		return r.Cols
	}
	cols := make(map[string]any, len(elems))
	for i, c := range spec.NaturalKey {
		cols[c] = elems[i]
	}
	return cols
}

// ownAccounts is a row's own accounts: its Owner and its primaryAccount
// (read from its columns, or a delete's natural key). Apply drops a row
// when one of them is gone (translateAccounts).
func ownAccounts(r Row) []BatchAccount {
	var out []BatchAccount
	if r.Owner != nil {
		out = append(out, BatchAccount{Source: r.Owner.Source, ID: r.Owner.ID})
	}
	spec, ok := Spec(r.Table)
	if !ok {
		return out
	}
	if p, ok := ProjectionFor(r.Table); ok && r.Op == opProject {
		if src := projectionSource(p.Table); src != "" {
			if id := asID(r.Cols["id"]); id > 0 {
				out = append(out, BatchAccount{Source: src, ID: id})
			}
		}
		return out
	}
	cols := r.Cols
	if cols == nil && len(r.NKey) > 0 {
		if elems, err := keyElems(spec, r.NKey); err == nil && elems != nil {
			cols = contextCols(spec, r, elems)
		}
	}
	if src, id, ok := primaryAccount(spec, cols); ok {
		out = append(out, BatchAccount{Source: src, ID: id})
	}
	return out
}

// asID reads an integer id value; 0 when it is none.
func asID(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		id, _ := x.Int64()
		return id
	case int64:
		return x
	case float64:
		return int64(x)
	}
	return 0
}

// hasAccountRemap says whether a table's Remap holds an account-bearing
// rule of its own (calendar ids, media parents, action contexts).
func hasAccountRemap(spec TableSpec) bool {
	for _, p := range spec.Remap {
		if p == "@calendar_id" || p == "@media_parent" || p == "@agent_action_context" {
			return true
		}
	}
	return false
}

// mapColumn maps the account references of column c's value v (cols: the
// row's other columns, for the rules that read them).
func mapColumn(spec TableSpec, c string, v any, cols map[string]any, fn accountFn) (any, error) {
	if v == nil {
		return v, nil
	}
	a := spec.Account
	if a == nil {
		a = &AccountRef{}
	}
	rule := a.Rules[c]
	if rule == "" {
		if p := spec.Remap[c]; strings.HasPrefix(p, "@") && refApplies(spec, c, cols) {
			rule = p
		}
	}
	switch rule {
	case "@inbox_source_key":
		return mapString(v, func(s string) (string, error) { return mapInboxSourceKey(s, fn) })
	case "@learned_rule_scope":
		return mapString(v, func(s string) (string, error) { return mapLearnedScope(s, fn) })
	case "@inbox_rule_ids":
		return mapString(v, func(s string) (string, error) { return mapInboxRuleIDs(s, fn) })
	case "@calendar_id":
		return mapString(v, func(s string) (string, error) { return mapCalendarID(s, fn) })
	case "@media_parent":
		return mapString(v, func(s string) (string, error) { return mapMediaParent(s, fn) })
	case "@agent_action_context":
		if asText(cols["context_type"]) != "reaction" {
			return v, nil // a run, output or inbox id: Remap's, no account
		}
		return mapString(v, func(s string) (string, error) { return mapNamespaced(s, fn) })
	case "@agent_action_args":
		return mapString(v, func(s string) (string, error) { return mapActionArgs(s, asText(cols["tool"]), fn) })
	case "@calendar_account":
		// A Google calendar id carries no local id and passes; a CalDAV or
		// ICS one ("<provider>:<calendar account>…") is mapped like the
		// Remap's "@calendar_id", which the rule shadows.
		return mapString(v, func(s string) (string, error) { return mapCalendarID(s, fn) })
	}
	if a.IDColumn == c {
		if src := accountSourceOf(a, cols); src != "" {
			return mapIDValue(v, src, fn)
		}
		return v, nil
	}
	if kind := byKindOf(a, c, cols); kind != "" && !slices.Contains(a.NamespacedColumns, c) {
		return mapIDValue(v, purgeSource(kind), fn)
	}
	if slices.Contains(a.NamespacedColumns, c) {
		return mapString(v, func(s string) (string, error) { return mapNamespaced(s, fn) })
	}
	for _, e := range a.NamespacedEmbedded {
		col, path, _ := strings.Cut(e, ":")
		if col == c {
			return mapString(v, func(s string) (string, error) { return mapEmbedded(s, path, fn) })
		}
	}
	return v, nil
}

// byKindOf is the ByKind kind whose column is c in this row, "" otherwise.
func byKindOf(a *AccountRef, c string, cols map[string]any) string {
	if len(a.ByKind) == 0 {
		return ""
	}
	kind := asText(cols[strings.TrimPrefix(a.Source, "@")])
	if a.ByKind[kind] == c {
		return kind
	}
	return ""
}

// accountSourceOf is the source of a's IDColumn in a row: the literal
// source, or the purge source of the column "@<col>" names; "" when it
// names no account source.
func accountSourceOf(a *AccountRef, cols map[string]any) string {
	src := a.Source
	if strings.HasPrefix(src, "@") {
		src = purgeSource(asText(cols[strings.TrimPrefix(src, "@")]))
	}
	if !slices.Contains(accountSources, src) {
		return ""
	}
	return src
}

// mapIDValue maps an integer account id column. Zero or a negative id
// names no account and passes.
func mapIDValue(v any, source string, fn accountFn) (any, error) {
	var id int64
	switch x := v.(type) {
	case json.Number:
		id, _ = x.Int64() // not an integer: id 0, kept as written below
	case int64:
		id = x
	case float64:
		id = int64(x)
	default:
		return v, nil
	}
	if id <= 0 {
		return v, nil
	}
	n, err := fn(source, id)
	if err != nil {
		return nil, err
	}
	if n == id {
		return v, nil
	}
	return json.Number(strconv.FormatInt(n, 10)), nil
}

// mapString applies f to a string value; any other value passes.
func mapString(v any, f func(string) (string, error)) (any, error) {
	s, ok := v.(string)
	if !ok || s == "" {
		return v, nil
	}
	out, err := f(s)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// mapPrefixID maps the leading "<id>:" of s as an account of source; s
// without one passes.
func mapPrefixID(s, source string, fn accountFn) (string, error) {
	pre, rest, ok := strings.Cut(s, ":")
	if !ok || pre == "" || strings.Trim(pre, "0123456789") != "" {
		return s, nil
	}
	id := positiveID(pre)
	if id == 0 {
		return s, nil
	}
	n, err := fn(source, id)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(n, 10) + ":" + rest, nil
}

// mapNamespaced maps a namespaced Slack id "<account>:<raw>" (with
// anything after it, "<channel>@<ts>").
func mapNamespaced(s string, fn accountFn) (string, error) {
	return mapPrefixID(s, "slack", fn)
}

// mapEmbedded maps the namespaced Slack ids at path inside a column
// value, and nowhere else: free text that only looks like one ("2:QA
// checks passed") is never touched. path "" means "$[*]" for a JSON value
// (an array of ids) and the value itself otherwise (one namespaced string,
// "<channel>@<ts>"). A value that is not the JSON its path expects is
// kept as written. An id fn answers gone (errAccountGone) is removed with
// the array element holding it (a team pulse entry, an id of a list),
// never rewritten to another account; with no array on its path the error
// goes to the caller (the column).
func mapEmbedded(s, path string, fn accountFn) (string, error) {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "[") && !strings.HasPrefix(t, "{") {
		if path == "" && slackIDRe.MatchString(s) {
			return mapNamespaced(s, fn)
		}
		return s, nil
	}
	if path == "" {
		path = "$[*]"
	}
	steps, err := parseJSONPath(path)
	if err != nil {
		return "", err
	}
	d := json.NewDecoder(strings.NewReader(t))
	d.UseNumber()
	var v any
	if !decodes(d, &v) {
		return s, nil // not JSON after all: kept as written
	}
	changed := false
	nv, err := atJSONPath(v, steps, func(y string) (string, error) {
		if !slackIDRe.MatchString(y) {
			return y, nil
		}
		out, err := mapNamespaced(y, fn)
		changed = changed || out != y || errors.Is(err, errAccountGone)
		return out, err
	})
	if err != nil {
		return "", err
	}
	if !changed {
		return s, nil
	}
	raw, err := encodeJSON(nv)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// pathStep is one step of a NamespacedEmbedded JSON path: every element
// of an array ("[*]"), the elements whose field equals a value
// ("[?(@.k=='v')]"), or an object's field (".f").
type pathStep struct {
	all        bool
	key, value string // a filter
	field      string
}

var pathFilterRe = regexp.MustCompile(`^\[\?\(@\.([A-Za-z0-9_]+)=='([^']*)'\)\]`)
var pathFieldRe = regexp.MustCompile(`^\.([A-Za-z0-9_]+)`)

// parseJSONPath reads the small JSON path subset NamespacedEmbedded uses:
// "$" then "[*]", "[?(@.k=='v')]" and ".field" steps.
func parseJSONPath(p string) ([]pathStep, error) {
	rest, ok := strings.CutPrefix(p, "$")
	if !ok {
		return nil, fmt.Errorf("json path %q: not rooted at $", p)
	}
	var steps []pathStep
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "[*]"):
			steps = append(steps, pathStep{all: true})
			rest = rest[len("[*]"):]
		case pathFilterRe.MatchString(rest):
			m := pathFilterRe.FindStringSubmatch(rest)
			steps = append(steps, pathStep{key: m[1], value: m[2]})
			rest = rest[len(m[0]):]
		case pathFieldRe.MatchString(rest):
			m := pathFieldRe.FindStringSubmatch(rest)
			steps = append(steps, pathStep{field: m[1]})
			rest = rest[len(m[0]):]
		default:
			return nil, fmt.Errorf("json path %q: cannot read %q", p, rest)
		}
	}
	return steps, nil
}

// atJSONPath applies leaf to every string steps reach in x; a value of
// another shape on the way is left as it is. An array element whose leaf
// answers errAccountGone is removed from its array.
func atJSONPath(x any, steps []pathStep, leaf func(string) (string, error)) (any, error) {
	if len(steps) == 0 {
		if y, ok := x.(string); ok {
			return leaf(y)
		}
		return x, nil
	}
	st := steps[0]
	if st.field != "" {
		y, ok := x.(map[string]any)
		if !ok {
			return x, nil
		}
		if fv, ok := y[st.field]; ok {
			nv, err := atJSONPath(fv, steps[1:], leaf)
			if err != nil {
				return nil, err
			}
			y[st.field] = nv
		}
		return x, nil
	}
	y, ok := x.([]any)
	if !ok {
		return x, nil
	}
	kept := y[:0]
	for i := range y {
		if !st.all {
			el, ok := y[i].(map[string]any)
			if !ok {
				kept = append(kept, y[i])
				continue
			}
			if fv, ok := el[st.key].(string); !ok || fv != st.value {
				kept = append(kept, y[i])
				continue
			}
		}
		nv, err := atJSONPath(y[i], steps[1:], leaf)
		if errors.Is(err, errAccountGone) {
			continue
		}
		if err != nil {
			return nil, err
		}
		kept = append(kept, nv)
	}
	return kept, nil
}

// mapInboxSourceKey maps an inbox item's channel_id or sender_user_id:
// "gmail:<account>:…", "imap:<account>:…", a CalDAV/ICS id, or a
// namespaced Slack id; a Jira or Linear key or a fixed value passes.
func mapInboxSourceKey(s string, fn accountFn) (string, error) {
	switch {
	case strings.HasPrefix(s, "gmail:"):
		rest, err := mapPrefixID(s[len("gmail:"):], "google", fn)
		return "gmail:" + rest, err
	case strings.HasPrefix(s, "imap:"):
		rest, err := mapPrefixID(s[len("imap:"):], "imap", fn)
		return "imap:" + rest, err
	case strings.HasPrefix(s, "caldav:") || strings.HasPrefix(s, "ics:"):
		return mapCalendarID(s, fn)
	case slackIDRe.MatchString(s):
		return mapNamespaced(s, fn)
	}
	return s, nil
}

// mapLearnedScope maps inbox_learned_rules.scope_key, optionally behind a
// pipeline prefix: "channel:gmail:<account>:…", "channel:imap:<account>:…",
// "channel:<slack account>:<id>", "sender:<slack account>:<id>"; a mail
// sender's address names none.
func mapLearnedScope(s string, fn accountFn) (string, error) {
	prefix, k := "", s
	if !strings.HasPrefix(k, "channel:") && !strings.HasPrefix(k, "sender:") {
		p, rest, ok := strings.Cut(k, ":")
		if !ok {
			return s, nil
		}
		prefix, k = p+":", rest
	}
	var out string
	var err error
	switch {
	case strings.HasPrefix(k, "channel:gmail:"):
		out, err = mapPrefixID(k[len("channel:gmail:"):], "google", fn)
		out = "channel:gmail:" + out
	case strings.HasPrefix(k, "channel:imap:"):
		out, err = mapPrefixID(k[len("channel:imap:"):], "imap", fn)
		out = "channel:imap:" + out
	case strings.HasPrefix(k, "channel:"):
		out, err = mapNamespaced(k[len("channel:"):], fn)
		out = "channel:" + out
	case strings.HasPrefix(k, "sender:"):
		out, err = mapNamespaced(k[len("sender:"):], fn)
		out = "sender:" + out
	default:
		return s, nil
	}
	if err != nil {
		return "", err
	}
	return prefix + out, nil
}

// mapInboxRuleIDs maps inbox_rules.senders or channels: a JSON array of
// inbox item sender_user_id or channel_id values, each mapped like
// mapInboxSourceKey (a namespaced Slack id, "gmail:<account>:…",
// "imap:<account>:…"; a mail address or any other text passes). Text that
// is not a JSON array is kept as written, and so is an array no element of
// which changed. An element whose account is gone (errAccountGone) leaves
// the array, as an id leaves any list (mapEmbedded); when the last one
// leaves, the error goes to the caller, who drops the row: an empty array
// means "any", so the rule would match everybody.
func mapInboxRuleIDs(s string, fn accountFn) (string, error) {
	var elems []any
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	if !decodes(d, &elems) || d.More() {
		return s, nil
	}
	kept := make([]any, 0, len(elems))
	changed := false
	for _, e := range elems {
		id, ok := e.(string)
		if !ok {
			kept = append(kept, e)
			continue
		}
		out, err := mapInboxSourceKey(id, fn)
		if errors.Is(err, errAccountGone) {
			changed = true
			continue
		}
		if err != nil {
			return "", err
		}
		changed = changed || out != id
		kept = append(kept, out)
	}
	if !changed {
		return s, nil
	}
	if len(kept) == 0 {
		return "", errAccountGone
	}
	raw, err := encodeJSON(kept)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// mapCalendarID maps a CalDAV/ICS calendar or event id
// "<provider>:<calendar account>[:…]" (db.CalendarAccountCalendarID); a
// Google id passes.
func mapCalendarID(s string, fn accountFn) (string, error) {
	for _, p := range []string{"caldav:", "ics:"} {
		if strings.HasPrefix(s, p) {
			rest := s[len(p):]
			if !strings.Contains(rest, ":") {
				rest += ":"
				out, err := mapPrefixID(rest, "calendar", fn)
				return p + strings.TrimSuffix(out, ":"), err
			}
			out, err := mapPrefixID(rest, "calendar", fn)
			return p + out, err
		}
	}
	return s, nil
}

// mapMediaParent maps a media item's parent_key or scope
// (db.MediaParent.Key and Scope): "slack:<namespaced channel>:<ts>" or
// "slack:<account>", "gmail:<account>:…", "imap:<account>:…".
func mapMediaParent(s string, fn accountFn) (string, error) {
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return s, nil
	}
	src := map[string]string{"slack": "slack", "gmail": "google", "imap": "imap"}[kind]
	if src == "" {
		return s, nil
	}
	if !strings.Contains(rest, ":") {
		out, err := mapPrefixID(rest+":", src, fn)
		return kind + ":" + strings.TrimSuffix(out, ":"), err
	}
	out, err := mapPrefixID(rest, src, fn)
	return kind + ":" + out, err
}

// mapActionArgs maps an agent action's args_json: "$.account_id" of the
// tool's connector account and, for send_slack_message, the pinned
// "$.target.account_id" and "$.candidates[*].account_id".
func mapActionArgs(s, tool string, fn accountFn) (string, error) {
	src := actionToolSource(tool)
	if src == "" {
		return s, nil
	}
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var args map[string]any
	if !decodes(d, &args) {
		return s, nil // not a JSON object: kept as written
	}
	changed := false
	set := func(m map[string]any) error {
		v, ok := m["account_id"]
		if !ok {
			return nil
		}
		nv, err := mapIDValue(v, src, fn)
		if err != nil {
			return err
		}
		if nv != v {
			m["account_id"], changed = nv, true
		}
		return nil
	}
	if err := set(args); err != nil {
		return "", err
	}
	if t, ok := args["target"].(map[string]any); ok {
		if err := set(t); err != nil {
			return "", err
		}
	}
	if cs, ok := args["candidates"].([]any); ok {
		for _, c := range cs {
			if m, ok := c.(map[string]any); ok {
				if err := set(m); err != nil {
					return "", err
				}
			}
		}
	}
	if !changed {
		return s, nil
	}
	raw, err := encodeJSON(args)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// actionToolSource is the account source of an agent action tool's
// "account_id": Slack for send_slack_message, Jira for the Jira and
// Confluence tools (an Atlassian site is a jira_accounts row), Linear for
// the Linear ones; "" for a tool with no connector account.
func actionToolSource(tool string) string {
	switch {
	case strings.Contains(tool, "slack"):
		return "slack"
	case strings.Contains(tool, "jira") || strings.Contains(tool, "confluence"):
		return "jira"
	case strings.Contains(tool, "linear"):
		return "linear"
	}
	return ""
}

// mapProjectionRow maps a projection row's account (its "id" column, the
// writer's account id); the workspace row has none.
func mapProjectionRow(r Row, p Projection, fn accountFn) (Row, error) {
	src := projectionSource(p.Table)
	if src == "" {
		return r, nil
	}
	out := r
	out.Cols = make(map[string]any, len(r.Cols))
	for c, v := range r.Cols {
		out.Cols[c] = v
	}
	v, err := mapIDValue(r.Cols["id"], src, fn)
	if err != nil {
		return Row{}, err
	}
	out.Cols["id"] = v
	return out, nil
}

// projectionSource is the account source of a projection table; "" for
// the workspace row.
func projectionSource(table string) string {
	return map[string]string{
		"slack_accounts":  "slack",
		"google_accounts": "google",
		"email_accounts":  "imap",
		"jira_accounts":   "jira",
		"linear_accounts": "linear",
	}[table]
}

// ProjectionTable is the table holding source's account rows and their
// watermarks; "workspace" for the workspace row.
func ProjectionTable(source string) (string, bool) {
	if source == "workspace" {
		return "workspace", true
	}
	for t, s := range map[string]string{"slack_accounts": "slack", "google_accounts": "google", "email_accounts": "imap", "jira_accounts": "jira", "linear_accounts": "linear"} {
		if s == source {
			return t, true
		}
	}
	return "", false
}

// rowAccountRefs lists the accounts r references, sorted and distinct.
func rowAccountRefs(r Row) ([]BatchAccount, error) {
	seen := map[BatchAccount]bool{}
	_, err := mapRowAccounts(r, func(source string, id int64) (int64, error) {
		seen[BatchAccount{Source: source, ID: id}] = true
		return id, nil
	}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]BatchAccount, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sortAccounts(out)
	return out, nil
}

func sortAccounts(as []BatchAccount) {
	sort.Slice(as, func(i, j int) bool {
		if as[i].Source != as[j].Source {
			return as[i].Source < as[j].Source
		}
		return as[i].ID < as[j].ID
	})
}

// mergeAccounts is the union of two directories, one entry per (source,
// id), sorted. Gone wins over a keyed entry: the records of one seq can
// disagree when the writer's purge rewrote the stored directory between
// two saves of the seq (the relay keeps the first record as saved, with
// the key; the retry saves the rest with the account gone), and the
// receiver then treats the account as gone in every row of the seq. Two
// keyed entries (not written by any writer: a seq's stored directory is
// only ever rewritten to gone) keep the smaller key, so the merge does
// not depend on the order of the records.
func mergeAccounts(a, b []BatchAccount) []BatchAccount {
	at := map[BatchAccount]int{}
	var out []BatchAccount
	for _, x := range append(slices.Clone(a), b...) {
		k := BatchAccount{Source: x.Source, ID: x.ID}
		i, ok := at[k]
		switch {
		case !ok:
			at[k] = len(out)
			out = append(out, x)
		case out[i].Gone:
		case x.Gone || x.Key < out[i].Key:
			out[i] = x
		}
	}
	sortAccounts(out)
	return out
}

// primaryAccount is a row's own account, in the order the journal triggers
// read it (accountExprs), from a row already in this host's form; ok false
// when it names none (or only one Apply cannot read without a query: a
// Google calendar's, @calendar_account).
func primaryAccount(spec TableSpec, cols map[string]any) (source string, id int64, ok bool) {
	a := spec.Account
	if a == nil {
		return "", 0, false
	}
	var got []BatchAccount
	first := func(fn func(accountFn) error) {
		got = got[:0]
		_ = fn(func(s string, i int64) (int64, error) {
			got = append(got, BatchAccount{Source: s, ID: i})
			return i, nil
		})
	}
	switch {
	case a.Rules["calendar_id"] == "@calendar_account":
		return "", 0, false
	case a.Rules["scope_key"] == "@learned_rule_scope":
		first(func(fn accountFn) error {
			_, err := mapLearnedScope(asText(cols["scope_key"]), fn)
			return err
		})
	case strings.HasPrefix(a.Source, "@") && len(a.ByKind) > 0:
		kind := asText(cols[strings.TrimPrefix(a.Source, "@")])
		c := a.ByKind[kind]
		first(func(fn accountFn) error {
			if slices.Contains(a.NamespacedColumns, c) {
				_, err := mapNamespaced(asText(cols[c]), fn)
				return err
			}
			_, err := mapIDValue(cols[c], purgeSource(kind), fn)
			return err
		})
	case a.IDColumn != "":
		if src := accountSourceOf(a, cols); src != "" {
			first(func(fn accountFn) error { _, err := mapIDValue(cols[a.IDColumn], src, fn); return err })
		}
	case len(a.NamespacedColumns) > 0:
		first(func(fn accountFn) error {
			_, err := mapNamespaced(asText(cols[a.NamespacedColumns[0]]), fn)
			return err
		})
	case a.Rules["channel_id"] == "@inbox_source_key":
		first(func(fn accountFn) error { _, err := mapInboxSourceKey(asText(cols["channel_id"]), fn); return err })
	}
	if len(got) == 0 {
		return "", 0, false
	}
	return got[0].Source, got[0].ID, true
}

// positiveID parses s as an id above 0; 0: s is not one.
func positiveID(s string) int64 {
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// decodes reports whether d decodes one JSON value into v.
func decodes(d *json.Decoder, v any) bool {
	return d.Decode(v) == nil
}
