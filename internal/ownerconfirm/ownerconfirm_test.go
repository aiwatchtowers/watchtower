package ownerconfirm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortSocket is a socket path under the 104-byte sun_path limit (t.TempDir
// on macOS is too long for one).
func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "oc")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, FileName)
}

// serveOnce answers one request with reply ("" never answers) and hands the
// request it read to got.
func serveOnce(t *testing.T, path, reply string, got chan<- Request) (served <-chan struct{}) {
	t.Helper()
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() { _ = l.Close(); <-done })
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		line, err := bufio.NewReader(c).ReadBytes('\n')
		if err != nil {
			return
		}
		var req Request
		_ = json.Unmarshal(line, &req)
		got <- req
		if reply != "" {
			_, _ = c.Write([]byte(reply + "\n"))
			return
		}
		_, _ = c.Read(make([]byte, 1)) // until the caller hangs up
	}()
	return done
}

// trustPeer stands in for the signature check, recording the pid it saw.
func trustPeer(t *testing.T, verdict error) *int {
	t.Helper()
	orig := VerifyPeer
	t.Cleanup(func() { VerifyPeer = orig })
	seen := new(int)
	VerifyPeer = func(_ context.Context, pid int) error {
		*seen = pid
		return verdict
	}
	return seen
}

func TestSocketPathSitsNextToTheDatabase(t *testing.T) {
	assert.Equal(t, filepath.Join("/w", "ws", FileName), SocketPath(filepath.Join("/w", "ws", "watchtower.db")))
}

func TestAskSendsTheRequestAndReadsTheDecision(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	path := shortSocket(t)
	got := make(chan Request, 1)
	serveOnce(t, path, `{"decision":"confirmed"}`, got)
	seen := trustPeer(t, nil)

	rep, err := Ask(context.Background(), path,
		Request{Verb: "approve an action", Args: []string{"actions", "approve", "5"}})
	require.NoError(t, err)
	assert.Equal(t, Confirmed, rep.Decision)
	req := <-got
	assert.Equal(t, Version, req.V)
	assert.Equal(t, []string{"actions", "approve", "5"}, req.Args)
	assert.Equal(t, os.Getpid(), *seen, "the peer is the listening process")
}

// A listener that is not the signed Watchtower app never sees the request,
// and its "confirmed" is never read.
func TestAskRefusesAPeerThatFailsTheSignatureCheck(t *testing.T) {
	path := shortSocket(t)
	got := make(chan Request, 1)
	served := serveOnce(t, path, `{"decision":"confirmed"}`, got)
	trustPeer(t, errors.New("not signed"))

	_, err := Ask(context.Background(), path, Request{Verb: "x", Args: []string{"actions", "approve", "5"}})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrUntrustedPeer), "%v", err)
	<-served // Ask hung up: the listener read all it was ever sent
	select {
	case <-got:
		t.Fatal("the request reached an untrusted listener")
	default:
	}
}

func TestAskWithoutADesktopIsErrNoDesktop(t *testing.T) {
	_, err := Ask(context.Background(), shortSocket(t), Request{Verb: "x"})
	assert.True(t, errors.Is(err, ErrNoDesktop), "%v", err)
}

// Ask gives up when its context ends (a deadline is one) while the Desktop
// has not answered: here the context ends once the request was read.
func TestAskGivesUpWhenItsContextEnds(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	path := shortSocket(t)
	got := make(chan Request, 1)
	serveOnce(t, path, "", got)
	trustPeer(t, nil)
	// A deadline far off (Ask sets it on the connection), ended early.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
	defer cancel()
	go func() { <-got; cancel() }()
	_, err := Ask(ctx, path, Request{Verb: "x"})
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrNoDesktop))
	assert.Contains(t, err.Error(), "in time")
}

// A development CLI (go test's binary is ad-hoc signed, no Team ID) refuses
// every Desktop unless the development override is set.
func TestVerifyDesktopRefusesFromADevelopmentBuild(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("codesign is macOS only")
	}
	t.Setenv(DevTrustUnsignedEnv, "")
	err := VerifyDesktop(context.Background(), os.Getpid())
	require.ErrorIs(t, err, ErrDevBuild)
	// F6: the override still checks the identifier; this test binary is not
	// com.watchtower.desktop.
	t.Setenv(DevTrustUnsignedEnv, "1")
	err = VerifyDesktop(context.Background(), os.Getpid())
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrDevBuild)
	assert.Contains(t, err.Error(), `identifier "com.watchtower.desktop"`)
}

