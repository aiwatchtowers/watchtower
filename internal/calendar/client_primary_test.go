package calendar

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PrimaryCalendarID reads calendarList.get "primary" (covered by the
// calendarlist.readonly scope as well as calendar.readonly): its id is the login the
// token signs in as (#2522).
func TestClient_PrimaryCalendarID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/me/calendarList/primary", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer fresh", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"id":"bob@example.org","summary":"Bob"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	prev := calendarAPIBase
	calendarAPIBase = srv.URL
	t.Cleanup(func() { calendarAPIBase = prev })

	client := &Client{hc: srv.Client(), accessToken: "fresh"}
	id, err := client.PrimaryCalendarID(context.Background())

	require.NoError(t, err)
	assert.Equal(t, "bob@example.org", id)
}

// A failed read is an error, never an empty login.
func TestClient_PrimaryCalendarIDError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	prev := calendarAPIBase
	calendarAPIBase = srv.URL
	t.Cleanup(func() { calendarAPIBase = prev })

	client := &Client{hc: srv.Client(), accessToken: "fresh"}
	_, err := client.PrimaryCalendarID(context.Background())

	require.Error(t, err)
}
