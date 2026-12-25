package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/harness"
)

const maxExport = 128 << 20

var (
	// errNoSession: the CLI knows no session of the id.
	errNoSession = errors.New("opencode knows no such session")
	// errFormat: the export is JSON of another shape than the reader knows.
	errFormat = errors.New("opencode session export: unknown format")
	errExport = errors.New("opencode session export failed")
)

// exportInfo is what the reader checks of the export's info.
type exportInfo struct {
	ID       string `json:"id"`
	ParentID string `json:"parentID"`
	// What only the analytics importer reads: raw, so another shape of them
	// changes nothing for the chat.
	Agent    json.RawMessage `json:"agent"`
	Location json.RawMessage `json:"location"`
	Time     json.RawMessage `json:"time"`
}

// exportSink takes an export's messages one by one: the chat's mapper, or the
// analytics importer.
type exportSink interface {
	take(raw json.RawMessage)
	// foreign says that most messages were of a shape the sink cannot read:
	// renamed fields, not a few odd messages.
	foreign() bool
}

// export gives `opencode session export <id> --standalone` to m, under the
// reader's time and size limits. dir is the session's config folder, "" for
// none. Errors carry nothing the CLI printed.
func (r *reader) export(ctx context.Context, env harness.Env, dir, id string, m exportSink) (exportInfo, error) {
	grace := pipeGraceOf(ctx)
	ctx, cancel := r.bound(ctx, r.timeout)
	defer cancel()
	bin := within(ctx, func() string { return setup{}.binary(ctx, env) })
	if bin == "" && ctx.Err() == nil {
		return exportInfo{}, errExport
	}
	vars := within(ctx, r.login)
	if ctx.Err() != nil {
		return exportInfo{}, ctx.Err()
	}
	var info exportInfo
	err := runExport(ctx, bin, exportEnv(bin, dir, vars), id, func(out io.Reader) error {
		var err error
		info, err = decodeExport(io.LimitReader(out, r.limit), m)
		return err
	}, func(cmd *exec.Cmd) { cmd.WaitDelay = grace })
	switch {
	case err != nil:
	case info.ID != id:
		err = errExport
	case m.foreign():
		err = errFormat
	}
	return info, err
}

// within is f's answer, or the zero value once ctx ends: the login shell and
// the lock of who asked it first do not hold the caller. f goes on, under
// its own bound.
func within[T any](ctx context.Context, f func() T) (v T) {
	got := make(chan T, 1)
	go func() { got <- f() }()
	select {
	case v = <-got:
	case <-ctx.Done():
	}
	return v
}

// runExport starts the export in a process group of its own, gives its
// output to read and returns once the process is gone and its group killed.
func runExport(ctx context.Context, bin string, env []string, id string, read func(io.Reader) error, set func(*exec.Cmd)) error {
	cmd := exec.CommandContext(ctx, bin, "session", "export", id, "--standalone")
	cmd.Dir = os.TempDir() // no project's OpenCode config
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	set(cmd)
	stderr := &head{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errExport
	}
	if err := cmd.Start(); err != nil {
		return errExport
	}
	readErr := read(stdout)
	drained := make(chan struct{})
	if readErr == nil {
		// What follows the document is let out, so the CLI can exit. A child
		// that holds the pipe is cut off when Wait closes it.
		go func() { defer close(drained); _, _ = io.Copy(io.Discard, stdout) }()
	} else {
		close(drained)
		_ = killGroup(cmd)
	}
	waitErr := cmd.Wait()
	_ = killGroup(cmd) // a child it left behind goes with it
	<-drained
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(readErr, errNoSession) || (readErr != nil && stderr.has("Session not found")):
		return errNoSession
	case readErr != nil:
		return readErr
	case waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay):
		return errExport
	}
	return nil
}

// head keeps the first bytes written to it.
type head struct{ buf bytes.Buffer }