// fakeCodesign points codesignPath at a script: `-d` prints
// TeamIdentifier=<team> on stderr, `-v` logs its argv and exits verifyExit.
// It returns the log file.
func fakeCodesign(t *testing.T, team string, verifyExit int) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	script := filepath.Join(dir, "codesign")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-d\" ]; then echo \"Identifier=x\" >&2; echo \"TeamIdentifier=" + team + "\" >&2; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" >> '" + log + "'\n" +
		"exit " + strconv.Itoa(verifyExit) + "\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))
	orig := codesignPath
	t.Cleanup(func() { codesignPath = orig })
	codesignPath = script
	return log
}

// F8: a Team-ID CLI ignores the development override — its peer must pass
// the team requirement, which carries the CLI's own team.
func TestVerifyDesktopWithATeamIgnoresTheDevOverride(t *testing.T) {
	fakeCodesign(t, "ABCDE12345", 1)
	t.Setenv(DevTrustUnsignedEnv, "1")
	require.Error(t, VerifyDesktop(context.Background(), 4242), "the failed requirement refuses despite the override")

	log := fakeCodesign(t, "ABCDE12345", 0)
	require.NoError(t, VerifyDesktop(context.Background(), 4242))
	argv, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "-v\n-R\n"+`=identifier "com.watchtower.desktop" and anchor apple generic and `+
		`certificate leaf[subject.OU] = "ABCDE12345"`+"\n4242\n", string(argv))
}

func TestTeamOfParsesTheTeamIdentifier(t *testing.T) {
	fakeCodesign(t, "ABCDE12345", 0)
	team, err := teamOf(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, "ABCDE12345", team)

	fakeCodesign(t, "not set", 0)
	team, err = teamOf(context.Background(), 1)
	require.NoError(t, err)
	assert.Empty(t, team, `"not set" is no team`)
}

// F6: a development CLI with the override checks the identifier only.
func TestVerifyDesktopDevOverrideStillChecksTheIdentifier(t *testing.T) {
	log := fakeCodesign(t, "not set", 0)
	t.Setenv(DevTrustUnsignedEnv, "1")
	require.NoError(t, VerifyDesktop(context.Background(), 7))
	argv, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Equal(t, "-v\n-R\n"+`=identifier "com.watchtower.desktop"`+"\n7\n", string(argv))

	fakeCodesign(t, "not set", 3)
	assert.Error(t, VerifyDesktop(context.Background(), 7), "a failed identifier check refuses")
}

// A codesign that has not answered when the check's context ends is cut
// short: the check refuses with ErrCheckDidNotFinish wrapping the context's
// error, never with a verdict about the peer, so the tower socket does not
// keep it and Ask does not call the Desktop an impostor.
func TestVerifyDesktopCutShortIsNotAFailedCheck(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	require.NoError(t, syscall.Mkfifo(started, 0o600))
	script := filepath.Join(dir, "codesign")
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-d\" ]; then echo \"TeamIdentifier=ABCDE12345\" >&2; exit 0; fi\n" +
		"echo up > '" + started + "'\n" +
		"exec sleep 600\n" // exec: the killed process is the sleep itself, nothing is orphaned
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))
	orig := codesignPath
	t.Cleanup(func() { codesignPath = orig })
	codesignPath = script

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if f, err := os.Open(started); err == nil { // blocks until the -v call is running
			_, _ = f.Read(make([]byte, 1)) // its echo is written: closing now cannot SIGPIPE it
			_ = f.Close()
		}
		cancel()
	}()
	err := VerifyDesktop(ctx, 4242)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCheckDidNotFinish)
	assert.ErrorIs(t, err, context.Canceled)
}

// codesign's own time limit ends the check as DeadlineExceeded, also when
// the cut call is the CLI's own `-d` (its partial output proves nothing).
func TestVerifyDesktopPastTheCodesignLimitDidNotFinish(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "codesign")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho 'code object is not signed at all' >&2\nexec sleep 600\n"), 0o700))
	origPath, origLimit := codesignPath, codesignTimeout
	t.Cleanup(func() { codesignPath, codesignTimeout = origPath, origLimit })
	codesignPath, codesignTimeout = script, 50*time.Millisecond

	err := VerifyDesktop(context.Background(), 4242)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCheckDidNotFinish)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotErrorIs(t, err, ErrDevBuild, "a cut-short -d is not an unsigned CLI")
	assert.NotContains(t, err.Error(), "does not satisfy")
}

