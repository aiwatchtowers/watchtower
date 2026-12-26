package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var graphqlEndpoint = "https://api.linear.app/graphql"

// ErrRateLimited means Linear's request or complexity budget is exhausted and
// the reset is too far away to wait for. The syncer holds its watermark.
var ErrRateLimited = errors.New("linear rate limited")

// ErrNotFound wraps Linear's "Entity not found" GraphQL error: the id names
// nothing the token can see.
var ErrNotFound = errors.New("linear entity not found")

const (
	minRequestsRemaining   = 5
	minComplexityRemaining = 20000
	maxGateWait            = 10 * time.Minute
	maxResponseBytes       = 32 << 20
)

// Client is a Linear GraphQL client for one account: bearer auth from the
// token store, single-flight refresh, and a rate-limit gate.
type Client struct {
	endpoint string
	tokenURL string // overrides the package tokenEndpoint when set (tests)
	cfg      OAuthConfig
	// oauthSource, when set, gives the client to refresh with at refresh
	// time (SetOAuthSource) instead of cfg.
	oauthSource func() (OAuthConfig, error)
	store       *TokenStore
	http        *http.Client
	mu          sync.Mutex // held across load-check-refresh-save
	logger      *log.Logger
	gate        rateGate
	// beforeTokenLock, when set (tests only), runs right before a refresh
	// takes the cross-process token lock.
	beforeTokenLock func()
}

// NewClient creates a client reading and refreshing tokens through store.
func NewClient(cfg OAuthConfig, store *TokenStore) *Client {
	return &Client{
		endpoint: graphqlEndpoint,
		cfg:      cfg,
		store:    store,
		http:     &http.Client{Timeout: 30 * time.Second},
		logger:   log.New(io.Discard, "", 0),
	}
}

// SetLogger sets the logger for diagnostics.
func (c *Client) SetLogger(l *log.Logger) {
	if l != nil {
		c.logger = l
	}
}

// SetOAuthSource makes every refresh ask source for the OAuth client, so a
// long-lived client (the daemon's) follows a re-login through a company's
// new app instead of the client it was built with. It runs under the token
// lock, next to the token it refreshes. A source error refreshes nothing and
// is returned as is (the source wraps oauthclient.ErrClientRejected when the
// account needs a new sign-in).
func (c *Client) SetOAuthSource(source func() (OAuthConfig, error)) {
	c.oauthSource = source
}

func (c *Client) tokenEndpoint() string {
	if c.tokenURL != "" {
		return c.tokenURL
	}
	return tokenEndpoint
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

// classifyGraphQLErrors maps a non-empty errors list: AUTHENTICATION_ERROR is
// an auth failure (retryable once), RATELIMITED wraps ErrRateLimited, anything
// else reports the first message.
func classifyGraphQLErrors(errs []gqlError) (authFailed bool, err error) {
	for _, e := range errs {
		if e.Extensions.Code == "AUTHENTICATION_ERROR" {
			return true, nil
		}
	}
	for _, e := range errs {
		if e.Extensions.Code == "RATELIMITED" {
			return false, fmt.Errorf("%w: %s", ErrRateLimited, e.Message)
		}
	}
	if strings.HasPrefix(errs[0].Message, "Entity not found") {
		return false, fmt.Errorf("%w: %s", ErrNotFound, errs[0].Message)
	}
	return false, fmt.Errorf("linear graphql: %s", errs[0].Message)
}

// Do runs one GraphQL operation and decodes resp.data into out.
func (c *Client) Do(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return fmt.Errorf("encoding linear request: %w", err)
	}
	for attempt := 0; ; attempt++ {
		if err := c.gate.wait(ctx); err != nil {
			return err
		}
		access, isKey, err := c.getAccessToken(ctx)
		if err != nil {
			return err
		}
		authFailed, err := c.send(ctx, body, access, isKey, out)
		if !authFailed {
			return err
		}
		if isKey {
			// A personal API key has nothing to refresh: a rejection is final.
			return fmt.Errorf("%w: API key rejected", ErrAuthRevoked)
		}
		if attempt > 0 {
			return fmt.Errorf("%w: request rejected after token refresh", ErrAuthRevoked)
		}
		if err := c.refreshIfCurrent(ctx, access); err != nil {
			return err
		}
	}
}

// send performs one HTTP round trip. authFailed reports an authentication
// failure (HTTP 401 or AUTHENTICATION_ERROR), which the caller may retry once.
func (c *Client) send(ctx context.Context, body []byte, access string, isKey bool, out any) (authFailed bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if isKey {
		req.Header.Set("Authorization", access) // personal API keys go without a Bearer prefix
	} else {
		req.Header.Set("Authorization", "Bearer "+access)
	}
	resp, err := c.http.Do(req) // endpoint is a package var, overridden only by tests
	if err != nil {
		return false, fmt.Errorf("linear request: %w", err)
	}
	defer resp.Body.Close()
	c.gate.record(resp.Header)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return false, fmt.Errorf("reading linear response: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return true, nil
	}
	var gr gqlResponse
	parseErr := json.Unmarshal(raw, &gr)
	if parseErr == nil && len(gr.Errors) > 0 {
		return classifyGraphQLErrors(gr.Errors)
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("linear graphql: HTTP %d", resp.StatusCode)
	}
	if parseErr != nil {
		return false, fmt.Errorf("parsing linear response: %w", parseErr)
	}
	if out == nil || len(gr.Data) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(gr.Data, out); err != nil {
		return false, fmt.Errorf("decoding linear data: %w", err)
	}
	return false, nil
}

