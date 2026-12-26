package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"watchtower/internal/auth"
	"watchtower/internal/logredact"
	"watchtower/internal/secretstore"
)

const (
	defaultRedirectPort = 18511 // separate range from Calendar (18501-18510)
	callbackPath        = "/callback"
	loginTimeout        = 5 * time.Minute
)

// ErrScopeRefused is Login's error when Atlassian redirects back with
// error=invalid_scope: the OAuth app does not offer a requested scope (an
// app without the Confluence API, asked for the Confluence scopes).
var ErrScopeRefused = errors.New("atlassian refused the requested scopes")

// Atlassian OAuth endpoints — vars so tests can point at httptest.Server.
var (
	jiraAuthEndpoint        = "https://auth.atlassian.com/authorize"
	jiraTokenEndpoint       = "https://auth.atlassian.com/oauth/token"
	jiraAccessibleResources = "https://api.atlassian.com/oauth/token/accessible-resources"
	myselfAPIRoot           = "https://api.atlassian.com"
)

// DefaultJiraClientID and DefaultJiraClientSecret are injected at build time via -ldflags:
//
//	-X watchtower/internal/jira.DefaultJiraClientID=...
//	-X watchtower/internal/jira.DefaultJiraClientSecret=...
//
// A public release bakes neither (#1887 D4, scripts/build-app.sh refuses
// one that would): our shared Atlassian app is retired at once (D15 amended,
// ask #1600) — its accounts need a Re-login through a company's own app (or
// an API token). WATCHTOWER_JIRA_CLIENT_ID/SECRET stay for development.
var (
	DefaultJiraClientID     string
	DefaultJiraClientSecret string
)

// JiraOAuthConfig holds credentials for the Jira Cloud OAuth 2.0 (3LO) flow.
type JiraOAuthConfig struct {
	ClientID     string
	ClientSecret string
}

// OAuthToken represents an OAuth2 token (stored as JSON).
type OAuthToken struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	Expiry       string `json:"expiry,omitempty"` // ISO8601 calculated from ExpiresIn
	// RequestedScope is the scope string the sign-in that issued the grant
	// asked for (Login sets it; a refresh carries it over); "" for a token
	// from before it was recorded. Atlassian may grant less than asked —
	// report:personal-data is known to come back missing — so it tells
	// whether a new sign-in could add a scope the grant lacks.
	RequestedScope string `json:"requested_scope,omitempty"`
}

// IsExpired returns true if the token has expired (or will expire within 60 seconds).
func (t *OAuthToken) IsExpired() bool {
	if t.Expiry == "" {
		return true
	}
	exp, err := time.Parse(time.RFC3339, t.Expiry)
	if err != nil {
		return true
	}
	return time.Now().After(exp.Add(-60 * time.Second))
}

// TokenStore keeps one Jira account's token, OAuth or API; Exists, Delete and
// CheckWritable are the sign-in store's. Its Lock serializes this account's
// load→refresh→save across processes: Atlassian rotates the refresh token on
// every refresh, so two processes refreshing the same token make the loser's
// invalid_grant read as a revoked account.
type TokenStore struct{ secretstore.Item }

// NewTokenStore creates a TokenStore for one Jira account in the given
// workspace directory. ensureLegacyJiraAccount moves the token of an install
// from before the accounts (jira_token.json) into the first one's.
func NewTokenStore(workspaceDir string, accountID int64) *TokenStore {
	return &TokenStore{secretstore.Item{Dir: workspaceDir, Kind: secretstore.JiraToken, AccountID: accountID}}
}

// Load returns an fs.ErrNotExist error when no token is saved.
func (s *TokenStore) Load() (*OAuthToken, error) {
	data, err := s.Item.Load()
	if err != nil {
		return nil, err
	}
	var token OAuthToken
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, fmt.Errorf("parsing token: %w", err)
	}
	return &token, nil
}

// Save replaces the token. A reader that does not hold the lock (the
// Confluence scopes check) sees the old one or the new one, never a mix.
func (s *TokenStore) Save(token *OAuthToken) error {
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling token: %w", err)
	}
	return s.Item.Save(data)
}

// CloudResource represents an accessible Jira Cloud site.
type CloudResource struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatarUrl"`
}

// PrepareResult holds the data needed by the desktop app to start the OAuth flow.
type PrepareResult struct {
	AuthorizeURL string `json:"authorize_url"`
	RedirectURI  string `json:"redirect_uri"`
	State        string `json:"state"`
}