// slowCheckServer serves Ask after a check counted as slow: it closes the
// first connection once the peer was verified (the Desktop's idle close),
// then on the second hands the request line to got (nothing when the client
// hangs up first) and confirms it. verified is closed by the test's
// VerifyPeer.
func slowCheckServer(t *testing.T, path string, verified <-chan struct{}) (got <-chan []byte) {
	t.Helper()
	orig := idleConnWindow
	t.Cleanup(func() { idleConnWindow = orig })
	idleConnWindow = -1 // every check counts as slow
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	lines := make(chan []byte, 1)
	done, quit := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(quit); _ = l.Close(); <-done })
	go func() {
		defer close(done)
		defer close(lines)
		first, err := l.Accept()
		if err != nil {
			return
		}
		select { // the client read its token: closing now cannot race it
		case <-verified:
		case <-quit: // Ask gave up before the check
			_ = first.Close()
			return
		}
		_ = first.Close()
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		line, _ := bufio.NewReader(c).ReadBytes('\n')
		if len(line) > 0 {
			lines <- line
			_, _ = c.Write([]byte(`{"decision":"confirmed"}` + "\n"))
		}
	}()
	return lines
}

// verifyOnce is a VerifyPeer that passes, records the pid and closes
// verified; run, when set, runs inside it.
func verifyOnce(t *testing.T, run func()) (verified chan struct{}, seen *int) {
	t.Helper()
	orig := VerifyPeer
	t.Cleanup(func() { VerifyPeer = orig })
	verified, seen = make(chan struct{}), new(int)
	VerifyPeer = func(_ context.Context, pid int) error {
		*seen = pid
		if run != nil {
			run()
		}
		close(verified)
		return nil
	}
	return verified, seen
}

// A check slower than the Desktop's idle limit: the Desktop has closed the
// first connection, so Ask sends the request on a second one served by the
// same process.
func TestAskAfterASlowCheckAsksOnANewConnection(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the audit token is read on macOS only")
	}
	path := shortSocket(t)
	verified, seen := verifyOnce(t, nil)
	got := slowCheckServer(t, path, verified)

	rep, err := Ask(context.Background(), path, Request{Verb: "x", Args: []string{"actions", "approve", "5"}})
	require.NoError(t, err)
	assert.Equal(t, Confirmed, rep.Decision)
	var req Request
	require.NoError(t, json.Unmarshal(<-got, &req))
	assert.Equal(t, []string{"actions", "approve", "5"}, req.Args)
	assert.Equal(t, os.Getpid(), *seen)
}

// The second connection is served by another process image under the same
// pid (a reused pid: same pid, another pid version): refused, and the
// request is never written to it.
func TestAskRefusesARedialServedByAnotherProcess(t *testing.T) {
	path := shortSocket(t)
	verified, _ := verifyOnce(t, nil)
	got := slowCheckServer(t, path, verified)
	orig := readPeerToken
	t.Cleanup(func() { readPeerToken = orig })
	calls := 0
	readPeerToken = func(net.Conn) (PeerToken, error) {
		calls++
		var tok PeerToken
		tok[20] = 42          // the pid, the same both times
		tok[28] = byte(calls) // the pid version, not
		return tok, nil
	}

	_, err := Ask(context.Background(), path, Request{Verb: "x", Args: []string{"actions", "approve", "5"}})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrUntrustedPeer)
	require.Equal(t, 2, calls, "Ask dialed again")
	assert.Nil(t, <-got, "the request reached the second process")
}

// A context that ends during the redial is the context's error, not "no
// Desktop".
func TestAskWhoseContextEndsBeforeTheRedialSaysSo(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the audit token is read on macOS only")
	}
	path := shortSocket(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verified, _ := verifyOnce(t, cancel)
	slowCheckServer(t, path, verified) // no second connection: the cleanup's close ends it

	_, err := Ask(ctx, path, Request{Verb: "x", Args: []string{"actions", "approve", "5"}})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, ErrNoDesktop)
}

