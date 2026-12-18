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

// The grant: browser_open files an ordinary owner ask (kind question,
// origin agent) with its browser_grants row in one transaction, and reads
// the owner's answer on the next call. Only the owner's answer is a grant
// (BROWSER-04): one the Watchman chat stored or the twin claims is
// refused. See "Session grant" in
// docs/superpowers/specs/2026-12-12-agent-browser-design.md.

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

// grantAsk is the ask browser_open files for domains.
func grantAsk(domains []string, reason string) asks.Input {
	return asks.Input{
		Kind:  asks.KindQuestion,
		Title: "Let the agent use a browser on " + strings.Join(domains, ", "),
		Summary: "Reason: " + reason + "\n\nDomains (and their subdomains): " + strings.Join(domains, ", ") +
			"\n\nPick how the browser signs in. To change the domains, write them in Other, one per line. " +
			"Dismiss this ask to refuse. The grant ends when the agent closes the browser.",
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

// fileAsk inserts an agent ask bound to the server's terminal session and
// its owner-only row in the same transaction: a browser_grants row for a
// grant (grantDomains), a browser_sign_ins row for a sign-in window's ask
// (grantDomains nil). The ask is never visible without it (the Watchman
// refusals key off that row). The transaction holds the two inserts only.
func (s *Server) fileAsk(in asks.Input, grantDomains []string) (int64, error) {
	payload, err := asks.Validate(in, asks.OriginAgent)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	ask := db.OwnerAsk{
		WorkbenchID: s.cfg.WorkbenchID,
		SessionID:   sql.NullInt64{Int64: s.cfg.SessionID, Valid: true},
		Kind:        in.Kind, Title: in.Title, Summary: in.Summary, Payload: string(raw),
		Level:  asks.Level(in.Kind, payload, asks.OriginAgent),
		Origin: asks.OriginAgent,
	}
	var id int64
	err = s.cfg.DB.WithTx(func(tx *sql.Tx) error {
		var err error
		if id, _, err = s.cfg.DB.InsertOwnerAsk(tx, ask); err != nil {
			return err
		}
		if grantDomains == nil {
			return s.cfg.DB.InsertBrowserSigninTx(tx, id, s.now())
		}
		_, err = s.cfg.DB.InsertBrowserGrantTx(tx, db.BrowserGrant{AskID: id, InstanceKey: s.instanceKey(),
			InstanceID: s.instance, Domains: grantDomains, CreatedAt: db.BrowserStamp(s.now())})
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// instanceKey is this server's browser_grants.instance_key: its terminal
// session's.
func (s *Server) instanceKey() string { return fmt.Sprintf("session:%d", s.cfg.SessionID) }

// endGrant marks the grant of askID ended. A failed write is remembered,
// so this server never honours the grant again, and logged by id.
func (s *Server) endGrant(askID int64) {
	s.mu.Lock()
	s.ended[askID] = true
	s.mu.Unlock()
	// A fresh context: Close ends grants after its caller's may be gone.
	ctx, cancel := context.WithTimeout(context.Background(), dbWriteTimeout)
	defer cancel()
	if err := s.cfg.DB.EndBrowserGrantOfAsk(ctx, askID, s.now()); err != nil {
		s.logf("ending the grant of ask #%d: %v", askID, err)
	}
}

// dbWriteTimeout bounds a write on a path that has no caller's context
// (closing); busy_timeout bounds the wait for the lock anyway.
const dbWriteTimeout = 30 * time.Second

// pendingGrant is this server's newest grant not ended, skipping one
// whose end did not reach the database.
func (s *Server) pendingGrant(ctx context.Context) (db.BrowserGrant, bool, error) {
	g, ok, err := s.cfg.DB.PendingBrowserGrant(ctx, s.instanceKey(), s.instance)
	if err != nil || !ok {
		return g, false, err
	}
	s.mu.Lock()
	ended := s.ended[g.AskID]
	s.mu.Unlock()
	if ended {
		// Once more, with its ask if still open: an earlier end failed.
		// It is never honoured either way.
		s.endPendingGrant(g.AskID)
		return g, false, nil
	}
	return g, true, nil
}

// readGrant reads the answer of g's ask. A result is the refusal or the
// wait to show the agent (the grant ended where it can never be honoured);
// otherwise the decision is the owner's.
func (s *Server) readGrant(ctx context.Context, g db.BrowserGrant) (decision, string, bool) {
	ask, err := s.cfg.DB.GetOwnerAskByID(g.AskID)
	switch {
	case errors.Is(err, db.ErrAskNotFound):
		s.endGrant(g.AskID)
		return decision{}, fmt.Sprintf("ask #%d is gone; call browser_open again to ask the owner anew", g.AskID), false
	case err != nil:
		s.logf("reading grant ask #%d: %v", g.AskID, err)
		return decision{}, fmt.Sprintf("the answer to ask #%d could not be read; try again", g.AskID), false
	}
	switch ask.Status {
	case "open":
		return decision{}, fmt.Sprintf("still waits for the owner, ask #%d; end your turn, the answer arrives as a message", g.AskID), false
	case "answered", "delivered":
	default:
		s.endGrant(g.AskID)
		return decision{}, fmt.Sprintf("ask #%d was withdrawn; call browser_open again to ask the owner anew", g.AskID), false
	}
	// BROWSER-04, third layer: only the owner's answer grants. A failed
	// read refuses too, with the row kept for a retry.
	byWatchman, err := s.cfg.DB.AskAnsweredByWatchman(ctx, g.AskID)
	if err != nil {
		s.logf("checking who answered grant ask #%d: %v", g.AskID, err)
		return decision{}, fmt.Sprintf("who answered ask #%d could not be checked; try again", g.AskID), false
	}
	if byWatchman {
		s.endGrant(g.AskID)
		s.logf("grant ask #%d was answered by Watchman: refused", g.AskID)
		return decision{}, fmt.Sprintf("ask #%d was answered by Watchman, not the owner; a browser grant is the owner's alone. "+
			"Call browser_open again to ask the owner", g.AskID), false
	}
	d, perr := parseGrantAnswer(ask.Answer, g.Domains)
	if d.refused {
		s.endGrant(g.AskID)
		if perr != nil {
			s.logf("grant ask #%d: the answer is not a grant (%d bytes)", g.AskID, len(ask.Answer))
			return decision{}, fmt.Sprintf("the owner's answer to ask #%d is not a grant (%v); nothing runs", g.AskID, perr), false
		}
		return decision{}, fmt.Sprintf("the owner refused ask #%d; nothing runs", g.AskID), false
	}
	return d, "", true
}
