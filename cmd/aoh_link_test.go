package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
)

// runAOH runs `aoh args…` with stdin in; it returns stdout and the error.
func runAOH(t *testing.T, in string, args ...string) (string, error) {
	t.Helper()
	return runAOHFrom(t, strings.NewReader(in), args...)
}

// runAOHFrom is runAOH reading stdin from in (a terminal, for one).
func runAOHFrom(t *testing.T, in io.Reader, args ...string) (string, error) {
	t.Helper()
	cfgPath, ws := flagConfig, flagWorkspace
	var out, errOut bytes.Buffer
	rootCmd.SetIn(in)
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&errOut)
	rootCmd.SetArgs(append([]string{"aoh", "--config", cfgPath}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	rootCmd.SetIn(nil)
	for _, c := range aohCmd.Commands() {
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) { _ = f.Value.Set(f.DefValue); f.Changed = false })
	}
	resetSetFlags(rootCmd)
	flagConfig, flagWorkspace = cfgPath, ws
	for _, name := range []string{"config", "workspace"} {
		rootCmd.PersistentFlags().Lookup(name).Changed = false
	}
	return out.String(), err
}

// aohSteps replaces `aoh link`'s service install and hub pair; it counts
// the pair runs.
func aohSteps(t *testing.T, install func(*cobra.Command, []string) error) *int {
	t.Helper()
	pairs := 0
	origInstall, origPair := aohServiceInstall, aohPhonePair
	aohServiceInstall = install
	aohPhonePair = func(*cobra.Command) error { pairs++; return nil }
	t.Cleanup(func() { aohServiceInstall, aohPhonePair = origInstall, origPair })
	return &pairs
}

// fakeAOHHub serves dir's control socket: a first connection is taken and
// closed (aoh link's wait for the hub), unless only is set; the link
// connection reads the op into reqs, writes before, and after a sas reads
// the owner's confirm into confirms and writes after.
type fakeAOHHub struct {
	reqs     chan hub.ControlRequest
	confirms chan hub.ControlRequest
}

func startFakeAOHHub(t *testing.T, dir string, probe bool, before, after []hub.ControlAnswer) *fakeAOHHub {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	l, err := net.Listen("unix", filepath.Join(dir, hub.SocketName))
	require.NoError(t, err)
	f := &fakeAOHHub{reqs: make(chan hub.ControlRequest, 1), confirms: make(chan hub.ControlRequest, 1)}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if probe {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		dec, enc := json.NewDecoder(bufio.NewReader(conn)), json.NewEncoder(conn)
		var req hub.ControlRequest
		if dec.Decode(&req) != nil {
			return
		}
		f.reqs <- req
		sas := false
		for _, a := range before {
			a.Op = req.Op
			_ = enc.Encode(a)
			sas = sas || a.Event == hub.EventAOHSAS
		}
		if !sas {
			return
		}
		if dec.Decode(&req) != nil {
			return
		}
		f.confirms <- req
		_ = enc.Encode(hub.ControlAnswer{Op: req.Op, OK: true})
		for _, a := range after {
			_ = enc.Encode(a)
		}
		var rest hub.ControlRequest
		_ = dec.Decode(&rest) // until the CLI hangs up
	}()
	t.Cleanup(func() { _ = l.Close(); <-served })
	return f
}

const fakeAOHCode = "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSYnKCkqKywtLi8w" // leak-check:allow

func aohOpening(exp time.Time) []hub.ControlAnswer {
	return []hub.ControlAnswer{
		{OK: true},
		{Event: hub.EventAOHCode, Code: fakeAOHCode, ExpiresAt: &exp},
		{Event: hub.EventAOHSAS, Code: "4827"},
	}
}

// TestAOHLinkServiceInstallRefused: service install's refusal is aoh
// link's answer word for word, and neither the pairing nor the link runs.
func TestAOHLinkServiceInstallRefused(t *testing.T) {
	f, live := serviceCLI(t, "darwin", desktopProbe())
	pairs := aohSteps(t, runServiceInstall)
	_, err := runAOH(t, "", "link")
	require.Error(t, err)
	assert.Equal(t, "This Mac has the Watchtower app, which runs the daemon itself.", err.Error())
	assert.Empty(t, f.calls)
	assert.Zero(t, *pairs, "no pairing after a refused install")
	assert.NoDirExists(t, live, "no hub dir: no link was tried")
}

