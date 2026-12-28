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

	"watchtower/internal/harness/localserver"
)

const (
	localTags = `{"models":[{"name":"acme:latest","model":"acme:latest"}]}`
	localShow = `{"details":{"format":"gguf"},"model_info":{"acme.context_length":131072}}`
	localPS   = `{"models":[{"name":"acme:latest","model":"acme:latest","context_length":65536}]}`
)

func TestCheckAddress(t *testing.T) {
	for address, ok := range map[string]bool{
		"": true, DefaultBaseURL: true, "https://example.com:11434": true,
		"localhost:11434": false, "ftp://example.com": false, "http://:11434": false, "http://%zz": false,
	} {
		require.Equal(t, ok, CheckAddress(address) == nil, "%q", address)
	}
}

// noSuchModel is the real server's answer about a model it does not have.
const noSuchModel = `{"error":"model 'acme' not found"}`

// fakeOllama serves the native endpoints. Like the real server, /api/ps lists
// nothing until /api/generate has loaded the model.
type fakeOllama struct {
	tags, show, ps string
	load           string
	status         map[string]int // path -> status, 200 when absent
	noModel        bool           // /api/show has no such model
	redirectTo     string         // when set, redirectPath is redirected there
	redirectPath   string

	mu       sync.Mutex
	requests []string
	bodies   map[string]string
}

func newFakeOllama() *fakeOllama {
	return &fakeOllama{
		tags: localTags, show: localShow, ps: localPS, load: `{"done":true,"done_reason":"load"}`,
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

	if f.redirectTo != "" && r.URL.Path == f.redirectPath {
		http.Redirect(w, r, f.redirectTo, http.StatusTemporaryRedirect)
		return
	}
	if code := f.status[r.URL.Path]; code != 0 {
		http.Error(w, "boom", code)
		return
	}
	var answer string
	switch r.URL.Path {
	case "/api/tags":
		answer = f.tags
	case "/api/show":
		if f.noModel {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, noSuchModel)
			return
		}
		answer = f.show
	case "/api/generate":
		answer = f.load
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

func TestCheckLocal_LocalModelReportsContextAfterLoad(t *testing.T) {
	for _, suffix := range []string{"", "/"} {
		t.Run("base url ending in "+suffix, func(t *testing.T) {
			f := newFakeOllama()
			st, err := CheckLocal(context.Background(), f.start(t)+suffix, "acme")
			require.NoError(t, err)
			require.Equal(t, localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 65536}, st)
			require.Equal(t, []string{"GET /api/tags", "POST /api/show", "POST /api/generate", "GET /api/ps"}, f.seen())
			require.JSONEq(t, `{"model":"acme","stream":false}`, f.bodies["/api/generate"], "an empty load call")
		})
	}
}

// The chat calls add /v1 themselves, so an address that already ends in it
// serves neither them nor the check.
func TestCheckLocal_AddressEndingInV1IsNotReachable(t *testing.T) {
	for _, suffix := range []string{"/v1", "/v1/"} {
		f := newFakeOllama()
		st, err := CheckLocal(context.Background(), f.start(t)+suffix, "acme")
		require.ErrorContains(t, err, "HTTP 404")
		require.Equal(t, localserver.State{}, st)
		require.Equal(t, []string{"GET /v1/api/tags"}, f.seen())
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
			require.Equal(t, localserver.State{Reachable: true, Installed: true}, st)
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
			want := localserver.State{}
			if strings.HasPrefix(name, "show") {
				want = localserver.State{Reachable: true, Installed: true}
			}
			require.Equal(t, want, st)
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
			f.tags, f.noModel = tags, true
			st, err := CheckLocal(context.Background(), f.start(t), "acme")
			require.NoError(t, err)
			require.Equal(t, localserver.State{Reachable: true}, st)
			require.Equal(t, []string{"GET /api/tags", "POST /api/show"}, f.seen())
		})
	}
}

// otherSpellings are names under which /api/show of Ollama 0.40.26 finds the
// model that the list calls "acme:30b".
var otherSpellings = []string{
	"library/acme:30b",
	"registry.ollama.ai/library/acme:30b",
	"https://registry.ollama.ai/library/acme:30b",
	"ollama.com/library/acme:30b",
}

