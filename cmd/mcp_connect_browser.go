package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/connectmcp"
	"watchtower/internal/connectplay"
	"watchtower/internal/connectwire"
	"watchtower/internal/db"
)

// connectServer is the server of one connect run. With --connect-browser it
// has the tools of the run's browser; when those cannot work it goes without
// them, says so to the model and tells the app, so that the run goes on in
// words. stderr gets the reason. Call done when the server has ended, before
// c closes.
func connectServer(ctx context.Context, c connectRun, pbs []connectplay.Playbook, getenv func(string) string, stderr io.Writer) (srv *connectmcp.Server, done func()) {
	if !mcpFlagConnectBrowser {
		return connectmcp.NewServer(c, pbs), func() {}
	}
	run, deps, err := connectBrowserDeps(getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "watchtower: the browser is not available: %v\n", err)
		return connectmcp.NewServer(c, pbs, connectmcp.WithoutBrowser()), tellBrowserUnavailable(ctx, c, stderr)
	}
	srv = connectmcp.NewServer(c, pbs)
	srv.MountBrowser(func(ctx context.Context, verb string, args agentbrowser.VerbArgs) (agentbrowser.Result, error) {
		return agentbrowser.Run(ctx, deps, agentbrowser.ConnectKey(run), verb, args)
	})
	return srv, func() { _ = deps.DB.Close() }
}

// connectBrowserDeps is the connect run getenv names and what its browser
// tools run on. The caller closes the database. Without a run nothing is
// read or opened.
func connectBrowserDeps(getenv func(string) string) (int64, agentbrowser.Deps, error) {
	fail := func(err error) (int64, agentbrowser.Deps, error) { return 0, agentbrowser.Deps{}, err }
	run, err := connectBrowserRun(getenv)
	if err != nil {
		return fail(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fail(fmt.Errorf("reading the working folder: %w", err))
	}
	if err := upgradeSchemaFormat(); err != nil { // mcpPreRun left it out
		return fail(err)
	}
	path, err := connectDBPath(mcpFlagDBPath)
	if err != nil {
		return fail(err)
	}
	database, err := db.Open(path)
	if err != nil {
		return fail(err)
	}
	ahead, err := database.SchemaAhead()
	if err == nil && ahead {
		err = errors.New("a newer Watchtower changed the database")
	}
	if err != nil {
		_ = database.Close()
		return fail(err)
	}
	return run, agentbrowser.Deps{
		DB: database, Dial: browserDial, Cwd: cwd, PID: os.Getpid(),
		ConnectToken: getenv(connectwire.TokenEnv),
		LoginWait:    connectwire.WaitBudget,
		InlineOnly:   true,
	}, nil
}

// connectRun is the run's connection (connectwire.Client).
type connectRun interface {
	connectmcp.Caller
	CallSent(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error)
}

// tellBrowserUnavailable sends browser_unavailable once, beside the server:
// the app's answer, late or none, does not hold it. The call is sent also
// when the client leaves at once; done ends the wait for its answer.
func tellBrowserUnavailable(ctx context.Context, c connectRun, stderr io.Writer) (done func()) {
	ctx, cancel := context.WithCancel(ctx)
	told := make(chan struct{})
	go func() {
		defer close(told)
		// Canceled is a call that was sent and whose answer nobody awaits.
		if _, err := c.CallSent(ctx, connectwire.ToolBrowserUnavailable, nil); err != nil && !errors.Is(err, context.Canceled) {
			_, _ = fmt.Fprintf(stderr, "watchtower: telling the app that the browser is not available: %v\n", err)
		}
	}()
	return func() {
		cancel()
		<-told
	}
}
