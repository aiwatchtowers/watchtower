package dpoptest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Request is one request the fake received.
type Request struct {
	Path          string
	Grant         string // grant_type of a token request
	Authorization string
	DPoP          string // the raw proof header, "" when absent
	Proof         *Proof // the verified proof; nil when absent or invalid
	ProofErr      error
}

// Google is a fake Google token endpoint (/token) and API (any other path).
// Token requests answer TokenType tokens with Scope; when RequireNonce is
// set, a proof without the current nonce gets use_dpop_nonce (once per
// nonce). API requests answer `{}`.
type Google struct {
	*httptest.Server
	TokenType    string
	Scope        string
	RequireNonce bool

	mu       sync.Mutex
	requests []Request
	issued   int
	nonce    int
}

// NewGoogle starts the fake; it is closed with the test.
func NewGoogle(t *testing.T) *Google {
	t.Helper()
	g := &Google{TokenType: "DPoP"}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.Close)
	return g
}

// Requests returns what the fake received so far.
func (g *Google) Requests() []Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Request(nil), g.requests...)
}

// TokenURL is the fake token endpoint.
func (g *Google) TokenURL() string { return g.URL + "/token" }

func (g *Google) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	rec := Request{Path: r.URL.Path, Grant: r.PostForm.Get("grant_type"), Authorization: r.Header.Get("Authorization"), DPoP: r.Header.Get("DPoP")}
	if rec.DPoP != "" {
		rec.Proof, rec.ProofErr = Verify(rec.DPoP)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, rec)

	if r.URL.Path != "/token" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
		return
	}
	if g.RequireNonce && rec.Proof != nil {
		want := fmt.Sprintf("nonce-%d", g.nonce)
		if rec.Proof.Claims.Nonce != want {
			g.nonce++
			w.Header().Set("DPoP-Nonce", fmt.Sprintf("nonce-%d", g.nonce))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"use_dpop_nonce","error_description":"Authorization server requires nonce in DPoP proof"}`))
			return
		}
	}
	g.issued++
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"access_token":"at-%d","refresh_token":"rt","token_type":%q,"scope":%q,"expires_in":3599}`, g.issued, g.TokenType, g.Scope)
}