// TestAOHLinkFlowEndsWithTheHint: install, pair, the code, the SAS answered
// yes, Linked, then the background AI hint as the last line; the hint's
// command is printed, never run.
func TestAOHLinkFlowEndsWithTheHint(t *testing.T) {
	dir := hubShortDir(t)
	installs := 0
	pairs := aohSteps(t, func(*cobra.Command, []string) error { installs++; return nil })
	exp := time.Now().Add(15 * time.Minute)
	h := startFakeAOHHub(t, dir, true, aohOpening(exp), []hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true}})
	out, err := runAOH(t, "y\n", "link")
	require.NoError(t, err)
	assert.Equal(t, 1, installs)
	assert.Equal(t, 1, *pairs)
	assert.Equal(t, hub.OpAOHLink, (<-h.reqs).Op)
	c := <-h.confirms
	assert.Equal(t, hub.OpAOHConfirm, c.Op)
	assert.True(t, c.Confirm)
	assert.Equal(t, "4827", c.Code, "the answer names the SAS it answers")
	// The hint keeps the code off the Mac's command line (shell history):
	// aoh accept asks for it.
	assertInOrder(t, out, fakeAOHCode, "watchtower aoh accept\n", "4827", "Linked.", aohBackgroundHint)
	assert.NotContains(t, out, "--code "+fakeAOHCode)
	assert.True(t, strings.HasSuffix(out, aohBackgroundHint+"\n"), "the hint is the last line: %q", out)
}

// TestAOHLinkInstallPrintsNoPairHint: `aoh link` runs the real service
// install (a fake systemd) and pairs the phone itself, so the install's
// "Next: watchtower hub pair" hint is not printed; `service install` alone
// still prints it (TestServiceInstallSetsUpAHeadlessLinuxHost).
func TestAOHLinkInstallPrintsNoPairHint(t *testing.T) {
	serviceCLI(t, "linux", linuxProbe())
	orig := aohLinkHubWait
	aohLinkHubWait = 0
	t.Cleanup(func() { aohLinkHubWait = orig })
	out, err := runAOH(t, "", "link")
	require.EqualError(t, err, "the hub is not running", "the install ran; no hub answers in the test")
	assert.Contains(t, out, "manager: systemd")
	assert.NotContains(t, out, "hub pair")
}

// TestAOHLinkNoPairSkipsThePairing: --no-pair goes from the install to the
// link.
func TestAOHLinkNoPairSkipsThePairing(t *testing.T) {
	dir := hubShortDir(t)
	pairs := aohSteps(t, func(*cobra.Command, []string) error { return nil })
	startFakeAOHHub(t, dir, true, aohOpening(time.Now().Add(time.Minute)), []hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true}})
	_, err := runAOH(t, "y\n", "link", "--no-pair")
	require.NoError(t, err)
	assert.Zero(t, *pairs)
}

// TestAOHLinkHubNotRunning: no hub after the install's wait is a plain line.
func TestAOHLinkHubNotRunning(t *testing.T) {
	hubShortDir(t)
	aohSteps(t, func(*cobra.Command, []string) error { return nil })
	orig := aohLinkHubWait
	aohLinkHubWait = 0
	t.Cleanup(func() { aohLinkHubWait = orig })
	_, err := runAOH(t, "", "link")
	require.EqualError(t, err, "the hub is not running")
}

// TestAOHLinkRelayRefusalShownAsIs: a relay refusal (slots full) is the
// link's own text, which carries the relay's words, unchanged; the hint is
// not printed.
func TestAOHLinkRelayRefusalShownAsIs(t *testing.T) {
	dir := hubShortDir(t)
	aohSteps(t, func(*cobra.Command, []string) error { return nil })
	const reason = "aoh/link: create the workspace's peer zone: relay: peer zone slots are full"
	startFakeAOHHub(t, dir, true, aohOpening(time.Now().Add(time.Minute)),
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, Error: hub.ErrClassFailed, Reason: reason}})
	out, err := runAOH(t, "y\n", "link")
	require.EqualError(t, err, reason)
	assert.NotContains(t, out, aohBackgroundHint)
}