// A peer whose token names no pid is refused before any check.
func TestAskRefusesAPeerWithoutAPid(t *testing.T) {
	path := shortSocket(t)
	got := make(chan Request, 1)
	served := serveOnce(t, path, `{"decision":"confirmed"}`, got)
	seen := trustPeer(t, nil)
	orig := readPeerToken
	t.Cleanup(func() { readPeerToken = orig })
	readPeerToken = func(net.Conn) (PeerToken, error) { return PeerToken{}, nil }

	_, err := Ask(context.Background(), path, Request{Verb: "x"})
	assert.ErrorIs(t, err, ErrUntrustedPeer)
	assert.Zero(t, *seen, "no check ran")
	<-served
	assert.Empty(t, got)
}

// Ask refuses when the check did not finish, without the request reaching
// the listener, and says so instead of ErrUntrustedPeer.
func TestAskWhoseSignatureCheckDidNotFinishIsNotAnUntrustedPeer(t *testing.T) {
	path := shortSocket(t)
	got := make(chan Request, 1)
	served := serveOnce(t, path, `{"decision":"confirmed"}`, got)
	cut := fmt.Errorf("%w: %w", ErrCheckDidNotFinish, context.DeadlineExceeded)
	trustPeer(t, cut) // what VerifyDesktop returns for a cut-short check, unwrapped

	_, err := Ask(context.Background(), path, Request{Verb: "x", Args: []string{"actions", "approve", "5"}})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrCheckDidNotFinish)
	assert.NotErrorIs(t, err, ErrUntrustedPeer)
	assert.NotContains(t, err.Error(), "not the signed Watchtower app")
	<-served
	select {
	case <-got:
		t.Fatal("the request was sent before the peer was checked")
	default:
	}
}

func TestVerifyDesktopFailsClosedWithoutCodesign(t *testing.T) {
	orig := codesignPath
	t.Cleanup(func() { codesignPath = orig })
	codesignPath = "/nonexistent/codesign"
	assert.Error(t, VerifyDesktop(context.Background(), os.Getpid()))
}

// A Confluence page edit's detail is the whole page: a request far above
// the old 64 KB line reaches the Desktop whole, its markup unescaped.
func TestAskSendsALargeDetailWhole(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	path := shortSocket(t)
	got := make(chan Request, 1)
	serveOnce(t, path, `{"decision":"confirmed"}`, got)
	trustPeer(t, nil)
	detail := "Args: " + strings.Repeat(`<p class="x">страница &amp; текст</p>`, 20_000)

	rep, err := Ask(context.Background(), path, Request{Verb: "approve an action", Detail: detail,
		Args: []string{"actions", "approve", "5"}})
	require.NoError(t, err)
	assert.Equal(t, Confirmed, rep.Decision)
	assert.Equal(t, detail, (<-got).Detail)

	line, err := encodeRequest(Request{Detail: "<p>&</p>"})
	require.NoError(t, err)
	assert.Contains(t, string(line), `"detail":"<p>&</p>"`, "HTML characters are not escaped")
}

// A request over the Desktop's limit is refused before anything is sent:
// the owner reads why, not a broken pipe.
func TestAskRefusesARequestOverTheLimit(t *testing.T) {
	path := shortSocket(t)
	got := make(chan Request, 1)
	// Checked after serveOnce's cleanup closed the listener and its goroutine
	// ended (cleanups run last-registered first): a request it had read would
	// be on got by then.
	t.Cleanup(func() {
		select {
		case <-got:
			t.Error("an oversized request was sent")
		default:
		}
	})
	serveOnce(t, path, `{"decision":"confirmed"}`, got)
	trustPeer(t, nil)

	_, err := Ask(context.Background(), path, Request{Verb: "x", Detail: strings.Repeat("a", MaxRequestBytes)})
	require.ErrorIs(t, err, ErrRequestTooLarge)
}

// closesEarly serves one connection that reads a few bytes, writes reply
// ("" writes nothing) and closes while the CLI is still writing.
func closesEarly(t *testing.T, path, reply string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	done := make(chan struct{})
	t.Cleanup(func() { _ = l.Close(); <-done })
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			return
		}
		_, _ = c.Read(make([]byte, 16))
		if reply != "" {
			_, _ = c.Write([]byte(reply + "\n"))
		}
		_ = c.Close()
	}()
}