func (h *head) Write(p []byte) (int, error) {
	if room := 4096 - h.buf.Len(); room > 0 {
		h.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (h *head) has(s string) bool { return strings.Contains(h.buf.String(), s) }

// decodeExport gives m the export document message by message.
func decodeExport(r io.Reader, m exportSink) (exportInfo, error) {
	br := bufio.NewReader(r)
	if line, _ := br.Peek(len("Session not found")); string(line) == "Session not found" {
		return exportInfo{}, errNoSession
	}
	dec := json.NewDecoder(br)
	if tok, err := dec.Token(); err != nil {
		return exportInfo{}, errExport
	} else if tok != json.Delim('{') {
		return exportInfo{}, errFormat
	}
	var info exportInfo
	messages := false
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return info, errExport
		}
		switch key {
		case "info":
			if err := dec.Decode(&info); err != nil {
				return info, shapeError(err)
			}
		case "messages":
			messages = true
			if err := decodeMessages(dec, m); err != nil {
				return info, err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return info, errExport
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return info, errExport
	}
	if info.ID == "" || !messages {
		return info, errFormat
	}
	return info, nil
}

func decodeMessages(dec *json.Decoder, m exportSink) error {
	if tok, err := dec.Token(); err != nil {
		return errExport
	} else if tok != json.Delim('[') {
		return errFormat
	}
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return errExport
		}
		m.take(raw)
	}
	if _, err := dec.Token(); err != nil {
		return errExport
	}
	return nil
}

func shapeError(err error) error {
	var shape *json.UnmarshalTypeError
	if errors.As(err, &shape) {
		return errFormat
	}
	return errExport
}

// exportEnv is the environment OpenCode has in the session: the login
// shell's, as the launch evaluates it, with the session's config folder. No
// WATCHTOWER_ name is passed on: with the session's id the plugin would load
// as a second writer of the log.
func exportEnv(bin, dir string, login []string) []string {
	home, _ := os.UserHomeDir()
	vars, order := map[string]string{}, []string{}
	add := func(kvs []string) {
		for _, kv := range kvs {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" || strings.HasPrefix(k, "WATCHTOWER_") {
				continue
			}
			if _, seen := vars[k]; !seen {
				order = append(order, k)
			}
			vars[k] = v
		}
	}
	add(os.Environ())
	for _, kv := range login {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case "PWD", "OLDPWD", "SHLVL", "_":
		default:
			add([]string{kv})
		}
	}
	dirs := append([]string{filepath.Dir(bin)}, searchDirs(vars["PATH"], home)...)
	add([]string{"PATH=" + strings.Join(dirs, string(filepath.ListSeparator))})
	if dir != "" {
		add([]string{configDirEnv + "=" + dir})
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+vars[k])
	}
	return out
}

// loginEnv is the login shell's environment: a Mac app starts with a minimal
// one, and a profile can move OpenCode's data folder. It is read once per
// process; a shell that failed is asked again after loginRetry.
var loginEnv = loginEnvOf(time.Now, func() []string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return loginShellEnv(context.Background(), shell)
})

const loginRetry = 10 * time.Minute

func loginEnvOf(now func() time.Time, ask func() []string) func() []string {
	var mu sync.Mutex
	var got []string
	var failed time.Time
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		if got == nil && (failed.IsZero() || now().Sub(failed) >= loginRetry) {
			if got = ask(); got == nil {
				failed = now()
			}
		}
		return got
	}
}

const envMarker = "__watchtower_env__"

// loginShellEnv is the environment after the login shell's startup files;
// nil when the shell fails.
func loginShellEnv(ctx context.Context, shell string) []string {
	out, err := run(ctx, shell, "-l", "-c", "/bin/echo "+envMarker+"; /usr/bin/env -0")
	if err != nil {
		return nil
	}
	_, list, ok := bytes.Cut(out, []byte(envMarker+"\n"))
	if !ok {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(list), "\x00"), "\x00")
}