// TestAOHAcceptTerminalNo: anything but y answers no, and the hub's refusal
// ends the run with its text.
func TestAOHAcceptTerminalNo(t *testing.T) {
	dir := hubShortDir(t)
	h := startFakeAOHHub(t, dir, false,
		[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, Error: hub.AOHErrRefused, Reason: "aoh/link: refused: the codes differ"}})
	out, err := runAOH(t, "n\n", "accept", "--code", fakeAOHCode)
	require.EqualError(t, err, "aoh/link: refused: the codes differ")
	req := <-h.reqs
	assert.Equal(t, hub.OpAOHAccept, req.Op)
	assert.Equal(t, fakeAOHCode, req.Code)
	assert.False(t, (<-h.confirms).Confirm)
	assert.Contains(t, out, "4827")
}

// TestAOHAcceptJSONStream: --json --stream prints the events as JSON lines
// and reads the answer as {"confirm":true}.
func TestAOHAcceptJSONStream(t *testing.T) {
	dir := hubShortDir(t)
	h := startFakeAOHHub(t, dir, false,
		[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true}})
	out, err := runAOH(t, `{"confirm":true}`+"\n", "accept", "--code", fakeAOHCode, "--json", "--stream")
	require.NoError(t, err)
	assert.True(t, (<-h.confirms).Confirm)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)
	assert.JSONEq(t, `{"event":"aoh_sas","sas":"4827"}`, lines[0])
	assert.JSONEq(t, `{"event":"aoh_done","ok":true}`, lines[1])
}

// TestAOHAcceptUsage: --code is required, --json and --stream go together,
// and the hub's refusal to start is a line of its own.
func TestAOHAcceptUsage(t *testing.T) {
	dir := hubShortDir(t)
	var ec *exitCodeError
	_, err := runAOH(t, "", "accept")
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, 2, ec.code)
	_, err = runAOH(t, "", "accept", "--code", fakeAOHCode, "--json")
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, 2, ec.code)

	_, err = runAOH(t, "", "accept", "--code", fakeAOHCode)
	require.EqualError(t, err, "the hub is not running")

	startFakeAOHHub(t, dir, false, []hub.ControlAnswer{{Error: hub.AOHErrNoRelay}}, nil)
	_, err = runAOH(t, "", "accept", "--code", fakeAOHCode)
	require.EqualError(t, err, "the hub is not on the relay, which the workspace link needs")
}

// TestAOHLinkRefusedUnderAnAgent: both verbs are the owner's.
func TestAOHLinkRefusedUnderAnAgent(t *testing.T) {
	hubShortDir(t)
	pairs := aohSteps(t, func(*cobra.Command, []string) error { t.Fatal("install under an agent"); return nil })
	t.Setenv("CLAUDECODE", "1")
	_, err := runAOH(t, "", "link")
	require.ErrorContains(t, err, "under an AI agent")
	_, err = runAOH(t, "", "accept", "--code", fakeAOHCode)
	require.ErrorContains(t, err, "under an AI agent")
	assert.Zero(t, *pairs)
}

// TestAOHAcceptCodeFromStdin: --code - reads the code as stdin's first
// line, and with no --code in a terminal the code is asked for; the answer
// carries the SAS shown.
func TestAOHAcceptCodeFromStdin(t *testing.T) {
	for _, tc := range []struct {
		name string
		tty  bool
		args []string
	}{
		{"dash", false, []string{"accept", "--code", "-"}},
		{"terminal", true, []string{"accept"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := hubShortDir(t)
			orig := stdinIsTTY
			stdinIsTTY = func() bool { return tc.tty }
			t.Cleanup(func() { stdinIsTTY = orig })
			h := startFakeAOHHub(t, dir, false,
				[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
				[]hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true}})
			out, err := runAOH(t, fakeAOHCode+"\ny\n", tc.args...)
			require.NoError(t, err)
			assert.Equal(t, fakeAOHCode, (<-h.reqs).Code)
			c := <-h.confirms
			assert.True(t, c.Confirm)
			assert.Equal(t, "4827", c.Code)
			assert.NotContains(t, out, fakeAOHCode, "the code is not echoed")
		})
	}
}

