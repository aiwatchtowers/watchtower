package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/auth"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
	"watchtower/internal/mcpoauth"
	"watchtower/internal/oauthpage"
)

var aohSigninCmd = &cobra.Command{
	Use:   "signin",
	Short: "Sign an account or a connection in on the always-on host",
	Long: `Run on the Mac. The always-on host makes the sign-in's PKCE pair and
keeps the tokens; this Mac opens the browser and hands the code over the
linked workspace. Nothing secret but the code (and the account's OAuth
client, sealed) leaves this Mac, and no token comes back.

  --provider google --account <id>   a Google account of this Mac
  --connection <id>                  a Quick Connection (MCP over http)
  --ics                              an ICS feed; its URL is read from stdin

--json --stream prints the steps as JSON lines (the Desktop app's use).`,
	Args: cobra.NoArgs,
	RunE: runAOHSignin,
}

var (
	aohSigninFlagProvider   string
	aohSigninFlagAccount    int64
	aohSigninFlagConnection int64
	aohSigninFlagICS        bool
	aohSigninFlagLabel      string
	aohSigninFlagJSON       bool
	aohSigninFlagStream     bool
	aohSigninFlagNoOpen     bool
)

func init() {
	aohSigninCmd.Flags().StringVar(&aohSigninFlagProvider, "provider", "", "the account's provider (google)")
	aohSigninCmd.Flags().Int64Var(&aohSigninFlagAccount, "account", 0, "the account id on this Mac")
	aohSigninCmd.Flags().Int64Var(&aohSigninFlagConnection, "connection", 0, "the Quick Connection id on this Mac")
	aohSigninCmd.Flags().BoolVar(&aohSigninFlagICS, "ics", false, "add an ICS feed (its URL on stdin)")
	aohSigninCmd.Flags().StringVar(&aohSigninFlagLabel, "label", "", "the ICS feed's label")
	aohSigninCmd.Flags().BoolVar(&aohSigninFlagJSON, "json", false, "print steps as JSON lines (with --stream)")
	aohSigninCmd.Flags().BoolVar(&aohSigninFlagStream, "stream", false, "stream steps (with --json)")
	aohSigninCmd.Flags().BoolVar(&aohSigninFlagNoOpen, "no-open", false, "print the sign-in URL without opening the browser")
	aohCmd.AddCommand(aohSigninCmd)
}

// aohSigninPlan is one sign-in's Mac part: the client record it starts the
// flow with, the loopback listener the browser returns to, and how the
// authorize URL is built from the AOH's request. ICS has no browser step.
type aohSigninPlan struct {
	start   oauth.ClientRecord
	ln      net.Listener
	path    string
	service string
	authURL func(req oauth.RequestRecord) (string, error)
}

func (p *aohSigninPlan) close() {
	if p.ln != nil {
		_ = p.ln.Close()
	}
}

// aohLoopbackPorts are the providers' registered loopback ports, as their
// own logins use them (Google 18501-18510, MCP 18541-18550).
var aohLoopbackPorts = map[string][2]int{"google": {18501, 18510}, "mcp": {18541, 18550}}

// aohListen listens on the first free port of kind's range.
var aohListen = func(kind string) (net.Listener, error) {
	r := aohLoopbackPorts[kind]
	for port := r[0]; port <= r[1]; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		}
	}
	return nil, fmt.Errorf("no free loopback port in %d-%d", r[0], r[1])
}

// aohOpenBrowser opens the sign-in page (a test seam).
var aohOpenBrowser = auth.OpenBrowser