// A Desktop that refuses a request mid-way (writes its denial and closes
// while the CLI still writes) is answered by that denial, not by the broken
// pipe of the write.
func TestAskReadsTheReasonOfADesktopThatClosedEarly(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	path := shortSocket(t)
	closesEarly(t, path, `{"decision":"denied","reason":"the request is too large"}`)
	trustPeer(t, nil)

	rep, err := Ask(context.Background(), path, Request{Verb: "x", Detail: strings.Repeat("a", 4<<20)})
	require.NoError(t, err)
	assert.Equal(t, Denied, rep.Decision)
	assert.Equal(t, "the request is too large", rep.Reason)
}

// After a broken write a "confirmed" is never taken (the Desktop did not
// read the request), and no answer at all is the send error with its size.
func TestAskAfterABrokenWriteFailsClosed(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	for name, reply := range map[string]string{"confirmed": `{"decision":"confirmed"}`, "no answer": ""} {
		t.Run(name, func(t *testing.T) {
			path := shortSocket(t)
			closesEarly(t, path, reply)
			trustPeer(t, nil)

			rep, err := Ask(context.Background(), path, Request{Verb: "x", Detail: strings.Repeat("a", 4<<20)})
			require.Error(t, err)
			assert.Empty(t, rep.Decision)
			assert.Contains(t, err.Error(), "sending the confirmation request (")
			assert.Contains(t, err.Error(), "closed the connection before reading it")
		})
	}
}

// A write that runs out of time (a Desktop that never reads) is a timeout,
// reported as one, and Ask returns at its deadline.
func TestAskWriteRunningOutOfTimeIsATimeout(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the peer pid is read on macOS only")
	}
	path := shortSocket(t)
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	// A deadline far off (Ask sets it on the connection), ended early.
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Hour))
	defer cancel()
	accepted := make(chan net.Conn, 1)
	go func() {
		defer close(accepted)
		if c, err := l.Accept(); err == nil {
			accepted <- c // held open, never read
		}
	}()
	t.Cleanup(func() {
		_ = l.Close() // ends an Accept still waiting
		if c, ok := <-accepted; ok {
			_ = c.Close()
		}
	})
	trustPeer(t, nil)
	trusted := VerifyPeer
	VerifyPeer = func(ctx context.Context, pid int) error {
		// Connected (an earlier cancel can fail the dial instead): the time
		// runs out with the 256 KB write blocked or about to be.
		defer cancel()
		return trusted(ctx, pid)
	}

	_, err = Ask(ctx, path, Request{Verb: "x", Detail: strings.Repeat("a", 256<<10)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no answer from Watchtower Desktop in time")
	// A write that ran out of time is not read for a denial (that would wait
	// out writeFailed's second and report a closed connection).
	assert.NotContains(t, err.Error(), "closed the connection")
}

// The limit counts the whole line, its newline included.
func TestEncodeRequestLimitIsTheWholeLine(t *testing.T) {
	empty, err := encodeRequest(Request{Detail: "a"})
	require.NoError(t, err)
	assert.Equal(t, byte('\n'), empty[len(empty)-1])
	overhead := len(empty) - 1 // bytes besides the detail's one "a"

	line, err := encodeRequest(Request{Detail: strings.Repeat("a", MaxRequestBytes-overhead)})
	require.NoError(t, err)
	assert.Len(t, line, MaxRequestBytes)

	_, err = encodeRequest(Request{Detail: strings.Repeat("a", MaxRequestBytes-overhead+1)})
	require.ErrorIs(t, err, ErrRequestTooLarge)
}

// Dual path: Swift OwnerConfirmServer.maxRequestBytes is the same 8 MiB.
func TestMaxRequestBytesMatchesTheDesktop(t *testing.T) {
	assert.Equal(t, 8<<20, MaxRequestBytes)
}

// The app and the CLI requirements name their own identifiers as well as
// the team: neither is a team-only match, and they differ, so the CLI in the
// app bundle never passes as the app (nor the app as the CLI).
func TestRequirementsNameIdentifierAndTeam(t *testing.T) {
	app, cli := appRequirement("ABCDE12345"), cliRequirement("ABCDE12345")
	assert.NotEqual(t, app, cli)
	assert.Equal(t, `identifier "com.watchtower.desktop" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`, app)
	assert.Equal(t, `identifier "watchtower" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`, cli)
	assert.Equal(t, "="+app, desktopRequirement("ABCDE12345"), "codesign's form of the same requirement")
	assert.Equal(t, `identifier "com.watchtower.desktop"`, appRequirement(""), "a development build checks the identifier only")
}