// TestAOHAcceptResume: --resume sends aoh_accept with no code (the hub
// resumes the unfinished link); it does not go with --code.
func TestAOHAcceptResume(t *testing.T) {
	dir := hubShortDir(t)
	var ec *exitCodeError
	_, err := runAOH(t, "", "accept", "--resume", "--code", fakeAOHCode)
	require.ErrorAs(t, err, &ec)
	assert.Equal(t, 2, ec.code)

	h := startFakeAOHHub(t, dir, false, []hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHDone, OK: true}}, nil)
	out, err := runAOH(t, "", "accept", "--resume")
	require.NoError(t, err)
	req := <-h.reqs
	assert.Equal(t, hub.OpAOHAccept, req.Op)
	assert.Empty(t, req.Code)
	assert.Contains(t, out, "Linked.")
}

// TestAOHAcceptWaitingForTheAOH: keys out but no ack yet is its own line
// that names --resume, and the run fails (the link is not done).
func TestAOHAcceptWaitingForTheAOH(t *testing.T) {
	dir := hubShortDir(t)
	startFakeAOHHub(t, dir, false, []hub.ControlAnswer{{OK: true},
		{Event: hub.EventAOHDone, Error: hub.AOHErrWaiting, Reason: "aoh/link: waiting for the always-on host"}}, nil)
	_, err := runAOH(t, "", "accept", "--resume")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "watchtower aoh accept --resume")
	assert.Contains(t, err.Error(), "waiting for the always-on host")
	// An AOH run that died before it said so finishes with aoh link there,
	// not with anything on this Mac.
	assert.Contains(t, err.Error(), "watchtower aoh link --no-pair")
	// Which way out depends on what that run shows: a new code (the
	// primary dropped the link) or none (it only finished).
	assert.Contains(t, err.Error(), "If it prints a new code, accept that code here")
	assert.Contains(t, err.Error(), "if it finishes without a code, run watchtower aoh accept --resume")
}

// TestAOHAcceptJSONStdoutIsJSON: with --json the code prompt at a terminal
// goes to stderr; stdout holds JSON lines only.
func TestAOHAcceptJSONStdoutIsJSON(t *testing.T) {
	dir := hubShortDir(t)
	orig := stdinIsTTY
	stdinIsTTY = func() bool { return true }
	t.Cleanup(func() { stdinIsTTY = orig })
	h := startFakeAOHHub(t, dir, false,
		[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true}})
	out, err := runAOH(t, fakeAOHCode+"\n"+`{"confirm":true}`+"\n", "accept", "--json", "--stream")
	require.NoError(t, err)
	assert.Equal(t, fakeAOHCode, (<-h.reqs).Code)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)
	for _, l := range lines {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &m), "stdout line %q is not JSON", l)
	}
}

// TestAOHAcceptNamesPhonesWithoutKey: the phones that got no workspace key
// are printed with the reason, and are in the JSON done line.
func TestAOHAcceptNamesPhonesWithoutKey(t *testing.T) {
	noKey := []link.PhoneSkip{{DeviceID: "dev-b", Name: "Phone B", Reason: link.SkipNeedsRelay}}
	dir := hubShortDir(t)
	startFakeAOHHub(t, dir, false,
		[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true, NoKey: noKey}})
	out, err := runAOH(t, "y\n", "accept", "--code", fakeAOHCode)
	require.NoError(t, err)
	assertInOrder(t, out, "Linked.", "Phone B", "needs the relay")

	dir2 := hubShortDir(t)
	startFakeAOHHub(t, dir2, false,
		[]hub.ControlAnswer{{OK: true}, {Event: hub.EventAOHSAS, Code: "4827"}},
		[]hub.ControlAnswer{{Event: hub.EventAOHDone, OK: true, NoKey: noKey}})
	out, err = runAOH(t, `{"confirm":true}`+"\n", "accept", "--code", fakeAOHCode, "--json", "--stream")
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)
	assert.JSONEq(t, `{"event":"aoh_done","ok":true,"no_key":[{"device_id":"dev-b","name":"Phone B","reason":"needs_relay"}]}`, lines[1])
}
