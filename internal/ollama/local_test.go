package ollama

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	localTags = `{"models":[{"name":"acme:latest","model":"acme:latest"}]}`
	localShow = `{"details":{"format":"gguf"},"model_info":{"acme.context_length":131072}}`
	localPS   = `{"models":[{"name":"acme:latest","model":"acme:latest","context_length":65536}]}`
)

// fakeOllama serves the native endpoints. Like the real server, /api/ps lists
// nothing until /api/generate has loaded the model.
type fakeOllama struct {
	tags, show, ps string
	status         map[string]int // path -> status, 200 when absent
	redirectTo     string         // when set, every request is redirected there

	mu       sync.Mutex
	requests []string
	bodies   map[string]string
}

func newFakeOllama() *fakeOllama {
	return &fakeOllama{
		tags: localTags, show: localShow, ps: localPS,
		status: map[string]int{}, bodies: map[string]string{},
	}
}

func (f *fakeOllama) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeOllama) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *fakeOllama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.bodies[r.URL.Path] = string(body)

	if f.redirectTo != "" {
		http.Redirect(w, r, f.redirectTo+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	if code := f.status[r.URL.Path]; code != 0 {
		http.Error(w, "boom", code)
		return
	}
	answer := ""
	switch r.URL.Path {
	case "/api/tags":
		answer = f.tags
	case "/api/show":
		answer = f.show
	case "/api/generate":
		answer = `{"done":true,"done_reason":"load"}`
	case "/api/ps":
		answer = `{"models":[]}`
		if _, loaded := f.bodies["/api/generate"]; loaded {
			answer = f.ps
		}
	default:
		http.NotFound(w, r)
		return
	}
	_, _ = io.WriteString(w, answer)
}

var (
	cheapChecks = []string{"GET /api/tags", "POST /api/show"}
	allChecks   = []string{"GET /api/tags", "POST /api/show", "POST /api/generate", "GET /api/ps"}
)

func TestCheckLocal_LocalModelReportsContextAfterLoad(t *testing.T) {
	for _, suffix := range []string{"", "/", "/v1", "/v1/"} {
		t.Run("base url ending in "+suffix, func(t *testing.T) {
			f := newFakeOllama()
			st, err := CheckLocal(context.Background(), f.start(t)+suffix, "acme")
			require.NoError(t, err)
			require.Equal(t, State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 65536}, st)
			require.Equal(t, allChecks, f.seen())
			require.JSONEq(t, `{"model":"acme","stream":false}`, f.bodies["/api/generate"], "an empty load call")
		})
	}
}

func TestCheckLocal_EachCloudMarkAloneIsNotThisMac(t *testing.T) {
	entry := func(fields string) string {
		return `{"models":[{"name":"acme:latest","model":"acme:latest",` + fields + `}]}`
	}
	show := func(fields string) string {
		return strings.TrimSuffix(localShow, "}") + "," + fields + "}"
	}
	named := func(name string) string { return `{"models":[{"name":"` + name + `","model":"` + name + `"}]}` }

	cases := map[string]struct{ tags, show, model string }{
		"remote_host in tags":        {entry(`"remote_host":"https://example.com"`), localShow, "acme"},
		"remote_model in tags":       {entry(`"remote_model":"acme"`), localShow, "acme"},
		"remote_host in show":        {localTags, show(`"remote_host":"https://example.com"`), "acme"},
		"remote_model in show":       {localTags, show(`"remote_model":"acme"`), "acme"},
		"name ends in :cloud":        {named("acme:cloud"), localShow, "acme:cloud"},
		"name ends in -cloud":        {named("acme:20b-cloud"), localShow, "acme:20b-cloud"},
		"cloud suffix in upper case": {named("acme:20b-CLOUD"), localShow, "acme:20b-CLOUD"},
		"-cloud before the tag":      {named("acme-cloud:latest"), localShow, "acme-cloud"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeOllama()
			f.tags, f.show = tc.tags, tc.show
			st, err := CheckLocal(context.Background(), f.start(t), tc.model)
			require.NoError(t, err)
			require.Equal(t, State{Reachable: true, Installed: true}, st)
			require.NotContains(t, f.seen(), "POST /api/generate", "a cloud model is never loaded")
		})
	}
}

// The check guards privacy: an answer that does not say "local" is a no.
func TestCheckLocal_UnexpectedAnswersFailClosed(t *testing.T) {
	cases := map[string]func(*fakeOllama){
		"tags empty body":          func(f *fakeOllama) { f.tags = "" },
		"tags not json":            func(f *fakeOllama) { f.tags = "<html>" },
		"tags without models":      func(f *fakeOllama) { f.tags = `{"error":"unexpected endpoint"}` },
		"tags http error":          func(f *fakeOllama) { f.status["/api/tags"] = 500 },
		"tags mark of other type":  func(f *fakeOllama) { f.tags = `{"models":[{"name":"acme:latest","remote_host":{"a":1}}]}` },
		"show empty body":          func(f *fakeOllama) { f.show = "" },
		"show not json":            func(f *fakeOllama) { f.show = localShow + "tail" },
		"show empty object":        func(f *fakeOllama) { f.show = `{}` },
		"show null":                func(f *fakeOllama) { f.show = `null` },
		"show empty model_info":    func(f *fakeOllama) { f.show = `{"model_info":{}}` },
		"show http error":          func(f *fakeOllama) { f.status["/api/show"] = 404 },
		"show mark of other type":  func(f *fakeOllama) { f.show = `{"model_info":{"a":1},"remote_model":true}` },
		"show error in a 200 body": func(f *fakeOllama) { f.show = `{"error":"boom"}` },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeOllama()
			breakIt(f)
			st, err := CheckLocal(context.Background(), f.start(t), "acme")
			require.Error(t, err)
			require.True(t, st.Reachable, "the server answered")
			require.False(t, st.OnThisMac)
			require.NotContains(t, f.seen(), "POST /api/generate")
		})
	}
}