// Prepare generates an OAuth authorization URL for the desktop app flow.
func Prepare(cfg JiraOAuthConfig, customRedirectURI string) (*PrepareResult, error) {
	state, err := auth.RandomState()
	if err != nil {
		return nil, fmt.Errorf("generating state: %w", err)
	}

	redirectURI := customRedirectURI
	if redirectURI == "" {
		redirectURI = fmt.Sprintf("http://localhost:%d%s", defaultRedirectPort, callbackPath)
	}

	authorizeURL := buildAuthURL(cfg, redirectURI, state, JiraScopes)

	return &PrepareResult{
		AuthorizeURL: authorizeURL,
		RedirectURI:  redirectURI,
		State:        state,
	}, nil
}

// buildAuthURL builds the Atlassian authorize URL requesting scope — callers
// decide which scope set (JiraScopes by default, OAuthScopes when the caller
// opted into Confluence) rather than buildAuthURL hardcoding one, so
// requesting Confluence access is opt-in per login, not baked into every
// Jira connect (see LoginOptions.WithConfluence — an OAuth app without the
// Confluence API enabled in the developer console rejects the wider scope
// set outright, breaking `jira login`/`jira add` for everyone by default).
func buildAuthURL(cfg JiraOAuthConfig, redirectURI, state, scope string) string {
	params := url.Values{
		"audience":      {"api.atlassian.com"},
		"client_id":     {cfg.ClientID},
		"scope":         {scope},
		"redirect_uri":  {redirectURI},
		"state":         {state},
		"response_type": {"code"},
		"prompt":        {"consent"},
	}
	return jiraAuthEndpoint + "?" + strings.ReplaceAll(params.Encode(), "+", "%20")
}

// exchangeCode exchanges an authorization code for tokens via raw HTTP POST.
func exchangeCode(ctx context.Context, cfg JiraOAuthConfig, code, redirectURI string) (*OAuthToken, error) {
	payload := map[string]string{
		"grant_type":    "authorization_code",
		"client_id":     cfg.ClientID,
		"client_secret": cfg.ClientSecret,
		"code":          code,
		"redirect_uri":  redirectURI,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, jiraTokenEndpoint, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token exchange request: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token exchange failed (%d): %s", resp.StatusCode, respBody)
	}

	var token OAuthToken
	if err := json.Unmarshal(respBody, &token); err != nil {
		return nil, fmt.Errorf("decoding token response: %w", err)
	}

	// Calculate expiry from expires_in.
	if token.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}

	return &token, nil
}

// Complete exchanges an authorization code for tokens.
func Complete(ctx context.Context, cfg JiraOAuthConfig, code, redirectURI string) (*OAuthToken, error) {
	if code == "" {
		return nil, fmt.Errorf("no authorization code provided")
	}
	return exchangeCode(ctx, cfg, code, redirectURI)
}

// RefreshToken refreshes an expired access token using a refresh token,
// against the package's jiraTokenEndpoint. Client's own refresh paths call
// refreshTokenAt directly with c.tokenEndpoint() instead, so a test can
// redirect one Client's refreshes to a private httptest.Server without
// mutating jiraTokenEndpoint — package state a concurrent test could race.
func RefreshToken(ctx context.Context, cfg JiraOAuthConfig, refreshToken string) (*OAuthToken, error) {
	return refreshTokenAt(ctx, cfg, refreshToken, jiraTokenEndpoint)
}

// refreshTokenAt is RefreshToken with the token endpoint as a parameter.
func refreshTokenAt(ctx context.Context, cfg JiraOAuthConfig, refreshToken, tokenURL string) (*OAuthToken, error) {
	payload := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     cfg.ClientID,
		"client_secret": cfg.ClientSecret,
		"refresh_token": refreshToken,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("refresh token request: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		if isInvalidGrant(respBody) {
			return nil, fmt.Errorf("%w: %s", ErrAuthRevoked, respBody)
		}
		if isClientRejected(respBody) {
			return nil, fmt.Errorf("%w (%d): %s", ErrClientRejected, resp.StatusCode, respBody)
		}
		return nil, fmt.Errorf("refresh token failed (%d): %s", resp.StatusCode, respBody)
	}

	var token OAuthToken
	if err := json.Unmarshal(respBody, &token); err != nil {
		return nil, fmt.Errorf("decoding refresh response: %w", err)
	}

	if token.ExpiresIn > 0 {
		token.Expiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}

	return &token, nil
}

// FetchAccessibleResources fetches the list of Jira Cloud sites accessible with the given token.
func FetchAccessibleResources(ctx context.Context, accessToken string) ([]CloudResource, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jiraAccessibleResources, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("accessible resources request: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, logredact.Errorf("accessible resources failed (%d): %s", resp.StatusCode, logredact.Text(body))
	}

	var resources []CloudResource
	if err := json.Unmarshal(body, &resources); err != nil {
		return nil, fmt.Errorf("decoding accessible resources: %w", err)
	}

	return resources, nil
}