func runAOHSignin(cmd *cobra.Command, _ []string) error {
	if aohSigninFlagJSON != aohSigninFlagStream {
		return usageError("aoh signin takes --json and --stream together")
	}
	picked := 0
	for _, on := range []bool{aohSigninFlagProvider != "", aohSigninFlagConnection != 0, aohSigninFlagICS} {
		if on {
			picked++
		}
	}
	if picked != 1 {
		return usageError("aoh signin takes one of --provider, --connection or --ics")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	plan, err := aohSigninPlanFor(cmd, cfg, database)
	if err != nil {
		return err
	}
	defer plan.close()
	c, err := aohDialHub(false)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	return aohSigninStream(cmd.OutOrStdout(), c, plan, aohSigninFlagJSON)
}

func aohSigninPlanFor(cmd *cobra.Command, cfg *config.Config, database *db.DB) (*aohSigninPlan, error) {
	switch {
	case aohSigninFlagICS:
		feed, err := readAOHFeedURL(cmd)
		if err != nil {
			return nil, fmt.Errorf("reading feed URL: %w", err)
		}
		if feed == "" {
			return nil, errors.New("feed URL must not be empty")
		}
		return &aohSigninPlan{start: oauth.ClientRecord{Kind: oauth.KindICS, ICS: &oauth.ICSFeed{URL: feed, Name: aohSigninFlagLabel}}}, nil
	case aohSigninFlagConnection != 0:
		return aohSigninMCPPlan(database, aohSigninFlagConnection)
	case aohSigninFlagProvider == "google":
		if aohSigninFlagAccount == 0 {
			return nil, usageError("aoh signin --provider google takes --account <id>")
		}
		return aohSigninGooglePlan(cfg, database, aohSigninFlagAccount)
	}
	return nil, usageError("aoh signin: provider %q is not signed in on the always-on host yet", aohSigninFlagProvider)
}

func aohSigninGooglePlan(cfg *config.Config, database *db.DB, id int64) (*aohSigninPlan, error) {
	acct, err := database.GetGoogleAccount(id)
	if err != nil {
		return nil, fmt.Errorf("google account %d: %w", id, err)
	}
	gcfg, err := googleLoginOAuthConfig(cfg.WorkspaceDir(), acct)
	if err != nil {
		return nil, err
	}
	if !acct.CalendarEnabled && !acct.GmailEnabled {
		return nil, fmt.Errorf("google account %d syncs neither Calendar nor Gmail", id)
	}
	scopes, err := googleScopesFor(gcfg.ClientID, acct.CalendarEnabled, acct.GmailEnabled)
	if err != nil {
		return nil, err
	}
	// The AOH must sign in the same address: it refuses another.
	expect, err := accounts.AccountKey(database.DB, "google", id)
	if err != nil && !errors.Is(err, accounts.ErrNoIdentity) {
		return nil, err
	}
	ln, err := aohListen("google")
	if err != nil {
		return nil, err
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%s%s", auth.PortFromAddr(ln.Addr().String()), calendar.CallbackPath)
	return &aohSigninPlan{
		start: oauth.ClientRecord{Kind: oauth.KindProvider, Provider: "google", ExpectKey: expect, Redirect: redirect,
			Client: oauth.Client{ID: gcfg.ClientID, Secret: gcfg.ClientSecret}},
		ln: ln, path: calendar.CallbackPath, service: "Google",
		authURL: func(req oauth.RequestRecord) (string, error) {
			if err := aohCheckRequestPKCE(req); err != nil {
				return "", err
			}
			return calendar.AuthURL(gcfg, redirect, req.State, scopes, req.CodeChallenge), nil
		},
	}, nil
}

func aohSigninMCPPlan(database *db.DB, id int64) (*aohSigninPlan, error) {
	conn, err := database.GetExternalConnection(id)
	if err != nil {
		return nil, fmt.Errorf("getting connection: %w", err)
	}
	if conn.URL == "" {
		return nil, fmt.Errorf("connection %d is %q, with no URL; OAuth sign-in applies to http servers only", id, conn.Kind)
	}
	// The Mac's managed policy first (the AOH, a Linux host, has no
	// profile of its own to check): a refused connection opens no browser
	// and sends no start record. The AOH checks again with its own.
	if err := connectionPolicyError(conn.Name, conn.Kind, conn.URL, ""); err != nil {
		return nil, err
	}
	ln, err := aohListen("mcp")
	if err != nil {
		return nil, err
	}
	const path = "/callback"
	redirect := fmt.Sprintf("http://127.0.0.1:%s%s", auth.PortFromAddr(ln.Addr().String()), path)
	return &aohSigninPlan{
		start: oauth.ClientRecord{Kind: oauth.KindMCP, Redirect: redirect,
			MCP: &oauth.MCPServer{URL: conn.URL, Name: conn.Name, AllowedTools: conn.AllowTools}},
		ln: ln, path: path, service: conn.Name,
		authURL: func(req oauth.RequestRecord) (string, error) { return aohMCPAuthURL(req, redirect) },
	}, nil
}

// aohMCPAuthURL builds the authorize URL from the AOH's registration.
func aohMCPAuthURL(req oauth.RequestRecord, redirect string) (string, error) {
	if req.Authorize == nil || req.Authorize.Endpoint == "" {
		return "", errors.New("the always-on host sent no authorization endpoint")
	}
	if err := aohCheckRequestPKCE(req); err != nil {
		return "", err
	}
	az := req.Authorize
	// https, or http on loopback (mcpoauth.Discover's own rule on the AOH).
	if mcpoauth.RequireSecureURL(az.Endpoint) != nil {
		return "", errors.New("the always-on host sent a bad authorization endpoint")
	}
	md := mcpoauth.Metadata{AuthorizationEndpoint: az.Endpoint}
	return mcpoauth.AuthorizeURL(&md, az.ClientID, redirect, req.State, auth.PKCEPair{Challenge: req.CodeChallenge}, az.Scope, az.Resource)
}

// aohCheckRequestPKCE refuses a request with no state or no S256
// challenge (43 base64url characters): the browser never opens an
// authorize URL without PKCE.
func aohCheckRequestPKCE(req oauth.RequestRecord) error {
	if req.State == "" {
		return errors.New("the always-on host sent no state")
	}
	c := req.CodeChallenge
	if len(c) != 43 || strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
		return errors.New("the always-on host sent no PKCE challenge")
	}
	return nil
}

// aohSigninEvent is one JSON line of --json --stream.
type aohSigninEvent struct {
	Event   string `json:"event"`
	URL     string `json:"url,omitempty"`
	OK      bool   `json:"ok,omitempty"`
	Account string `json:"account,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// aohSigninStream runs the sign-in over the hub: starts it, serves the
// loopback callback once the AOH's request arrives, hands the code over
// and reports the end. A browser that never returns is the AOH's expiry
// (10 min of relay time), reported as "expired".
func aohSigninStream(out io.Writer, c *hub.ControlClient, plan *aohSigninPlan, asJSON bool) error {
	emit := func(e aohSigninEvent) error {
		if asJSON {
			return json.NewEncoder(out).Encode(e)
		}
		return nil
	}
	if err := c.Send(hub.ControlRequest{Op: hub.OpAOHSignin, OAuthStart: &plan.start}); err != nil {
		return errors.New("the hub is not running")
	}
	done := make(chan struct{})
	defer close(done)
	events := make(chan aohLine)
	go func() {
		for {
			a, err := c.Next()
			select {
			case events <- aohLine{a, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var (
		callback <-chan auth.CallbackResult
		server   *http.Server
		state    string
	)
	defer func() {
		if server != nil {
			oauthpage.CloseCallbackServer(server)
		}
	}()
	first := true
	for {
		select {
		case res := <-callback:
			callback = nil
			code := oauth.CodeRecord{Code: res.Code, State: state, Error: res.Err}
			if err := c.Send(hub.ControlRequest{Op: hub.OpAOHSigninCode, OAuthCode: &code}); err != nil {
				return errors.New("the hub stopped during the sign-in")
			}
		case n := <-events:
			if n.err != nil {
				return errors.New("the hub stopped during the sign-in")
			}
			a := n.a
			if a.Event == "" {
				if !a.OK {
					if first {
						return aohSigninStartError(a.Error)
					}
					return fmt.Errorf("the hub refused the code (%s)", a.Error)
				}
				first = false
				continue
			}
			switch a.Event {
			case hub.EventAOHSigninStep:
				if a.OAuthRequest == nil {
					if err := emit(aohSigninEvent{Event: a.Reason}); err != nil {
						return err
					}
					continue
				}
				if plan.authURL == nil || callback != nil {
					continue
				}
				req := *a.OAuthRequest
				u, err := plan.authURL(req)
				if err != nil {
					return err
				}
				state = req.State
				h, ch := auth.NewCallbackHandler(state, oauthpage.Success(plan.service, false),
					func(reason string) string { return oauthpage.Error(reason, false) })
				mux := http.NewServeMux()
				mux.HandleFunc(plan.path, h)
				server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
				go func() { _ = server.Serve(plan.ln) }()
				callback = ch
				if err := emit(aohSigninEvent{Event: "authorize", URL: u}); err != nil {
					return err
				}
				if !asJSON {
					_, _ = fmt.Fprintf(out, "Open this URL to sign the always-on host in:\n%s\n", u)
				}
				if !aohSigninFlagNoOpen {
					aohOpenBrowser(u)
				}
			case hub.EventAOHSigninDone:
				reason := a.Error
				if err := emit(aohSigninEvent{Event: "done", OK: a.OK, Account: a.Name, Reason: reason}); err != nil {
					return err
				}
				if a.OK {
					if !asJSON {
						_, _ = fmt.Fprintf(out, "Signed in on the always-on host: %s.\n", a.Name)
					}
					return nil
				}
				if asJSON {
					return &exitCodeError{code: 1, err: errQuietExit}
				}
				return errors.New(aohSigninReasonText(reason))
			}
		}
	}
}

func aohSigninStartError(class string) error {
	if class == hub.AOHErrNotLinked {
		return errors.New("this Mac has no always-on host linked (watchtower aoh accept)")
	}
	return fmt.Errorf("the hub refused the sign-in (%s)", class)
}

// aohSigninReasonText is a failed sign-in's reason for the owner.
func aohSigninReasonText(reason string) string {
	switch reason {
	case oauth.ReasonExpired:
		return "the sign-in expired (10 minutes); run it again"
	case oauth.ReasonDenied:
		return "the sign-in was cancelled in the browser"
	case oauth.ReasonCodeRejected:
		return "the provider refused the code; run the sign-in again"
	case oauth.ReasonIdentityMismatch:
		return "the browser signed in another account than this one; sign in with the same account"
	case oauth.ReasonDPoPUnsupported:
		return "Google did not bind the token to the always-on host's key (dpop_unsupported); the account is not stored there"
	case oauth.ReasonRegistrationUnsup:
		return "the server does not let the always-on host register its own client (registration_unsupported)"
	case oauth.ReasonAccountGone:
		return "the account is being removed on the always-on host; try again after it is gone"
	}
	return fmt.Sprintf("the sign-in on the always-on host failed (%s)", reason)
}

// readAOHFeedURL reads the ICS feed URL like a secret (a hidden prompt in a
// terminal, else the whole of stdin): the URL carries the feed's token.
func readAOHFeedURL(cmd *cobra.Command) (string, error) {
	return readSecret(cmd, "Feed URL: ")
}
