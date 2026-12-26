package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"watchtower/internal/logredact"
	"watchtower/internal/netsec"
)

// quickCheckTimeout bounds each check that only reads the server's state.
// Loading the model is not one of them: it runs as long as the caller allows.
const quickCheckTimeout = 10 * time.Second

// maxNativeAnswer bounds a native endpoint's answer. /api/show carries the
// model's license and template, so it is far above a usual answer.
const maxNativeAnswer = 16 << 20

// State is what a check found out. It is valid next to an error too: what
// could not be confirmed stays false or 0.
type State struct {
	Reachable bool // an Ollama server listed its models at the address
	Installed bool // the server lists the model, or describes it under this name
	// OnThisMac is true only when the address is loopback and the server
	// described the model with no sign of it running elsewhere.
	OnThisMac bool
	// ContextTokens is the context the loaded model runs with, which is
	// often smaller than the model's own maximum. 0 when unknown.
	ContextTokens int
}

// checkClient sends the checks' requests.
var checkClient = &http.Client{
	Transport: localClient.Transport,
	// Any redirect is an unexpected answer here, reported by its status.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// CheckAddress refuses a base URL the client cannot call; "" is the default
// address. It sends no request.
func CheckAddress(baseURL string) error {
	if baseURL == "" {
		return nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%q is not a server address: it starts with http:// or https://", baseURL)
	}
	return nil
}

// CheckOnThisMac reports whether model on the Ollama server at baseURL runs on
// this Mac. It guards raw text, so it fails closed: an answer it cannot read
// never gives OnThisMac. It does not load the model, so ContextTokens stays 0
// and it is cheap enough to run right before each call: a cloud model can
// appear under the same name at any time.
//
// A server that is down, or is not Ollama, is State{} with an error. An
// address that is not loopback is State{} with no error, and gets no request.
// The address is used exactly as the chat calls use it, so one they cannot
// work with (ending in /v1) does not pass here either. AnswerFrom tells the
// results apart, also those of the checks below.
func CheckOnThisMac(ctx context.Context, baseURL, model string) (State, error) {
	st, err := newNativeAPI(checkClient, baseURL).checkOnThisMac(ctx, model)
	return st, checked(err)
}

// CheckLocal is CheckOnThisMac plus the context size. Reading the size loads
// the model, which can take a minute and a lot of memory, so that happens only
// for a model that is on this Mac.
//
// Reachable and OnThisMac next to an error say that the server answered and
// could not load the model. When it stopped answering, Reachable is false.
func CheckLocal(ctx context.Context, baseURL, model string) (State, error) {
	st, err := newNativeAPI(checkClient, baseURL).checkLocal(ctx, model)
	return st, checked(err)
}

// CheckLoaded is CheckLocal without the loading, for a screen that is only
// looked at: ContextTokens stays 0 while the model is not loaded.
func CheckLoaded(ctx context.Context, baseURL, model string) (State, error) {
	_, st, err := Look(ctx, baseURL, model)
	return st, err
}

// Look is CheckLoaded that also lists the installed models that run on this
// Mac, cloud models left out, from one reading of the server's list. The names
// are valid next to an error too. An address that is not loopback has none and
// gets no request. With no model it only lists.
func Look(ctx context.Context, baseURL, model string) (names []string, st State, err error) {
	a := newNativeAPI(checkClient, baseURL)
	models, local, err := a.installed(ctx)
	if err != nil || !local {
		return nil, st, checked(err)
	}
	for _, m := range models {
		if m.Name != "" && !m.isRemote() && !HasCloudName(m.Name) {
			names = append(names, m.Name)
		}
	}
	if model == "" {
		return names, State{Reachable: true}, nil
	}
	st, err = a.describe(ctx, models, model)
	if err != nil || !st.OnThisMac {
		return names, st, checked(err)
	}
	st.ContextTokens, err = a.loadedContext(ctx, model)
	return names, st, checked(err)
}

// Version is the version of the Ollama server at baseURL. An address that is
// not loopback gets no request; AnswerOf reads its error as AnswerElsewhere.
func Version(ctx context.Context, baseURL string) (string, error) {
	a := newNativeAPI(checkClient, baseURL)
	local, err := a.isLoopback()
	if err != nil {
		return "", checked(err)
	}
	if !local {
		return "", checked(fmt.Errorf("the ollama address is %w", errElsewhere))
	}
	var answer struct {
		Version string `json:"version"`
	}
	if err := a.quickCall(ctx, http.MethodGet, "/api/version", nil, &answer); err != nil {
		return "", checked(err)
	}
	if answer.Version == "" {
		return "", checked(replyError{errors.New("ollama /api/version: the answer has no version")})
	}
	return answer.Version, nil
}

// OtherProgram reports whether a program that is not Ollama answers at
// baseURL: an HTTP reply came and holds no version of Ollama's. A connection
// that broke, no answer and an address elsewhere say nothing: false. It is for
// an address whose answer was AnswerInvalid.
func OtherProgram(ctx context.Context, baseURL string) bool {
	_, err := Version(ctx, baseURL)
	var reply replyError
	return errors.As(err, &reply)
}

// replyError is about an HTTP reply that came in whole, or with a status that
// is no success, and cannot be used.
type replyError struct{ error }

func (e replyError) Unwrap() error { return e.error }

// noModelError is the server's word that it has no model of the name asked for.
type noModelError struct{ error }

func (e noModelError) Unwrap() error { return e.error }

// saysNoModel reports whether a reply is Ollama's "model 'x' not found". The
// status alone is not enough: a server without the endpoint answers 404 too.
func saysNoModel(status int, body []byte) bool {
	var reply struct {
		Error string `json:"error"`
	}
	if status != http.StatusNotFound || json.Unmarshal(body, &reply) != nil {
		return false
	}
	text := strings.ToLower(reply.Error)
	return strings.Contains(text, "model") && strings.Contains(text, "not found")
}

func (a nativeAPI) isLoopback() (bool, error) {
	u, err := url.Parse(a.root)
	if err != nil {
		return false, fmt.Errorf("parsing the ollama address: %w", err)
	}
	return netsec.IsLoopbackHost(u.Hostname()), nil
}

// installed reads the server's model list. An address that is not loopback is
// not asked: local is false.
func (a nativeAPI) installed(ctx context.Context) (models []listedModel, local bool, err error) {
	if local, err := a.isLoopback(); err != nil || !local {
		return nil, false, err
	}
	var tags struct {
		Models []listedModel `json:"models"`
	}
	if err := a.quickCall(ctx, http.MethodGet, "/api/tags", nil, &tags); err != nil {
		return nil, true, err
	}
	if tags.Models == nil {
		return nil, true, errors.New("ollama /api/tags: the answer has no model list")
	}
	// Another program's list, in which no model being found says nothing.
	if slices.ContainsFunc(tags.Models, func(m listedModel) bool { return m.Name == "" && m.Model == "" }) {
		return nil, true, errors.New("ollama /api/tags: the list has an entry without a name")
	}
	return tags.Models, true, nil
}

func (a nativeAPI) checkOnThisMac(ctx context.Context, model string) (State, error) {
	models, local, err := a.installed(ctx)
	if err != nil || !local {
		return State{}, err
	}
	return a.describe(ctx, models, model)
}

// describe finds model among the server's models and asks where it runs. The
// server knows a model by more names than it lists ("library/name" and others),
// so one that is not listed is asked about too, and only the server's own word
// that it has no such model is State{Reachable} without an error.
func (a nativeAPI) describe(ctx context.Context, models []listedModel, model string) (State, error) {
	st := State{Reachable: true}
	remote := HasCloudName(model)
	for _, m := range models {
		if m.is(model) {
			st.Installed = true
			remote = remote || m.isRemote()
		}
	}
	if st.Installed && remote {
		return st, nil
	}

	var show struct {
		remoteMark
		ModelInfo map[string]json.RawMessage `json:"model_info"`
	}
	if err := a.quickCall(ctx, http.MethodPost, "/api/show", map[string]any{"model": model}, &show); err != nil {
		var none noModelError
		if !st.Installed && errors.As(err, &none) {
			return st, nil
		}
		return st, err
	}
	if show.isRemote() {
		st.Installed = true
		return st, nil
	}
	// Without a description, a missing cloud mark proves nothing.
	if len(show.ModelInfo) == 0 {
		return st, errors.New("ollama /api/show: the answer does not describe the model")
	}
	st.Installed = true
	if remote {
		return st, nil
	}
	st.OnThisMac = true
	return st, nil
}

func (a nativeAPI) checkLocal(ctx context.Context, model string) (State, error) {
	st, err := a.checkOnThisMac(ctx, model)
	if err != nil || !st.OnThisMac {
		return st, err
	}

	// A generate call without a prompt only loads the model.
	var load struct {
		Error string `json:"error"`
	}
	if err := a.call(ctx, http.MethodPost, "/api/generate", map[string]any{"model": model, "stream": false}, &load); err != nil {
		st.Reachable = refusedLoad(err)
		return st, err
	}
	if load.Error != "" {
		return st, logredact.Errorf("ollama /api/generate: loading the model failed: %s", logredact.Text(load.Error))
	}
	st.ContextTokens, err = a.loadedContext(ctx, model)
	st.Reachable = err == nil
	return st, err
}

// refusedLoad reports whether err is the server's own word that it cannot load
// the model. One that is gone, sends the caller elsewhere (3xx), does not let it
// in (401, 403), has too many requests (429, 503) or lost the model meanwhile
// (404) says nothing about that.
func refusedLoad(err error) bool {
	var answer *statusError
	if !errors.As(err, &answer) {
		return false
	}
	switch answer.code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return false
	}
	return answer.code >= http.StatusBadRequest
}

