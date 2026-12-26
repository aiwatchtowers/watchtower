package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

type said struct {
	category providers.ErrorCategory
	err      *acpkit.RPCError
}

// messages reads testdata/failures/messages.txt.
func messages(t *testing.T) []said {
	t.Helper()
	raw, err := os.ReadFile("testdata/failures/messages.txt")
	if err != nil {
		t.Fatal(err)
	}
	var all []said
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(strings.TrimSpace(line), "\t")
		code, err := strconv.Atoi(fields[1])
		if err != nil || len(fields) != 3 {
			t.Fatalf("bad line %q: %v", line, err)
		}
		all = append(all, said{providers.ErrorCategory(fields[0]), &acpkit.RPCError{Code: code, Message: fields[2]}})
	}
	return all
}

func TestCopilotClassifyFailure(t *testing.T) {
	for _, m := range messages(t) {
		got := Module{}.ClassifyFailure(fmt.Errorf("asking: %w", m.err))
		if got.Category != m.category || got.Provider != string(ID) {
			t.Errorf("%q: %s/%s, want %s", m.err.Message, got.Provider, got.Category, m.category)
		}
		if m.category == providers.Auth && !strings.Contains(got.Error(), "Sign in to Copilot CLI") {
			t.Errorf("%q: text %q does not say what to do", m.err.Message, got.Error())
		}
	}
	if got := (Module{}).ClassifyFailure(nil); got.Category != "" || got.Cause != nil {
		t.Errorf("nil: %+v", got)
	}
	typed := providers.WithFailure("copilot", providers.Budget, errors.New("spent"))
	for name, c := range map[string]struct {
		err  error
		want providers.ErrorCategory
	}{
		"typed":     {typed, providers.Budget},
		"kit":       {providers.WithFailure("", providers.Capability, errors.New("no option")), providers.Capability},
		"cancel":    {fmt.Errorf("acp: %w", context.Canceled), providers.Cancelled},
		"deadline":  {fmt.Errorf("acp: %w", context.DeadlineExceeded), providers.Timeout},
		"spawn":     {fmt.Errorf("starting: %w", &exec.Error{Name: "copilot", Err: exec.ErrNotFound}), providers.Transport},
		"isolation": {isolationError("x"), providers.Capability},
		"other":     {errors.New("quota rate limit sign in"), providers.Unknown}, // not Copilot's words
	} {
		if got := (Module{}).ClassifyFailure(c.err); got.Category != c.want || got.Provider != string(ID) {
			t.Errorf("%s: %s/%s, want %s", name, got.Provider, got.Category, c.want)
		}
	}
}

// Offline is a transport failure, which the backfill holds. The one captured
// text is of `sessions list`; ACP's own was never seen.
func TestCopilotClassifyOffline(t *testing.T) {
	captured, err := os.ReadFile("testdata/capture-1.0.125/probe/sessions-list-remote-offline.stderr.txt")
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]providers.ErrorCategory{
		string(captured): providers.Transport,
		"error sending request for url (https://example.com/login/models)": providers.Transport,
		"connect ECONNREFUSED 127.0.0.1:9":                                 providers.Transport,
		"getaddrinfo ENOTFOUND api.example.com":                            providers.Transport,
		"dns error: failed to lookup address information":                  providers.Transport,
		"Connection reset by peer":                                         providers.Transport,
		"Network is unreachable":                                           providers.Transport,
		"proxied request failed: 401 Unauthorized":                         providers.Auth,
		"proxied request failed: 429 Too Many Requests":                    providers.RateLimit,
	} {
		for from, err := range map[string]error{
			"rpc":   &acpkit.RPCError{Code: -32603, Message: text},
			"crash": fmt.Errorf("%w; stderr: %s", acpkit.ErrCrashed, text),
		} {
			if got := (Module{}).ClassifyFailure(err); got.Category != want {
				t.Errorf("%s %q: %s, want %s", from, text, got.Category, want)
			}
		}
	}
}

