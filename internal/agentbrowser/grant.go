package agentbrowser

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// The grant: an ordinary owner ask (kind question, origin agent) with its
// browser_grants row, filed in one transaction; a later call reads the
// owner's answer. Only the owner's answer is a grant (BROWSER-04): one the
// Watchman chat stored or the twin claims is refused. See §5 of
// docs/superpowers/specs/2026-12-18-webkit-agent-browser-design.md.

// The grant ask's one question and its options. asks allows at most four
// options a question, so Refuse is dismissing the ask; a domain list in
// Other replaces the requested one.
const (
	grantQuestionID = "access"
	optSaved        = "Allow, saved logins"
	optChrome       = "Allow, cookies from Chrome"
	optFirefox      = "Allow, cookies from Firefox"
	optNone         = "Allow, no cookies"
)

// cookieSource is where a grant's starting cookies come from.
type cookieSource int

const (
	cookiesNone    cookieSource = iota // a clean browser
	cookiesSaved                       // the saved logins (browser_logins)
	cookiesChrome                      // saved logins plus Chrome's cookies
	cookiesFirefox                     // saved logins plus Firefox's cookies
)

func (c cookieSource) String() string {
	switch c {
	case cookiesSaved:
		return "saved logins"
	case cookiesChrome:
		return "saved logins and Chrome's cookies"
	case cookiesFirefox:
		return "saved logins and Firefox's cookies"
	case cookiesNone:
	}
	return "no cookies"
}

// grantColumns are browser_grants.cookie_source per cookieSource.
var grantColumns = map[cookieSource]string{
	cookiesNone: "none", cookiesSaved: "logins", cookiesChrome: "chrome", cookiesFirefox: "firefox",
}

// column is c as browser_grants.cookie_source.
func (c cookieSource) column() string { return grantColumns[c] }

// cookieSourceOf reads a browser_grants.cookie_source; one it does not know
// starts with no cookies.
func cookieSourceOf(column string) cookieSource {
	for c, name := range grantColumns {
		if name == column {
			return c
		}
	}
	return cookiesNone
}

// decision is what the owner's answer grants.
type decision struct {
	refused bool
	domains []string // grant keys (grantDomain)
	cookies cookieSource
}

// parseGrantAnswer reads the owner's answer to a grant ask over the
// requested domains. Dismissed is a refusal. An option label picks the
// cookies; a domain list in Other (one per line, commas and spaces too)
// replaces the requested domains, and Other alone allows with no cookies.
// An answer that does not read as a grant — no option, two, an unknown
// label, an Other line that is not a domain — is a refusal too: the
// browser starts only on a plain yes.
func parseGrantAnswer(raw string, requested []string) (decision, error) {
	a, err := asks.ParseAnswer([]byte(raw))
	if err != nil {
		return decision{refused: true}, fmt.Errorf("the answer does not parse: %w", err)
	}
	if a.Dismissed {
		return decision{refused: true}, nil
	}
	var qa *asks.QuestionAnswer
	for i := range a.Answers {
		if a.Answers[i].ID == grantQuestionID {
			qa = &a.Answers[i]
		}
	}
	if qa == nil {
		return decision{refused: true}, errors.New("the answer names no option")
	}
	d := decision{domains: requested}
	switch {
	case len(qa.Labels) > 1:
		return decision{refused: true}, errors.New("the answer names more than one option")
	case len(qa.Labels) == 1:
		switch qa.Labels[0] {
		case optSaved:
			d.cookies = cookiesSaved
		case optChrome:
			d.cookies = cookiesChrome
		case optFirefox:
			d.cookies = cookiesFirefox
		case optNone:
			d.cookies = cookiesNone
		default:
			return decision{refused: true}, errors.New("the answer names an unknown option")
		}
	case strings.TrimSpace(qa.Other) == "":
		return decision{refused: true}, errors.New("the answer names no option")
	}
	if other := strings.TrimSpace(qa.Other); other != "" {
		list := strings.FieldsFunc(other, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) })
		domains, err := grantDomains(list)
		if err != nil {
			return decision{refused: true}, fmt.Errorf("the answer's domain list: %w", err)
		}
		d.domains = domains
	}
	if len(d.domains) == 0 {
		return decision{refused: true}, errors.New("the answer grants no domain")
	}
	return d, nil
}

