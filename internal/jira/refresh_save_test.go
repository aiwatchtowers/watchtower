package jira

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// refreshPaths are the two ways a client refreshes: the token expired, or
// Atlassian refused it.
var refreshPaths = map[string]func(c *Client) error{
	"expired": func(c *Client) error {
		_, err := c.getAccessToken(context.Background())
		return err
	},
	"refused": func(c *Client) error { return c.refreshIfCurrent(context.Background(), "stale") },
}

func refreshClient(t *testing.T) (*Client, *TokenStore, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"new","refresh_token":"rt2","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)
	store := NewTokenStore(t.TempDir(), 1)
	require.NoError(t, store.Save(&OAuthToken{AccessToken: "stale", RefreshToken: "rt1", Expiry: time.Now().Add(-time.Hour).Format(time.RFC3339)}))
	c := NewClient("cloud", JiraOAuthConfig{ClientID: "c", ClientSecret: "s"}, store)
	c.tokenURL = srv.URL
	return c, store, &requests
}

// F8: a store that cannot save is found before the refresh, so the one-use
// refresh token is not spent.
func TestRefreshNotSentWhenItCannotBeSaved(t *testing.T) {
	for name, refresh := range refreshPaths {
		t.Run(name, func(t *testing.T) {
			c, store, requests := refreshClient(t)
			before, err := store.Item.Load()
			require.NoError(t, err)
			secretstoretest.InstallFailing(t).PutErr = secretstore.ErrUnavailable

			require.ErrorIs(t, refresh(c), secretstore.ErrUnavailable)
			assert.Zero(t, requests.Load(), "the refresh token was spent")
			after, err := store.Item.Load()
			require.NoError(t, err)
			assert.Equal(t, string(before), string(after))
		})
	}
}

// Atlassian rotated the refresh token: a cancel of the caller must not lose
// the answer. A caller that gave up before the request sends none.
func TestRefresh_CallerCancelStillSaves(t *testing.T) {
	for name, refresh := range map[string]func(ctx context.Context, c *Client) error{
		"expired": func(ctx context.Context, c *Client) error {
			_, err := c.getAccessToken(ctx)
			return err
		},
		"refused": func(ctx context.Context, c *Client) error { return c.refreshIfCurrent(ctx, "stale") },
	} {
		t.Run(name, func(t *testing.T) {
			c, store, requests := refreshClient(t)
			gaveUp, cancel := context.WithCancel(context.Background())
			cancel()
			require.ErrorIs(t, refresh(gaveUp, c), context.Canceled)
			assert.Zero(t, requests.Load(), "a request for a caller that gave up")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				cancel()
				_, _ = w.Write([]byte(`{"access_token":"new","refresh_token":"rt2","expires_in":3600}`))
			}))
			defer srv.Close()
			c.tokenURL = srv.URL
			require.NoError(t, refresh(ctx, c))
			require.Error(t, ctx.Err())
			saved, err := store.Load()
			require.NoError(t, err)
			assert.Equal(t, "rt2", saved.RefreshToken)
		})
	}
}

// A refreshed token whose first save fails is saved by the second.
func TestRefreshSaveIsTriedTwice(t *testing.T) {
	for name, refresh := range refreshPaths {
		t.Run(name, func(t *testing.T) {
			c, store, requests := refreshClient(t)
			secretstoretest.InstallFailing(t).Saves = []error{secretstore.ErrUnavailable}

			require.NoError(t, refresh(c))
			assert.Equal(t, int32(1), requests.Load())
			saved, err := store.Load()
			require.NoError(t, err)
			assert.Equal(t, "rt2", saved.RefreshToken)
		})
	}
}
