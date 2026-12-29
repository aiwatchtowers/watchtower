package agentbrowser

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"watchtower/internal/browserwire"
	"watchtower/internal/db"
)

// The browser of a connect run ("connect:N"): the owner's Start is the whole
// answer, so nothing here files an ask or a card, and no switch is read. The
// run's number is not a secret; the token in the hello is (Deps.ConnectToken).

// maxConnectRun is the largest run number every reader of a key holds
// exactly (the Desktop's JSON numbers are doubles).
const maxConnectRun = 1<<53 - 1

// ConnectKey is the instance key of connect run n.
func ConnectKey(n int64) string { return connectKeyPrefix + strconv.FormatInt(n, 10) }

// parseConnectRun reads the number of a connect key, written only the way
// ConnectKey writes it.
func parseConnectRun(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n > 0 && n <= maxConnectRun && strconv.FormatInt(n, 10) == raw
}

// LoginWaiting is the state of a connect login the owner has not decided
// within Deps.LoginWait; the next login takes the same sign-in up again.
const LoginWaiting = "waiting"

const (
	msgOwnSites       = "the owner allowed only this connection's sites"
	msgConnectWaiting = "the owner is signing in in the browser; call browser_login again" //nolint:dupword // "sign in" + "in the browser"
	msgTooLarge       = "too large, read less"
	msgCrashed        = "the page crashed and the browser was closed"
	msgRefused        = "the browser refused the call"
	msgLoginBusy      = "another browser_login still waits for the owner; call browser_login again after it returns"
)

// chromePresent reports whether this Mac has a Chrome profile folder. One
// that is there and cannot be read counts: the import then says why.
func chromePresent() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(ChromeDir(home))
	return !errors.Is(err, fs.ErrNotExist)
}

// GrantConnect gives the browser of connect run its one grant, for domains,
// and installs it: with the cookies of the owner's Chrome when there is a
// profile, else with the saved logins only. A run whose browser already has
// its grant keeps that row and its cookie source and installs it again, which
// the Desktop takes as done; asked for other sites than the row's, it fails.
//
// It is the only writer that adds a connect row. The Desktop alone ends one,
// and the end wins: a row ended before the install is not installed, and
// GrantConnect fails.
func GrantConnect(ctx context.Context, deps Deps, run int64, domains []string) (InstallOutcome, error) {
	c := &call{deps: deps.withDefaults(), key: ConnectKey(run)}
	var err error
	if _, _, c.connectRun, err = parseKey(c.key); err != nil {
		return InstallOutcome{}, err
	}
	if len(domains) == 0 {
		return InstallOutcome{}, badArgs("a connection's browser needs at least one site")
	}
	if domains, err = grantDomains(domains); err != nil {
		return InstallOutcome{}, badArgs("%v", err)
	}
	instance, err := c.connect(ctx)
	if c.client != nil {
		defer func() { _ = c.client.Close() }()
	}
	if err != nil {
		return InstallOutcome{}, err
	}
	cookies := cookiesSaved
	if c.deps.hasChrome() {
		cookies = cookiesChrome
	}
	g, err := c.connectGrant(ctx, instance, domains, cookies.column())
	if err != nil {
		return InstallOutcome{}, fmt.Errorf("storing the grant of %s: %w", c.key, err)
	}
	return c.install(ctx, g.ID, decision{domains: g.GrantedDomains, cookies: cookieSourceOf(g.CookieSource)})
}

// connectGrant is the open grant of instance, which it adds when there is
// none: found and added in one transaction, so two calls make one row. An
// open grant of other sites than domains (from grantDomains) is an error.
func (c *call) connectGrant(ctx context.Context, instance string, domains []string, cookieSource string) (g db.BrowserGrant, err error) {
	d := c.deps.DB
	err = d.WithTx(func(tx *sql.Tx) error {
		var ok bool
		if g, ok, err = d.OpenBrowserGrantOfInstance(ctx, tx, instance); err != nil {
			return err
		}
		if ok && g.InstanceKey != c.key {
			return failed("the browser has a grant of another caller")
		}
		if ok && !sameDomains(g.GrantedDomains, domains) {
			return failed("the browser already has its grant, for other sites")
		}
		if ok {
			return nil
		}
		if _, err = d.InsertConnectBrowserGrant(ctx, tx, c.key, instance, domains, cookieSource, c.deps.Now()); err != nil {
			return err
		}
		g, _, err = d.OpenBrowserGrantOfInstance(ctx, tx, instance) // as stored
		return err
	})
	return g, err
}