// FetchMyself is the signed-in person's own identity on the site cloudID,
// read with a fresh grant's access token before any account holds it (the
// company setup check matches the person's existing account by it, #1887).
func FetchMyself(ctx context.Context, accessToken, cloudID string) (Myself, error) {
	u := myselfAPIRoot + "/ex/jira/" + url.PathEscape(cloudID) + "/rest/api/3/myself"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Myself{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return Myself{}, fmt.Errorf("myself request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Myself{}, fmt.Errorf("myself request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return Myself{}, logredact.Errorf("myself failed (%d): %s", resp.StatusCode, logredact.Text(body))
	}
	var m Myself
	if err := json.Unmarshal(body, &m); err != nil {
		return Myself{}, fmt.Errorf("decoding myself: %w", err)
	}
	if m.AccountID == "" {
		return Myself{}, errors.New("myself: no account id in the answer")
	}
	return m, nil
}

// openBrowserFunc can be replaced in tests.
var (
	openBrowserMu   sync.Mutex
	openBrowserFunc = auth.OpenBrowser
)

func getOpenBrowserFunc() func(string) {
	openBrowserMu.Lock()
	defer openBrowserMu.Unlock()
	return openBrowserFunc
}

// LoginOptions configures the Login flow behaviour.
type LoginOptions struct {
	SkipBrowserOpen bool
	// AppReturn adds the "Back to Watchtower" link to the callback page
	// (oauthpage); the CLI command brings the app back itself
	// (oauthpage.ReturnAfterLogin). Off for plain CLI logins.
	AppReturn bool
	// WithConfluence requests OAuthScopes (JiraScopes + ConfluenceScopes)
	// instead of the default JiraScopes-only. Opt-in: an Atlassian OAuth app
	// that hasn't enabled the Confluence API in its developer console rejects
	// the wider scope set outright, so requesting it unconditionally would
	// break every `jira login`/`jira add` for such an app.
	WithConfluence bool
	// WithConfluenceWrite additionally requests ConfluenceWriteScopes,
	// implying WithConfluence (enforced in Login's scope-building below, so
	// any caller of LoginOptions gets the implication, not just the CLI flag
	// parser). Opt-in via `jira login|add --with-confluence-write`: editing
	// Confluence pages is a stronger grant than the read-only sync, so it is
	// never requested unless asked for.
	WithConfluenceWrite bool
	// WithPersonalDataReporting additionally requests PDRScope, which the
	// Personal Data Reporting phase needs (#1887 §6). Set for a company's
	// app, whose setup guide enables the permission; an app without it
	// rejects the scope outright, so it is never requested otherwise.
	WithPersonalDataReporting bool
}

// Login performs the Jira OAuth2 (3LO) flow via a local HTTP callback server.
// Plain HTTP (not TLS) is used intentionally for loopback redirect URIs.
func Login(ctx context.Context, cfg JiraOAuthConfig, out io.Writer, opts ...LoginOptions) (*OAuthToken, error) {
	var opt LoginOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	listener, err := listenLocal()
	if err != nil {
		return nil, fmt.Errorf("starting local server: %w", err)
	}
	defer listener.Close()

	addr := listener.Addr().String()
	redirectURI := fmt.Sprintf("http://localhost:%s%s", auth.PortFromAddr(addr), callbackPath)

	scope := JiraScopes
	if opt.WithConfluence || opt.WithConfluenceWrite {
		scope = OAuthScopes
	}
	if opt.WithConfluenceWrite {
		scope += " " + ConfluenceWriteScopes
	}
	if opt.WithPersonalDataReporting {
		scope += " " + PDRScope
	}

	token, err := auth.RunLoopback(ctx, listener, auth.LoopbackSpec{
		Out:          out,
		CallbackPath: callbackPath,
		AuthorizeURL: func(state, _ string) string {
			return buildAuthURL(cfg, redirectURI, state, scope)
		},
		PageName:        "Jira",
		BrowserName:     "Jira",
		AppReturn:       opt.AppReturn,
		SkipBrowserOpen: opt.SkipBrowserOpen,
		OpenBrowser:     getOpenBrowserFunc(),
		Timeout:         loginTimeout,
		Denied: func(reason string) error {
			if reason == "invalid_scope" {
				return fmt.Errorf("jira authorization denied: %s: %w", reason, ErrScopeRefused)
			}
			return fmt.Errorf("jira authorization denied: %s", reason)
		},
	}, func(ctx context.Context, code, _ string) (*OAuthToken, error) {
		return exchangeCode(ctx, cfg, code, redirectURI)
	})
	if err != nil {
		return nil, err
	}
	token.RequestedScope = scope
	return token, nil
}

// listenLocal tries preferred ports (18511-18520), then falls back to a random port.
func listenLocal() (net.Listener, error) {
	preferred := []int{18511, 18512, 18513, 18514, 18515, 18516, 18517, 18518, 18519, 18520}
	for _, port := range preferred {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}
