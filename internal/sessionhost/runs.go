package sessionhost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// HostRun is a live run of a session host: its process, its terminal session
// row and the workspace (LaunchReq.Scope) that row belongs to.
type HostRun struct {
	Pid   int
	Row   int64
	Scope string
}

// LiveRuns is the live runs of every workspace in the host on primary and in
// its earlier hosts (LegacySockets(primary)). It never starts a host: no
// socket file is no run there. A host that does not answer within
// legacyTimeout is an error: the caller cannot tell whose a process is.
func LiveRuns(ctx context.Context, primary string) ([]HostRun, error) {
	return liveRuns(ctx, primary, LegacySockets(primary))
}

func liveRuns(ctx context.Context, primary string, legacySockets []string) ([]HostRun, error) {
	list, err := primaryList(ctx, primary)
	if err != nil {
		return nil, fmt.Errorf("the session host at %s does not answer: %w", primary, err)
	}
	for _, socket := range legacySockets {
		earlier, err := legacyList(ctx, socket)
		if err != nil {
			return nil, err
		}
		list = append(list, earlier...)
	}
	var out []HostRun
	for _, info := range list {
		if !info.Exited {
			out = append(out, HostRun{Pid: info.Pid, Row: info.Row, Scope: info.Scope})
		}
	}
	return out, nil
}

// primaryList is the current host's whole list, nil when its socket file is
// absent. As scopeLiveRows, any other dial failure is an error, a socket
// nothing listens on included.
func primaryList(ctx context.Context, socket string) ([]SessionInfo, error) {
	if _, err := os.Stat(socket); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, legacyTimeout)
	defer cancel()
	c, err := Dial(ctx, socket)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	return c.List(ctx)
}