func TestCheckLocal_ModelNotInstalled(t *testing.T) {
	for name, tags := range map[string]string{
		"no models":   `{"models":[]}`,
		"another tag": `{"models":[{"name":"acme:small","model":"acme:small"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeOllama()
			f.tags = tags
			st, err := CheckLocal(context.Background(), f.start(t), "acme")
			require.NoError(t, err)
			require.Equal(t, State{Reachable: true}, st)
			require.Equal(t, []string{"GET /api/tags"}, f.seen())
		})
	}
}

// countRequests is a default transport that answers nothing and counts.
type countRequests struct{ hosts []string }

func (c *countRequests) RoundTrip(r *http.Request) (*http.Response, error) {
	c.hosts = append(c.hosts, r.URL.Host)
	return nil, io.ErrUnexpectedEOF
}

func TestCheckLocal_RemoteOrLookAlikeHostGetsNoRequest(t *testing.T) {
	for _, base := range []string{
		"http://example.com:11434",
		"http://localhost.example.com:11434",
		"http://127.0.0.1.example.com:11434",
		"http://localhost:11434@example.com",
		"http://192.0.2.10:11434",
		"http://0.0.0.0:11434",
		"localhost:11434",
	} {
		t.Run(base, func(t *testing.T) {
			transport := &countRequests{}
			st, err := checkLocal(context.Background(), &http.Client{Transport: transport}, base, "acme")
			require.NoError(t, err)
			require.Equal(t, State{}, st)
			require.Empty(t, transport.hosts)
		})
	}
}

func TestCheckLocal_ServerDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	st, err := CheckLocal(context.Background(), srv.URL, "acme")
	require.Error(t, err)
	require.Equal(t, State{}, st)
}

func TestCheckLocal_ContextUnknownIsZero(t *testing.T) {
	want := State{Reachable: true, Installed: true, OnThisMac: true}

	t.Run("not listed as running", func(t *testing.T) {
		f := newFakeOllama()
		f.ps = `{"models":[{"name":"other:latest","context_length":4096}]}`
		st, err := CheckLocal(context.Background(), f.start(t), "acme")
		require.NoError(t, err)
		require.Equal(t, want, st)
	})
	t.Run("load fails", func(t *testing.T) {
		f := newFakeOllama()
		f.status["/api/generate"] = 500
		st, err := CheckLocal(context.Background(), f.start(t), "acme")
		require.ErrorContains(t, err, "HTTP 500")
		require.Equal(t, want, st)
		require.NotContains(t, f.seen(), "GET /api/ps")
	})
}

func TestCheckLocal_CallerContextStopsTheLoad(t *testing.T) {
	f := newFakeOllama()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" {
			f.ServeHTTP(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a gone client only once the body is read
		cancel()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	st, err := CheckLocal(ctx, srv.URL, "acme")
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, st.ContextTokens)
}

func TestCheckLocal_DoesNotFollowRedirects(t *testing.T) {
	other := newFakeOllama()
	f := newFakeOllama()
	f.redirectTo = other.start(t)

	st, err := CheckLocal(context.Background(), f.start(t), "acme")
	require.ErrorContains(t, err, "HTTP 307")
	require.Equal(t, State{Reachable: true}, st)
	require.Empty(t, other.seen())
}

// A 307 repeats the POST body, so following one off a local server would hand
// the prompt to whoever it names.
func TestChatCalls_LocalServerCannotRedirectThePromptAway(t *testing.T) {
	other := newFakeOllama()
	f := newFakeOllama()
	f.redirectTo = other.start(t)
	base := f.start(t)

	_, _, _, err := NewGenerator("m", "m", base).Generate(context.Background(), "", "raw text", "")
	require.ErrorContains(t, err, "redirect refused")

	_, _, err = NewClient("m", base).QuerySync(context.Background(), "", "raw text", "")
	require.ErrorContains(t, err, "redirect refused")

	textCh, errCh, _ := NewClient("m", base).Query(context.Background(), "", "raw text", "")
	drain(textCh)
	require.ErrorContains(t, <-errCh, "redirect refused")

	require.Empty(t, other.seen())
}

func TestKeepOnLocalServer_OtherHopsAreFollowed(t *testing.T) {
	hop := func(rawURL string) *http.Request {
		r, err := http.NewRequest(http.MethodPost, rawURL, nil)
		require.NoError(t, err)
		return r
	}
	via := func(rawURL string, n int) []*http.Request {
		out := make([]*http.Request, n)
		for i := range out {
			out[i] = hop(rawURL)
		}
		return out
	}
	require.NoError(t, keepOnLocalServer(hop("http://localhost:11434/b"), via("http://localhost:11434/a", 1)))
	require.NoError(t, keepOnLocalServer(hop("https://b.example.com/"), via("https://a.example.com/", 1)), "a remote server keeps today's behaviour")
	require.Error(t, keepOnLocalServer(hop("https://example.com/"), via("http://localhost:11434/", 1)))
	require.Error(t, keepOnLocalServer(hop("https://a.example.com/"), via("https://a.example.com/", 10)), "Go's default cap is kept")
}