// getAccessToken loads the current token, refreshing if expired. isKey reports
// a personal API key, which is used as-is and never refreshed.
func (c *Client) getAccessToken(ctx context.Context) (access string, isKey bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	token, err := c.store.Load()
	if err != nil {
		return "", false, fmt.Errorf("loading token: %w", err)
	}
	if token.IsAPIKey() {
		return token.AccessToken, true, nil
	}
	if !token.IsExpired() {
		return token.AccessToken, false, nil
	}
	// Expired: refresh under the cross-process lock, re-reading first — another
	// process may have rotated the refresh token while this one waited.
	unlock, err := c.lockStore(ctx)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	token, err = c.store.Load()
	if err != nil {
		return "", false, fmt.Errorf("loading token: %w", err)
	}
	if !token.IsExpired() {
		return token.AccessToken, false, nil
	}
	access, err = c.refreshAndSave(ctx, token)
	return access, false, err
}

// lockStore takes the token store's cross-process lock.
func (c *Client) lockStore(ctx context.Context) (func(), error) {
	if c.beforeTokenLock != nil {
		c.beforeTokenLock()
	}
	return c.store.Lock(ctx)
}

// refreshIfCurrent refreshes the stored token only if its access token still
// equals usedToken: racing requests that hit the same 401 must not both spend
// the rotating refresh token. c.mu and the file lock make the check atomic
// across goroutines and processes.
func (c *Client) refreshIfCurrent(ctx context.Context, usedToken string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	unlock, err := c.lockStore(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	token, err := c.store.Load()
	if err != nil {
		return fmt.Errorf("loading token: %w", err)
	}
	if token.AccessToken != usedToken {
		return nil // someone else already refreshed; the retry picks it up
	}
	_, err = c.refreshAndSave(ctx, token)
	return err
}

// refreshAndSave spends old's one-use refresh token and saves what came for
// it; the caller holds the lock. A store that cannot save is found first, so
// the refresh token is not spent for nothing; a failed save is tried once more.
// A caller that gave up before the request sends none; once it is sent, the
// answer is saved whatever becomes of the caller (the HTTP client's timeout
// bounds it).
func (c *Client) refreshAndSave(ctx context.Context, old *Token) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cfg := c.cfg
	if c.oauthSource != nil {
		var err error
		if cfg, err = c.oauthSource(); err != nil {
			return "", fmt.Errorf("resolving the OAuth client: %w", err)
		}
	}
	if err := c.store.CheckWritable(); err != nil {
		return "", fmt.Errorf("the token is not refreshed, the new one could not be saved: %w", err)
	}
	nt, err := refreshToken(context.WithoutCancel(ctx), cfg, old.RefreshToken, c.tokenEndpoint())
	if err != nil {
		return "", err
	}
	if nt.Scope == "" {
		nt.Scope = old.Scope
	}
	if err := c.store.Save(nt); err != nil {
		if retryErr := c.store.Save(nt); retryErr != nil {
			return "", fmt.Errorf("saving refreshed token: %w", retryErr)
		}
	}
	c.logger.Printf("linear: access token refreshed")
	return nt.AccessToken, nil
}

// rateGate remembers the last reported rate-limit state and delays requests
// while a budget is nearly spent.
type rateGate struct {
	mu                  sync.Mutex
	requestsRemaining   int64
	requestsReset       time.Time
	complexityRemaining int64
	complexityReset     time.Time
	haveRequests        bool
	haveComplexity      bool
}

func headerInt(h http.Header, key string) (int64, bool) {
	v, err := strconv.ParseInt(h.Get(key), 10, 64)
	return v, err == nil
}

func (g *rateGate) record(h http.Header) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if rem, ok := headerInt(h, "X-RateLimit-Requests-Remaining"); ok {
		g.requestsRemaining, g.haveRequests = rem, true
		if ms, ok := headerInt(h, "X-RateLimit-Requests-Reset"); ok {
			g.requestsReset = time.UnixMilli(ms)
		}
	}
	if rem, ok := headerInt(h, "X-RateLimit-Complexity-Remaining"); ok {
		g.complexityRemaining, g.haveComplexity = rem, true
		if ms, ok := headerInt(h, "X-RateLimit-Complexity-Reset"); ok {
			g.complexityReset = time.UnixMilli(ms)
		}
	}
}

// wait blocks until the budgets recover, or returns ErrRateLimited when the
// reset is more than maxGateWait away.
func (g *rateGate) wait(ctx context.Context) error {
	g.mu.Lock()
	var reset time.Time
	if g.haveRequests && g.requestsRemaining < minRequestsRemaining {
		reset = g.requestsReset
	}
	if g.haveComplexity && g.complexityRemaining < minComplexityRemaining && g.complexityReset.After(reset) {
		reset = g.complexityReset
	}
	g.mu.Unlock()

	d := time.Until(reset)
	if d <= 0 {
		return nil
	}
	if d > maxGateWait {
		return fmt.Errorf("%w: budget resets in %s", ErrRateLimited, d.Round(time.Second))
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