// statusError is an answer with a status other than 200.
type statusError struct {
	code int
	error
}

// loadedContext is the context the model runs with now, 0 when it is not
// loaded or the server does not say.
func (a nativeAPI) loadedContext(ctx context.Context, model string) (int, error) {
	var running struct {
		Models []struct {
			listedModel
			ContextLength int `json:"context_length"`
		} `json:"models"`
	}
	if err := a.quickCall(ctx, http.MethodGet, "/api/ps", nil, &running); err != nil {
		return 0, err
	}
	tokens := 0
	for _, m := range running.Models {
		// Listed twice, either copy may answer: count on the smaller one.
		if m.is(model) && m.ContextLength > 0 && (tokens == 0 || m.ContextLength < tokens) {
			tokens = m.ContextLength
		}
	}
	return tokens, nil
}

// remoteMark holds the fields Ollama sets on a model it proxies to another
// server.
type remoteMark struct {
	RemoteHost  string `json:"remote_host"`
	RemoteModel string `json:"remote_model"`
}

func (r remoteMark) isRemote() bool { return r.RemoteHost != "" || r.RemoteModel != "" }

// listedModel is one entry of /api/tags or /api/ps.
type listedModel struct {
	remoteMark
	Name  string `json:"name"`
	Model string `json:"model"`
}

