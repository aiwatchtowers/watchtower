package browserwire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/connectwire"
)

// goldenFixtures are the structs whose lines testdata/<name>.jsonl pins;
// the Swift BrowserWire decodes and re-encodes the same files (Task 3).
var goldenFixtures = map[string]any{
	"hello": Hello{V: Version, Key: "session:42", Cwd: "/w/app", PID: 4242},
	"hello_connect": Hello{
		V: Version, Key: "connect:7", Cwd: "/w/app", PID: 4242, Token: "tok-ZZ",
	},
	"hello_reply_error": HelloReply{OK: false, Error: &Error{
		Code: CodeUnknownKey, Message: "session 42 is not live",
	}},
	"request_open": Request{ID: 1, Cmd: CmdOpen, Args: json.RawMessage(`{"url":"https://example.com/docs"}`)},
	"response_ok": Response{ID: 1, Result: json.RawMessage(
		`{"title":"Example Domain","url":"https://example.com/docs"}`)},
	"response_error": Response{ID: 2, Error: &Error{
		Code: CodeOutsideGrant, Message: "example.net is outside the grant",
	}},
	"response_not_run": Response{ID: 3, Error: &Error{
		Code: CodeTimeout, Message: "earlier commands took too long; this one did not run", NotRun: true,
	}},
}

func TestBrowserWire_GoldenLines(t *testing.T) {
	for name, v := range goldenFixtures {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
			require.NoError(t, err)
			got, err := json.Marshal(v)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(got)+"\n")
		})
	}
	files, err := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	require.NoError(t, err)
	assert.Len(t, files, len(goldenFixtures), "every golden file has its fixture")
}

// A connect run's hello: the only one with a token.
func TestBrowserWire_ConnectHelloLine(t *testing.T) {
	got, err := json.Marshal(Hello{V: Version, Key: "connect:7", Cwd: "/w/app", PID: 4242, Token: "tok-ZZ"})
	require.NoError(t, err)
	assert.Equal(t, `{"cwd":"/w/app","key":"connect:7","pid":4242,"token":"tok-ZZ","v":2}`, string(got))
}

// The golden lines keep their keys in sorted order, so the Swift side can
// re-encode them byte for byte with JSONEncoder's .sortedKeys.
func TestBrowserWire_GoldenKeysSorted(t *testing.T) {
	for name := range goldenFixtures {
		b, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(b, &m))
		sorted, err := json.Marshal(m) // a Go map marshals with sorted keys
		require.NoError(t, err)
		assert.Equal(t, string(b), string(sorted)+"\n", name)
	}
}

func TestBrowserWire_DeadlineIsBudgetPlus5s(t *testing.T) {
	assert.Equal(t, 30*time.Second, Budget(CmdOpen))
	assert.Equal(t, 15*time.Second, Budget(CmdAct))
	for _, c := range []string{CmdRead, CmdEval, CmdScreenshot, CmdStatus, "unknown"} {
		assert.Equal(t, 15*time.Second, Budget(c), c)
	}
	assert.Equal(t, 60*time.Second, WheelWait)
	for cmd, want := range map[string]time.Duration{
		// These wait for the wheel first (spec §8).
		CmdOpen: 95 * time.Second, CmdAct: 80 * time.Second, CmdLoginOpen: 80 * time.Second,
		CmdEnsure: 20 * time.Second, CmdInstallGrant: 20 * time.Second, CmdRead: 20 * time.Second,
		// The owner is asked first, up to EvalWait (the eval question).
		CmdEval:       110 * time.Second,
		CmdScreenshot: 20 * time.Second, CmdLoginState: 20 * time.Second,
		CmdCookies: 20 * time.Second, CmdStatus: 20 * time.Second,
	} {
		for _, key := range []string{"session:7", "chat:12"} {
			assert.Equal(t, want, callTimeout(key, cmd), "%s %s", key, cmd)
		}
	}
}

// A tool call of a connect run ends at connectwire.CallTimeout, so a connect
// key waits for the wheel ConnectWheelWait only: every command its browser
// tools send has its answer, or its timeout, before that.
func TestBrowserWire_ConnectCommandsFitTheToolCall(t *testing.T) {
	assert.Equal(t, 10*time.Second, ConnectWheelWait)
	for cmd, want := range map[string]time.Duration{
		CmdOpen: 45 * time.Second, CmdAct: 30 * time.Second, CmdLoginOpen: 30 * time.Second,
		CmdEnsure: 20 * time.Second, CmdInstallGrant: 20 * time.Second, CmdRead: 20 * time.Second,
		CmdLoginState: 20 * time.Second, CmdCookies: 20 * time.Second, CmdStatus: 20 * time.Second,
	} {
		got := callTimeout("connect:7", cmd)
		assert.Equal(t, want, got, cmd)
		assert.Less(t, got, connectwire.CallTimeout, cmd)
	}
}

// The Desktop must stop waiting for the wheel of a connect run when Go says
// so: testdata/waits.json pins the time for both sides.
func TestBrowserWire_ConnectWheelWaitIsTheFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "waits.json"))
	require.NoError(t, err)
	var waits struct {
		ConnectWheelWaitSeconds int `json:"connect_wheel_wait_seconds"`
	}
	require.NoError(t, json.Unmarshal(raw, &waits))
	assert.Equal(t, ConnectWheelWait, time.Duration(waits.ConnectWheelWaitSeconds)*time.Second)
}

// The owner's time to answer an eval question, as testdata/waits.json pins
// it for both sides (the Swift BrowserWireGoldenTests read the same file).
func TestBrowserWire_EvalWaitIsTheFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "waits.json"))
	require.NoError(t, err)
	var waits struct {
		EvalWaitSeconds int `json:"eval_wait_seconds"`
	}
	require.NoError(t, json.Unmarshal(raw, &waits))
	assert.Equal(t, 90, waits.EvalWaitSeconds)
	assert.Equal(t, time.Duration(waits.EvalWaitSeconds)*time.Second, EvalWait)
}

func TestBrowserWire_Paths(t *testing.T) {
	db := filepath.Join("/w", "ws", "watchtower.db")
	assert.Equal(t, filepath.Join("/w", "ws", "browser.sock"), SocketPath(db))
	assert.Equal(t, filepath.Join("/w", "ws", "browser", "grant-7"), GrantDir(db, 7))
}

func TestBrowserWire_ErrorMessage(t *testing.T) {
	assert.Equal(t, "closed: "+MsgClosed, (&Error{Code: CodeClosed, Message: MsgClosed}).Error())
	assert.Equal(t, "failed", (&Error{Code: CodeFailed}).Error())
}

// An eval waits for the owner's answer on the Desktop (EvalWait). A Desktop of
// version 1 runs it with no question, and a command of version 1 gives up after
// its old budget while the question is still open: both ends refuse the other's
// hello instead (the Desktop compares V for equality), so the version that brought
// the question is 2.
func TestBrowserWire_VersionOfTheEvalQuestion(t *testing.T) {
	assert.Equal(t, 2, Version)
	golden, err := os.ReadFile(filepath.Join("testdata", "hello.jsonl"))
	require.NoError(t, err)
	var hello Hello
	require.NoError(t, json.Unmarshal(golden, &hello))
	assert.Equal(t, Version, hello.V)
}
