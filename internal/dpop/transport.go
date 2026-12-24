package dpop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxErrorBody caps how much of a 400 answer is read to classify it.
const maxErrorBody = 64 << 10

// Transport wraps base (nil: http.DefaultTransport) so that every request
// carries a DPoP proof. A request with `Authorization: Bearer <t>` is sent
// as `Authorization: DPoP <t>` with ath in its proof, so API clients keep
// their bearer code; a request without one (the token endpoint) gets a
// proof without ath.
//
// A use_dpop_nonce answer — 400 with error=use_dpop_nonce from a token
// endpoint, 401 with WWW-Authenticate error="use_dpop_nonce" from a
// resource server — is retried exactly once with the server's nonce, and
// the latest nonce of each server is reused. An invalid_dpop_proof answer
// fails the request with ErrProofRejected; a missing key fails it with
// ErrKeyLost before anything is sent.
//
// A nil signer returns base unchanged: the Mac's clients stay bearer-only.
func (s *Signer) Transport(base http.RoundTripper) http.RoundTripper {
	if s == nil {
		return base
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{s: s, base: base}
}

type transport struct {
	s    *Signer
	base http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, retry, err := t.send(req, req.Body)
	if err != nil || !retry {
		return resp, err
	}
	// One retry with the nonce the server just gave. A body that cannot be
	// replayed (no GetBody) gets no retry: the caller sees the server's
	// use_dpop_nonce answer as its error, and the nonce is kept for its
	// next request. The token and API requests here all have GetBody.
	var body io.ReadCloser
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return resp, nil
		}
		if body, err = req.GetBody(); err != nil {
			return resp, nil //nolint:nilerr // no body to resend: the caller gets the nonce answer as is
		}
	}
	_ = resp.Body.Close()
	resp, _, err = t.send(req, body)
	return resp, err
}

// send sends one signed copy of req with body. retry reports a
// use_dpop_nonce answer that carried a nonce.
func (t *transport) send(req *http.Request, body io.ReadCloser) (resp *http.Response, retry bool, err error) {
	r := req.Clone(req.Context())
	r.Body = body
	var accessToken string
	if scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok &&
		(strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "DPoP")) {
		accessToken = strings.TrimSpace(tok)
		r.Header.Set("Authorization", "DPoP "+accessToken)
	}
	proof, err := t.s.proof(r.Method, r.URL, accessToken, t.s.nonceFor(r.URL))
	if err != nil {
		if body != nil {
			_ = body.Close()
		}
		return nil, false, err
	}
	r.Header.Set("DPoP", proof)

	resp, err = t.base.RoundTrip(r)
	if err != nil {
		return nil, false, err
	}
	nonce := resp.Header.Get("DPoP-Nonce")
	t.s.setNonce(r.URL, nonce)

	switch resp.StatusCode {
	case http.StatusUnauthorized:
		switch challengeError(resp.Header.Values("WWW-Authenticate")) {
		case "use_dpop_nonce":
			return resp, nonce != "", nil
		case "invalid_dpop_proof":
			_ = resp.Body.Close()
			return nil, false, ErrProofRejected
		}
	case http.StatusBadRequest:
		code, desc, err := peekError(resp)
		if err != nil {
			return nil, false, err
		}
		switch code {
		case "use_dpop_nonce":
			return resp, nonce != "", nil
		case "invalid_dpop_proof":
			_ = resp.Body.Close()
			if desc != "" {
				return nil, false, fmt.Errorf("%w (%s)", ErrProofRejected, desc)
			}
			return nil, false, ErrProofRejected
		}
	}
	return resp, false, nil
}

// peekError reads the OAuth error code of a 400 answer and puts the body
// back for the caller.
func peekError(resp *http.Response) (code, desc string, err error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = resp.Body.Close()
	if err != nil {
		return "", "", fmt.Errorf("reading token endpoint answer: %w", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(data, &e) != nil {
		// Not JSON, or not the OAuth error shape: no code, passed on as is.
		return "", "", nil //nolint:nilerr // a body that is not the OAuth error shape carries no code
	}
	return e.Error, e.Description, nil
}

// challengeError is the error parameter of a DPoP WWW-Authenticate
// challenge, "" when there is none.
func challengeError(values []string) string {
	for _, v := range values {
		scheme, params, _ := strings.Cut(strings.TrimSpace(v), " ")
		if !strings.EqualFold(scheme, "DPoP") {
			continue
		}
		for p := range strings.SplitSeq(params, ",") {
			k, val, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "error") {
				return strings.Trim(strings.TrimSpace(val), `"`)
			}
		}
	}
	return ""
}