func (m listedModel) is(model string) bool {
	return SameModel(m.Name, model) || SameModel(m.Model, model)
}

// SameModel reports whether two names are one model for Ollama: upper and lower
// case are the same to it, and a missing tag is ":latest".
func SameModel(a, b string) bool {
	return strings.EqualFold(withTag(a), withTag(b))
}

// withTag adds the tag Ollama assumes when a model's name has none.
func withTag(model string) string {
	if strings.Contains(model[strings.LastIndex(model, "/")+1:], ":") {
		return model
	}
	return model + ":latest"
}

// HasCloudName reports Ollama's naming of cloud models: "name:cloud",
// "name:size-cloud".
func HasCloudName(model string) bool {
	name := strings.TrimSuffix(strings.ToLower(model), ":latest")
	return strings.HasSuffix(name, ":cloud") || strings.HasSuffix(name, "-cloud")
}

// nativeAPI calls Ollama's own endpoints, which live at the server's root
// and not under the OpenAI-compatible /v1.
type nativeAPI struct {
	client *http.Client
	root   string
}

func newNativeAPI(client *http.Client, baseURL string) nativeAPI {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return nativeAPI{client: client, root: strings.TrimRight(baseURL, "/")}
}

func (a nativeAPI) quickCall(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, quickCheckTimeout)
	defer cancel()
	return a.call(ctx, method, path, in, out)
}

// call sends in as JSON (nil: no body) and decodes the answer into out.
func (a nativeAPI) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("ollama %s: marshaling request: %w", path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.root+path, body)
	if err != nil {
		return fmt.Errorf("ollama %s: creating request: %w", path, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.client.Do(req)
	if err != nil {
		return fmt.Errorf("ollama %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		var err error = &statusError{resp.StatusCode, logredact.Errorf("ollama %s returned HTTP %d: %s", path, resp.StatusCode, logredact.Text(b))}
		if saysNoModel(resp.StatusCode, b) {
			err = noModelError{err}
		}
		return replyError{err}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxNativeAnswer))
	if err != nil {
		return fmt.Errorf("ollama %s: reading the answer: %w", path, err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return replyError{fmt.Errorf("ollama %s: decoding the answer: %w", path, err)}
	}
	return nil
}