// sameDomains compares two lists without repeats, in any order.
func sameDomains(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// flag is the name of a verb's argument as the caller knows it: a flag of
// the CLI, or for a connect run an argument of its tool.
func (c *call) flag(name string) string {
	if c.connectRun > 0 {
		return strings.ReplaceAll(name, "-", "_")
	}
	return "--" + name
}

// connectRefusal is a Desktop's refusal without the clause that sends the
// caller to browser_request, a tool a connect run does not have. What stands
// before that clause stays: the host, or what an act had done.
func (c *call) connectRefusal(err error) error {
	var we *browserwire.Error
	if c.connectRun == 0 || !errors.As(err, &we) {
		return err
	}
	at := strings.Index(we.Message, "browser_request")
	if at < 0 {
		return err
	}
	said := ""
	if cut := strings.LastIndex(we.Message[:at], "; "); cut >= 0 {
		said = we.Message[:cut]
	}
	switch {
	case we.Code == browserwire.CodeOutsideGrant && said != "":
		said += "; " + msgOwnSites
	case said != "":
	case we.Code == browserwire.CodeOutsideGrant, we.Code == browserwire.CodeNoGrant:
		said = msgOwnSites
	case we.Code == browserwire.CodeCrashed:
		said = msgCrashed
	default:
		said = msgRefused
	}
	return we.WithMessage(said)
}

// signinPoll is the time between two looks at a sign-in that waits.
const signinPoll = time.Second

// signinWaits holds the connect runs with a login under way. The Desktop has
// one sign-in per browser, so two logins that watch it would take each
// other's outcome. It covers this process only, and relies on one MCP process
// serving a run.
var signinWaits sync.Map

// connectLogin is login for a connect run. There is no question to answer:
// the ref is the run's key, and the browser's own Done and Cancel decide.
// The call waits for them up to Deps.LoginWait, then answers LoginWaiting,
// also when that time ends a command the Desktop has not answered: the next
// login takes the sign-in up as it finds it.
func (c *call) connectLogin(ctx context.Context, g db.BrowserGrant) (Result, error) {
	if _, waits := signinWaits.LoadOrStore(c.connectRun, true); waits {
		return Result{}, failed(msgLoginBusy)
	}
	defer signinWaits.Delete(c.connectRun)
	budget := ctx
	if c.deps.LoginWait > 0 {
		var cancel context.CancelFunc
		budget, cancel = c.deps.loginBudget(ctx, c.deps.LoginWait)
		defer cancel()
	}
	res, err := c.awaitSignin(budget, g)
	if err != nil && ctx.Err() == nil && budget.Err() != nil {
		return stillWaiting(), nil
	}
	return res, err
}

// awaitSignin opens the run's sign-in to the host, or takes up the open one,
// and follows it to its end.
func (c *call) awaitSignin(ctx context.Context, g db.BrowserGrant) (Result, error) {
	host := c.args.Host
	until := c.deps.Now().Add(c.deps.LoginWait)
	seen := false // this call has seen the host's sign-in open
	cleared := false
	for {
		var s signin
		if err := c.send(ctx, browserwire.CmdLoginState, nil, &s); err != nil {
			return Result{}, err
		}
		if s.State == panelNone {
			if seen { // closed under the wait: not opened over the owner's head
				return loginCancelled(), nil
			}
			var err error
			if s, err = c.openConnectSignin(ctx, host); err != nil {
				return Result{}, err
			}
		}
		if s.Ref != c.key { // an ask or a card is never this caller's to settle
			return Result{}, signinInTheWay(s.Host)
		}
		outcome, err := c.signinOutcome(ctx, s)
		if err != nil {
			return Result{}, err
		}
		switch {
		case outcome == panelOpen && s.Host != host:
			return Result{}, signinInTheWay(s.Host)
		case outcome == panelDone && s.Host != host:
			return Result{}, failed("the owner signed in to %s: call browser_login for %s first, it saves that login", s.Host, s.Host)
		case outcome == panelDone:
			return c.saveSignin(ctx, g, s)
		case outcome == panelCancelled:
			c.forgetSignin(ctx, s)
			if s.Host == host {
				return loginCancelled(), nil
			}
			if cleared {
				return Result{}, failed("another sign-in is in the way; try again")
			}
			cleared = true
			continue
		}
		seen = true
		left := until.Sub(c.deps.Now())
		if left <= 0 {
			return stillWaiting(), nil
		}
		if err := c.deps.LoginClock(ctx, min(left, signinPoll)); err != nil {
			return Result{}, err
		}
	}
}

// openConnectSignin opens the run's sign-in to host in the browser and
// returns the one that is open there: one that was opened first stays.
func (c *call) openConnectSignin(ctx context.Context, host string) (signin, error) {
	var now signin
	err := c.send(ctx, browserwire.CmdLoginOpen, struct {
		Host string `json:"host"`
		Ref  string `json:"ref"`
	}{host, c.key}, &now)
	now.State = panelOpen
	return now, err
}

func stillWaiting() Result { return Result{State: LoginWaiting, Text: msgConnectWaiting} }

func signinInTheWay(host string) error {
	return failed("a sign-in to %s still waits for the owner; one at a time", host)
}

func loginCancelled() Result {
	return Result{Text: "sign-in cancelled, nothing saved", State: LoginCancelled}
}
