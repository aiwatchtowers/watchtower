package sessionhost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"

	"watchtower/internal/platform"
)

// errNotOwnSocket refuses a registered path that is no unix socket of the
// host's own user.
var errNotOwnSocket = errors.New("not the user's own socket")

// routePeerUID is a seam for tests.
var routePeerUID = platform.PeerUID

// dialOwnSocket connects to the unix socket at path once it is proved to be
// uid's own: the bytes that follow may hold a secret, and the path came from
// a child process. resolveLink follows one symbolic link (Codex names its
// socket through one); the link and its target must both be uid's.
func dialOwnSocket(ctx context.Context, path string, uid int, resolveLink bool) (net.Conn, error) {
	info, err := lstatOwn(path, uid)
	if err != nil {
		return nil, err
	}
	if resolveLink && info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return nil, fmt.Errorf("route socket: %w", err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
		if info, err = lstatOwn(path, uid); err != nil {
			return nil, err
		}
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return nil, errNotOwnSocket
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("route socket: %w", err)
	}
	// The path may have been replaced since the check above.
	if err := checkPeer(nc, uid); err != nil {
		_ = nc.Close()
		return nil, err
	}
	return nc, nil
}

func checkPeer(nc net.Conn, uid int) error {
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		return errNotOwnSocket
	}
	peer, err := routePeerUID(uc)
	if err != nil {
		return fmt.Errorf("route socket: %w", err)
	}
	if peer != uid {
		return errNotOwnSocket
	}
	return nil
}

// lstatOwn reads path itself, never what a link there points to.
func lstatOwn(path string, uid int) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("route socket: %w", err)
	}
	if !ownedBy(info, uid) {
		return nil, errNotOwnSocket
	}
	return info, nil
}