func TestCheckOnThisMac_ANameTheServerDoesNotList(t *testing.T) {
	remote := localserver.State{Reachable: true, Installed: true}
	for _, model := range otherSpellings {
		for name, tc := range map[string]struct {
			model, show string
			want        localserver.State
		}{
			"on this Mac":      {model, localShow, localserver.State{Reachable: true, Installed: true, OnThisMac: true}},
			"proxied":          {model, `{"model_info":{"a":1},"remote_host":"https://example.com"}`, remote},
			"proxied, no info": {model, `{"remote_model":"acme"}`, remote},
			"a cloud name":     {model + "-cloud", localShow, remote},
		} {
			t.Run(model+", "+name, func(t *testing.T) {
				f := newFakeOllama()
				f.tags, f.show = `{"models":[{"name":"acme:30b","model":"acme:30b"}]}`, tc.show
				st, err := CheckOnThisMac(context.Background(), f.start(t), tc.model)
				require.NoError(t, err)
				require.Equal(t, tc.want, st)
				require.Equal(t, []string{"GET /api/tags", "POST /api/show"}, f.seen())
				require.JSONEq(t, `{"model":"`+tc.model+`"}`, f.bodies["/api/show"])
			})
		}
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
		"http://:11434",
		"http://localhost.:11434",
		"user@localhost",
	} {
		t.Run(base, func(t *testing.T) {
			transport := &countRequests{}
			st, err := newNativeAPI(&http.Client{Transport: transport}, base).checkLocal(context.Background(), "acme")
			require.NoError(t, err)
			require.Equal(t, localserver.State{}, st)
			require.Empty(t, transport.hosts)
		})
	}
}

func TestCheckLocal_LoopbackSpellingsAreAsked(t *testing.T) {
	for base, host := range map[string]string{
		"http://[::1]:11434":          "[::1]:11434",
		"http://user@localhost:11434": "localhost:11434", // a user name, not part of the host
	} {
		t.Run(base, func(t *testing.T) {
			transport := &countRequests{}
			_, err := newNativeAPI(&http.Client{Transport: transport}, base).checkLocal(context.Background(), "acme")
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			require.Equal(t, []string{host}, transport.hosts)
		})
	}
}

func TestCheckLocal_ServerDown(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	st, err := CheckLocal(context.Background(), srv.URL, "acme")
	require.Error(t, err)
	require.Equal(t, localserver.State{}, st)
}

func TestCheckOnThisMac_OnlyAsksAboutTheModel(t *testing.T) {
	f := newFakeOllama()
	st, err := CheckOnThisMac(context.Background(), f.start(t), "acme")
	require.NoError(t, err)
	require.Equal(t, localserver.State{Reachable: true, Installed: true, OnThisMac: true}, st)
	require.Equal(t, []string{"GET /api/tags", "POST /api/show"}, f.seen())
}

func TestCheckLoaded_NeverLoadsTheModel(t *testing.T) {
	f := newFakeOllama()
	url := f.start(t)
	st, err := CheckLoaded(context.Background(), url, "acme")
	require.NoError(t, err)
	require.Equal(t, localserver.State{Reachable: true, Installed: true, OnThisMac: true}, st, "not loaded: the context size is unknown")
	require.NotContains(t, f.seen(), "POST /api/generate")

	_, err = CheckLocal(context.Background(), url, "acme")
	require.NoError(t, err)
	st, err = CheckLoaded(context.Background(), url, "acme")
	require.NoError(t, err)
	require.Equal(t, 65536, st.ContextTokens)
}

func TestLook_LeavesOutCloudModels(t *testing.T) {
	f := newFakeOllama()
	f.tags = `{"models":[{"name":"acme:latest","model":"acme:latest"},{"name":"big:cloud","model":"big:cloud"},
		{"name":"big:120b-cloud"},{"name":"proxied:latest","remote_host":"https://example.com"},
		{"name":"alias:latest","remote_model":"big"},{"name":"small:7b","model":"small:7b"}]}`
	models, _, err := Look(context.Background(), f.start(t), "")
	require.NoError(t, err)
	require.Equal(t, []string{"acme:latest", "small:7b"}, models)
}

func TestLook_AsksOnlyThisMac(t *testing.T) {
	models, _, err := Look(context.Background(), "http://192.0.2.1:11434", "")
	require.NoError(t, err)
	require.Empty(t, models)
}

