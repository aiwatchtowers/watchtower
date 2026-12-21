package sessionhost

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// P2: the host sends a secret only to a socket its own user made. Whatever
// else sits at the path is refused before a connection is opened.
func TestDialOwnSocket(t *testing.T) {
	sock := socketPath(t)
	dir := filepath.Dir(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := func(name, target string) string {
		p := filepath.Join(dir, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	toSock, relative := link("abs", sock), link("rel", filepath.Base(sock))
	uid := os.Getuid()

	for _, tc := range []struct {
		name    string
		path    string
		uid     int
		resolve bool
		ok      bool
	}{
		{name: "own socket", path: sock, uid: uid, ok: true},
		{name: "own socket, links allowed", path: sock, uid: uid, resolve: true, ok: true},
		{name: "link to own socket", path: toSock, uid: uid, resolve: true, ok: true},
		{name: "relative link to own socket", path: relative, uid: uid, resolve: true, ok: true},
		{name: "link, links refused", path: toSock, uid: uid},
		{name: "link to a regular file", path: link("tofile", file), uid: uid, resolve: true},
		{name: "link to a link", path: link("chain", toSock), uid: uid, resolve: true},
		{name: "dangling link", path: link("gone", filepath.Join(dir, "none")), uid: uid, resolve: true},
		{name: "regular file", path: file, uid: uid},
		{name: "another owner", path: sock, uid: uid + 1},
		{name: "another owner behind a link", path: toSock, uid: uid + 1, resolve: true},
		{name: "missing path", path: filepath.Join(dir, "none"), uid: uid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nc, err := dialOwnSocket(ctxT(t), tc.path, tc.uid, tc.resolve)
			if tc.ok != (err == nil) {
				t.Fatalf("dialOwnSocket = %v, want ok %v", err, tc.ok)
			}
			if tc.ok {
				_ = nc.Close()
				if c, err := ln.Accept(); err != nil {
					t.Fatal(err)
				} else {
					_ = c.Close()
				}
				return
			}
			// The first connection the listener sees is this one: the
			// refused call opened none.
			assertNextConn(t, ln, sock)
		})
	}
}

func assertNextConn(t *testing.T, ln net.Listener, sock string) {
	t.Helper()
	own, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := own.Write([]byte("own")); err != nil {
		t.Fatal(err)
	}
	_ = own.Close()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if b, _ := io.ReadAll(c); string(b) != "own" {
		t.Fatal("a refused path was dialled")
	}
}

// A peer that is gone (its socket file left behind) fails the dial, and a
// call whose time is up opens nothing.
func TestDialOwnSocketPeerGone(t *testing.T) {
	sock := socketPath(t)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ctx, cancel := context.WithCancel(ctxT(t))
	cancel()
	if _, err := dialOwnSocket(ctx, sock, os.Getuid(), false); err == nil {
		t.Fatal("dialled after its context ended")
	}
	_ = ln.Close()
	if _, err := dialOwnSocket(ctxT(t), sock, os.Getuid(), false); err == nil {
		t.Fatal("dialled a socket nobody listens on")
	}
}

// The path may be swapped between the check and the dial: whoever answers
// must be the user's own process before a byte goes out.
func TestDialOwnSocketChecksThePeer(t *testing.T) {
	sock := socketPath(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	prev := routePeerUID
	t.Cleanup(func() { routePeerUID = prev })
	for name, peer := range map[string]func(*net.UnixConn) (int, error){
		"another user": func(*net.UnixConn) (int, error) { return os.Getuid() + 1, nil },
		"unknown":      func(*net.UnixConn) (int, error) { return os.Getuid(), errors.New("unsupported") },
	} {
		t.Run(name, func(t *testing.T) {
			routePeerUID = peer
			nc, err := dialOwnSocket(ctxT(t), sock, os.Getuid(), false)
			if err == nil {
				_ = nc.Close()
				t.Fatal("connected to a peer that is not proved the user's own")
			}
			// The dial already connected, so Accept and the read end at once
			// unless the refused connection was left open; the test's own
			// deadline bounds them.
			if deadline, ok := t.Deadline(); ok {
				if err := ln.(*net.UnixListener).SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			c, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if deadline, ok := t.Deadline(); ok {
				if err := c.SetReadDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			// Read to the end: the refused connection is closed, with nothing sent.
			if b, err := io.ReadAll(c); err != nil || len(b) != 0 {
				t.Fatalf("the peer read %d bytes (%v), want a closed connection", len(b), err)
			}
		})
	}
}