// grantAsk is the ask browser_request files for domains.
func grantAsk(domains []string, reason string) asks.Input {
	return asks.Input{
		Kind:  asks.KindQuestion,
		Title: "Let the agent use a browser on " + strings.Join(domains, ", "),
		Summary: "Reason: " + reason + "\n\nDomains (and their subdomains): " + strings.Join(domains, ", ") +
			"\n\nPick how the browser signs in. To change the domains, write them in Other, one per line. " +
			"Dismiss this ask to refuse. The grant ends with the session, when you stop the browser, or when Watchtower closes.",
		Questions: []asks.Question{{
			ID:       grantQuestionID,
			Question: "Open a browser for the agent on these domains?",
			Options: []asks.Option{
				{Label: optSaved, Description: "Logins saved by earlier sessions or sign-ins"},
				{Label: optChrome, Description: "Saved logins plus these domains' cookies from your Chrome (asks the Keychain)"},
				{Label: optFirefox, Description: "Saved logins plus these domains' cookies from your Firefox"},
				{Label: optNone, Description: "A clean browser, signed in nowhere"},
			},
		}},
	}
}

// insertAsk inserts an agent ask bound to terminal session sessionID of
// workbench workbenchID and its owner-only row (extra: a browser_grants or a
// browser_sign_ins row) in one transaction: the ask is never visible without
// it, since the Watchman refusals key off that row. The transaction holds the
// two inserts only.
func insertAsk(d *db.DB, workbenchID, sessionID int64, in asks.Input, extra func(tx *sql.Tx, askID int64) error) (int64, error) {
	payload, err := asks.Validate(in, asks.OriginAgent)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	ask := db.OwnerAsk{
		WorkbenchID: workbenchID,
		SessionID:   sql.NullInt64{Int64: sessionID, Valid: true},
		Kind:        in.Kind, Title: in.Title, Summary: in.Summary, Payload: string(raw),
		Level:  asks.Level(in.Kind, payload, asks.OriginAgent),
		Origin: asks.OriginAgent,
	}
	var id int64
	err = d.WithTx(func(tx *sql.Tx) error {
		var err error
		if id, _, err = d.InsertOwnerAsk(tx, ask); err != nil {
			return err
		}
		return extra(tx, id)
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// answerState is what a grant ask's answer amounts to.
type answerState int

const (
	answerGrants  answerState = iota // the owner allowed it
	answerWaits                      // still open
	answerUnknown                    // it could not be read now: try again
	answerDead                       // gone, withdrawn, refused, or not the owner's: never a grant
)

// readGrant reads the answer of g's ask: the owner's decision, or what to
// tell the agent. again is the call that asks the owner anew. It only
// reads: the caller ends the grant of a dead answer. The decision of a dead
// answer is refused when the owner plainly said no.
func readGrant(ctx context.Context, d *db.DB, logf func(string, ...any), g db.BrowserGrant, again string) (decision, string, answerState) {
	if g.AskID == 0 {
		return readGrantCard(d, logf, g, again)
	}
	ask, err := d.GetOwnerAskByID(g.AskID)
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		return decision{}, fmt.Sprintf("ask #%d is gone; call %s again to ask the owner anew", g.AskID, again), answerDead
	case err != nil:
		logf("reading grant ask #%d: %v", g.AskID, err)
		return decision{}, fmt.Sprintf("the answer to ask #%d could not be read; try again", g.AskID), answerUnknown
	}
	switch ask.Status {
	case "open":
		return decision{}, fmt.Sprintf("still waits for the owner, ask #%d; end your turn, the answer arrives as a message", g.AskID), answerWaits
	case "answered", "delivered":
	default:
		return decision{}, fmt.Sprintf("ask #%d was withdrawn; call %s again to ask the owner anew", g.AskID, again), answerDead
	}
	// BROWSER-04, third layer: only the owner's answer grants. A failed
	// read refuses too, with the row kept for a retry.
	byWatchman, err := d.AskAnsweredByWatchman(ctx, g.AskID)
	if err != nil {
		logf("checking who answered grant ask #%d: %v", g.AskID, err)
		return decision{}, fmt.Sprintf("who answered ask #%d could not be checked; try again", g.AskID), answerUnknown
	}
	if byWatchman {
		logf("grant ask #%d was answered by Watchman: refused", g.AskID)
		return decision{}, fmt.Sprintf("ask #%d was answered by Watchman, not the owner; a browser grant is the owner's alone. "+
			"Call %s again to ask the owner", g.AskID, again), answerDead
	}
	dec, perr := parseGrantAnswer(ask.Answer, g.Domains)
	if dec.refused {
		if perr != nil {
			logf("grant ask #%d: the answer is not a grant (%d bytes)", g.AskID, len(ask.Answer))
			return decision{}, fmt.Sprintf("the owner's answer to ask #%d is not a grant (%v); nothing runs", g.AskID, perr), answerDead
		}
		return decision{refused: true}, fmt.Sprintf("the owner refused ask #%d; nothing runs", g.AskID), answerDead
	}
	return dec, "", answerGrants
}

// dbWriteTimeout bounds a write on a path that has no caller's context
// (closing); busy_timeout bounds the wait for the lock anyway.
const dbWriteTimeout = 30 * time.Second