func TestCheckOnThisMac_SeesAModelThatBecameACloudOne(t *testing.T) {
	for name, change := range map[string]func(*fakeOllama){
		"in tags": func(f *fakeOllama) {
			f.tags = `{"models":[{"name":"acme:latest","remote_host":"https://example.com"}]}`
		},
		"in show": func(f *fakeOllama) { f.show = `{"model_info":{"a":1},"remote_model":"acme"}` },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeOllama()
			base := f.start(t)
			st, err := CheckLocal(context.Background(), base, "acme")
			require.NoError(t, err)
			require.True(t, st.OnThisMac)

			f.mu.Lock()
			change(f)
			f.mu.Unlock()
			st, err = CheckOnThisMac(context.Background(), base, "acme")
			require.NoError(t, err)
			require.Equal(t, localserver.State{Reachable: true, Installed: true}, st)
		})
	}
}

func TestCheckOnThisMac_DoesNotFollowRedirects(t *testing.T) {
	for _, path := range []string{"/api/tags", "/api/show"} {
		other := newFakeOllama()
		f := newFakeOllama()
		f.redirectTo, f.redirectPath = other.start(t), path
		st, err := CheckOnThisMac(context.Background(), f.start(t), "acme")
		require.ErrorContains(t, err, path+" returned HTTP 307")
		require.False(t, st.OnThisMac)
		require.Empty(t, other.seen())
	}
}

func TestSameModel(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"acme:30b", "acme:30b", true},
		{"Acme:30B", "acme:30b", true},
		{"acme:30b", "ACME:30b", true},
		{"Acme", "acme:latest", true},
		{"acme:Latest", "acme", true},
		{"Example.com/Team/Acme", "example.com/team/acme:latest", true},
		{"acme:30b", "acme", false},
		{"acme:30b", "acme:3b", false},
		{"team/acme", "acme", false},
	} {
		require.Equal(t, tc.same, SameModel(tc.a, tc.b), "%q %q", tc.a, tc.b)
	}
}

// Ollama runs an installed model whatever the case its name is asked in.
func TestCheckLocal_CaseOfTheNameDoesNotMatter(t *testing.T) {
	entry := func(name, fields string) string {
		return `{"models":[{"name":"` + name + `","model":"` + name + `"` + fields + `}]}`
	}
	for _, names := range [][2]string{{"acme:30b", "Acme:30B"}, {"Acme:30B", "acme:30b"}, {"Acme:latest", "acme"}} {
		listed, asked := names[0], names[1]
		f := newFakeOllama()
		f.tags, f.ps = entry(listed, ""), entry(listed, `,"context_length":65536`)
		st, err := CheckLocal(context.Background(), f.start(t), asked)
		require.NoError(t, err)
		require.Equal(t, localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 65536}, st, asked)

		f = newFakeOllama()
		f.tags = entry(listed, `,"remote_host":"https://example.com"`)
		st, err = CheckLocal(context.Background(), f.start(t), asked)
		require.NoError(t, err)
		require.Equal(t, localserver.State{Reachable: true, Installed: true}, st, "the cloud mark of %s holds for %s", listed, asked)
	}
}

func TestCheckLocal_ModelRunningTwiceUsesTheSmallerContext(t *testing.T) {
	entry := func(size string) string { return `{"name":"acme:latest","context_length":` + size + `}` }
	for _, sizes := range [][]string{{"65536", "32768", "0"}, {"0", "32768", "65536"}} {
		f := newFakeOllama()
		f.ps = `{"models":[` + entry(sizes[0]) + `,` + entry(sizes[1]) + `,` + entry(sizes[2]) + `]}`
		st, err := CheckLocal(context.Background(), f.start(t), "acme")
		require.NoError(t, err)
		require.Equal(t, 32768, st.ContextTokens, "%v", sizes)
	}
}