func TestCopilotClassifyRateLimit(t *testing.T) {
	n := 0
	for _, m := range messages(t) {
		if m.category != providers.RateLimit {
			continue
		}
		n++
		got := Module{}.ClassifyFailure(m.err)
		if !got.ResetAt.IsZero() {
			t.Errorf("%q: an invented reset time %v", m.err.Message, got.ResetAt)
		}
	}
	if n == 0 {
		t.Fatal("no rate limit message")
	}
	// Through the real client the words of the limit reach the owner, and
	// only the owner.
	f, _ := scripted(t, map[string]string{"session/prompt": rpcError("Rate limit exceeded. Try again in 2 hours.")})
	_, err := generateOn(t, f)
	if got := failureOf(t, err); got.Category != providers.RateLimit {
		t.Errorf("category %q", got.Category)
	}
	if !strings.Contains(logredact.Full(err), "Try again in 2 hours") || strings.Contains(err.Error(), "2 hours") {
		t.Errorf("owner text %q, log text %q", logredact.Full(err), err.Error())
	}
}

func TestCopilotSignedOutNamesTokenVar(t *testing.T) {
	for name, c := range map[string]struct {
		env  []string
		want string
	}{
		"none":         {nil, ""},
		"empty":        {[]string{"GH_TOKEN=", "GITHUB_TOKENS=x"}, ""},
		"first wins":   {[]string{"GITHUB_TOKEN=x", "GH_TOKEN=x", "COPILOT_GITHUB_TOKEN=x"}, "COPILOT_GITHUB_TOKEN"},
		"second":       {[]string{"GITHUB_TOKEN=x", "GH_TOKEN=x"}, "GH_TOKEN"},
		"github token": {[]string{"GITHUB_TOKEN=x"}, "GITHUB_TOKEN"},
	} {
		if got := tokenVarHint(c.env); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	for _, v := range tokenVars {
		t.Setenv(v, "")
	}
	signedOut := &acpkit.RPCError{Code: -32000, Message: "Authentication required"}
	if got := (Module{}).ClassifyFailure(signedOut); strings.Contains(got.Error(), "TOKEN") {
		t.Errorf("text %q names a variable that is not set", got.Error())
	}
	t.Setenv("GITHUB_TOKEN", "fake-value")
	got := Module{}.ClassifyFailure(signedOut)
	if text := logredact.Full(&got); !strings.Contains(text, "GITHUB_TOKEN") || strings.Contains(text, "fake-value") {
		t.Errorf("text %q", text)
	}
}

// An error's data reaches the owner in words, bounded, without a token.
func TestCopilotErrorDataText(t *testing.T) {
	const fake = "abcdefghijklmnopqrstuvwxyz0123"
	for name, c := range map[string]struct{ data, want string }{
		"none":     {``, ""},
		"string":   {`"Try again in 2 hours."`, ": Try again in 2 hours."},
		"message":  {`{"message":"no such model"}`, ": no such model"},
		"details":  {`{"details":"over capacity"}`, ": over capacity"},
		"other":    {`{"message":{"a":1},"status":429}`, ""},
		"list":     {`[1]`, ""},
		"token":    {`"bad token ` + "gho_" + fake + ` given"`, ": bad token [redacted] given"},
		"pat":      {`{"message":"` + "github_pat_" + fake + `"}`, ": [redacted]"},
		"bearer":   {`"Authorization: Bearer ` + fake + `"`, ": Authorization: [redacted]"},
		"variable": {`"GH_TOKEN=` + fake + ` rejected"`, ": [redacted] rejected"},
	} {
		if got := dataText([]byte(c.data)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	long := strings.Repeat("я ", maxDataText/2-4) + "ghp_" + fake
	raw, _ := json.Marshal(long)
	got := dataText(raw)
	if strings.Contains(got, "ghp_") || len([]rune(got)) > maxDataText+3 {
		t.Errorf("a token at the cut or no bound: %q", got)
	}
	err := typeFailure(&acpkit.RPCError{Code: -32603, Message: "Rate limit", Data: raw}, "")
	if strings.Contains(logredact.Full(err), "ghp_") || strings.Contains(err.Error(), "ghp_") {
		t.Error("the token reached the failure")
	}
}