func TestCheckLocal_ContextUnknownIsZero(t *testing.T) {
	want := localserver.State{Reachable: true, Installed: true, OnThisMac: true}

	t.Run("not listed as running", func(t *testing.T) {
		f := newFakeOllama()
		f.ps = `{"models":[{"name":"other:latest","context_length":4096}]}`
		st, err := CheckLocal(context.Background(), f.start(t), "acme")
		require.NoError(t, err)
		require.Equal(t, want, st)
	})
	t.Run("load answers 200 with an error", func(t *testing.T) {
		f := newFakeOllama()
		f.load = `{"error":"not enough memory"}`
		st, err := CheckLocal(context.Background(), f.start(t), "acme")
		require.ErrorContains(t, err, "/api/generate")
		require.Equal(t, want, st)
		require.NotContains(t, f.seen(), "GET /api/ps")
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

// Only a server that answers can say that it cannot load the model.
func TestCheckLocal_ServerGoneIsNoFailedLoad(t *testing.T) {
	for _, path := range []string{"/api/generate", "/api/ps"} {
		t.Run(path+" drops the connection", func(t *testing.T) {
			f := newFakeOllama()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == path {
					panic(http.ErrAbortHandler)
				}
				f.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			st, err := CheckLocal(context.Background(), srv.URL, "acme")
			require.ErrorContains(t, err, path)
			require.False(t, st.Reachable)
		})
	}
	for _, code := range []int{http.StatusFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			f := newFakeOllama()
			f.status["/api/generate"] = code
			st, err := CheckLocal(context.Background(), f.start(t), "acme")
			require.Error(t, err)
			require.False(t, st.Reachable, "the server did not try, or the model was removed")
		})
	}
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

func TestCheckLocal_NoCheckFollowsARedirect(t *testing.T) {
	for _, path := range []string{"/api/tags", "/api/show", "/api/generate", "/api/ps"} {
		t.Run(path, func(t *testing.T) {
			other := newFakeOllama()
			f := newFakeOllama()
			f.redirectTo, f.redirectPath = other.start(t), path

			st, err := CheckLocal(context.Background(), f.start(t), "acme")
			require.ErrorContains(t, err, path+" returned HTTP 307")
			require.Zero(t, st.ContextTokens)
			require.Empty(t, other.seen())
		})
	}
}

// chatCalls makes each kind of chat request and returns its error.
var chatCalls = map[string]func(ctx context.Context, base string) error{
	"Generate": func(ctx context.Context, base string) error {
		_, _, _, err := NewGenerator("m", "m", base).Generate(ctx, "", "raw text", "")
		return err
	},
	"QuerySync": func(ctx context.Context, base string) error {
		_, _, err := NewClient("m", base).QuerySync(ctx, "", "raw text", "")
		return err
	},
	"Query": func(ctx context.Context, base string) error {
		textCh, errCh, _ := NewClient("m", base).Query(ctx, "", "raw text", "")
		drain(textCh)
		return <-errCh
	},
}

// A 307 repeats the POST body, so following one would hand the prompt to
// whoever it names.
func TestChatCalls_RedirectIsRefusedOnlyWithOptions(t *testing.T) {
	for name, call := range chatCalls {
		t.Run(name, func(t *testing.T) {
			answer := okReply
			if name == "Query" {
				answer = "data: [DONE]\n"
			}
			other, got := bodyServer(t, answer)
			f := newFakeOllama()
			f.redirectTo, f.redirectPath = other, "/v1/chat/completions"
			base := f.start(t)

			err := call(localserver.WithCallOptions(context.Background(), localserver.CallOptions{}), base)
			require.ErrorContains(t, err, "redirect refused")
			require.Empty(t, *got)

			require.NoError(t, call(context.Background(), base))
			require.Contains(t, *got, "raw text", "without options the redirect is followed as before")
		})
	}
}

func TestCheckRedirect(t *testing.T) {
	withOptions := localserver.WithCallOptions(context.Background(), localserver.CallOptions{})
	const from = "http://localhost:11434/a"
	cases := map[string]struct {
		ctx     context.Context
		to      string
		hops    int
		refused bool
	}{
		"same server":              {withOptions, "http://localhost:11434/b", 1, false},
		"other host":               {withOptions, "http://example.com:11434/a", 1, true},
		"other port":               {withOptions, "http://localhost:11435/a", 1, true},
		"other scheme":             {withOptions, "https://localhost:11434/a", 1, true},
		"without options":          {context.Background(), "https://example.com/a", 1, false},
		"without options, 10 hops": {context.Background(), from, 10, true},
		"with options, 10 hops":    {withOptions, from, 10, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			first, err := http.NewRequestWithContext(tc.ctx, http.MethodPost, from, nil)
			require.NoError(t, err)
			next, err := http.NewRequestWithContext(tc.ctx, http.MethodPost, tc.to, nil)
			require.NoError(t, err)
			via := make([]*http.Request, tc.hops)
			for i := range via {
				via[i] = first
			}
			err = checkRedirect(next, via)
			require.Equal(t, tc.refused, err != nil, "err = %v", err)
		})
	}
}
