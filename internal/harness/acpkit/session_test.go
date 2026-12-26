package acpkit

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/providers"
)

func TestACPKitMCPServers(t *testing.T) {
	http := MCPServer{Name: "remote", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"B": "2", "A": "1"}}
	t.Run("passed", func(t *testing.T) {
		w := newWatch(t)
		s := w.spec("ok")
		s.MCPServers = []MCPServer{{Name: "shared", Command: "/old"}, http}
		c, err := Start(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		own := []MCPServer{{Name: "shared", Command: "/new", Args: []string{"mcp"}, Env: map[string]string{"K": "v"}}}
		session, err := c.NewSession(t.Context(), "/work", own, nil)
		if err != nil {
			t.Fatal(err)
		}
		if session.ID != "s" {
			t.Errorf("session id = %q", session.ID)
		}
		line := w.until("session/new")
		for _, want := range []string{
			`"cwd":"/work"`,
			`"args":["mcp"],"command":"/new","env":[{"name":"K","value":"v"}],"name":"shared"`,
			`"headers":[{"name":"A","value":"1"},{"name":"B","value":"2"}]`,
			`"type":"http"`,
		} {
			if !strings.Contains(line, want) {
				t.Errorf("session/new %s lacks %s", line, want)
			}
		}
		if strings.Contains(line, "/old") {
			t.Errorf("the session's own server did not win: %s", line)
		}
	})
	t.Run("http not offered", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "nohttp")
		_, err := c.NewSession(t.Context(), "/", []MCPServer{http}, nil)
		wantCategory(t, err, providers.Capability)
		wantText(t, err, `"remote"`)
		_ = c.Close()
		for _, line := range w.gone() {
			if strings.Contains(line, "session/new") {
				t.Error("the session was opened without its server")
			}
		}
	})
	t.Run("neither command nor URL", func(t *testing.T) {
		w := newWatch(t)
		if _, err := start(t, w, "ok").NewSession(t.Context(), "/", []MCPServer{{Name: "empty"}}, nil); err == nil {
			t.Error("accepted")
		}
	})
}

func TestACPKitOptions(t *testing.T) {
	t.Run("the model first, then what it brings", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		opts := map[string]string{"effort": "high", "model": "big", "mode": "plan"}
		if _, err := c.NewSession(t.Context(), "/", nil, opts); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		var set []string
		for _, line := range w.gone() {
			if strings.Contains(line, "set_config_option") {
				set = append(set, line)
			}
		}
		// The agent offers mode before the model.
		if len(set) != 3 || !strings.Contains(set[0], `"big"`) || !strings.Contains(set[1], `"plan"`) || !strings.Contains(set[2], `"high"`) {
			t.Errorf("options set: %q", set)
		}
		if len(opts) != 3 {
			t.Errorf("the caller's map changed: %v", opts)
		}
	})
	t.Run("a value already current is not set again", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		if _, err := c.NewSession(t.Context(), "/", nil, map[string]string{"model": "small", "mode": "build"}); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		for _, line := range w.gone() {
			if strings.Contains(line, "set_config_option") {
				t.Errorf("sent %s", line)
			}
		}
	})
	for _, answer := range []string{"noanswer", "nulloptions", "nooptions"} {
		t.Run(answer, func(t *testing.T) {
			w := newWatch(t)
			_, err := start(t, w, answer).NewSession(t.Context(), "/", nil, map[string]string{"mode": "plan"})
			wantCategory(t, err, providers.Transport)
			wantText(t, err, "session/set_config_option")
		})
	}
	for name, tc := range map[string]struct {
		scenario string
		opts     map[string]string
		category providers.ErrorCategory
		text     []string
	}{
		"unknown option":            {"ok", map[string]string{"colour": "red"}, providers.Capability, []string{`"colour"`}},
		"option of another model":   {"ok", map[string]string{"model": "small", "effort": "high"}, providers.Capability, []string{`"effort"`}},
		"unknown value":             {"ok", map[string]string{"mode": "yolo"}, providers.Capability, []string{`"mode"`, `"yolo"`}},
		"unknown model":             {"ok", map[string]string{"model": "huge"}, providers.Model, []string{`"huge"`}},
		"option gone at the end":    {"dropsmode", map[string]string{"mode": "plan", "model": "big", "effort": "high"}, providers.Capability, []string{`"mode"`}},
		"value the agent let slide": {"stuckoptions", map[string]string{"model": "big"}, providers.Model, []string{"did not take", `"big"`}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			_, err := start(t, w, tc.scenario).NewSession(t.Context(), "/", nil, tc.opts)
			wantCategory(t, err, tc.category)
			wantText(t, err, tc.text...)
		})
	}
}

// The options as a real agent offers them: request n is answered with the
// captured answer to request n.
func TestACPKitOptionsOnCapture(t *testing.T) {
	path, err := filepath.Abs("../opencode/testdata/l0/L0-1-acp-bogus-key-auth-error.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	const model = "anthropic/claude-sonnet-5-5" // what the capture switched to
	newSession := func(t *testing.T, opts map[string]string) ([]string, error) {
		w := newWatch(t)
		s := w.spec("replay")
		s.Env = append(s.Env, acpkittest.EnvReplay+"="+path)
		c, err := Start(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_, err = c.NewSession(t.Context(), "/", nil, opts)
		_ = c.Close()
		var set []string
		for line := range w.lines {
			if strings.Contains(line, "set_config_option") {
				set = append(set, line)
			}
		}
		return set, err
	}
	t.Run("model", func(t *testing.T) {
		set, err := newSession(t, map[string]string{"model": model})
		if err != nil {
			t.Fatal(err)
		}
		if len(set) != 1 || !strings.Contains(set[0], `"value":"`+model+`"`) {
			t.Errorf("options set: %q", set)
		}
	})
	t.Run("request not in the capture", func(t *testing.T) {
		_, err := newSession(t, map[string]string{"model": model, "mode": "plan"})
		wantCategory(t, err, providers.Transport)
		wantText(t, err, "not in the capture: session/set_config_option")
	})
	t.Run("unknown model", func(t *testing.T) {
		set, err := newSession(t, map[string]string{"model": "nobody/nothing"})
		wantCategory(t, err, providers.Model)
		if len(set) != 0 {
			t.Errorf("options set: %q", set)
		}
	})
}

// The session's model is the one asked for, else the agent's own.
func TestACPKitSessionModel(t *testing.T) {
	for name, tc := range map[string]struct {
		opts map[string]string
		want string
	}{
		"the agent's default": {nil, "small"},
		"the one asked for":   {map[string]string{"model": "big"}, "big"},
		"asked for already":   {map[string]string{"model": "small"}, "small"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := start(t, newWatch(t), "ok").NewSession(t.Context(), "/", nil, tc.opts)
			if err != nil {
				t.Fatal(err)
			}
			if s.Model != tc.want {
				t.Errorf("Model = %q, want %q", s.Model, tc.want)
			}
		})
	}
}

func TestACPKitDeleteSession(t *testing.T) {
	open := func(t *testing.T, w *watch, scenario string) (*Conn, *Session) {
		t.Helper()
		c := start(t, w, scenario)
		s, err := c.NewSession(t.Context(), "/", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c, s
	}
	t.Run("asked by its id", func(t *testing.T) {
		w := newWatch(t)
		_, s := open(t, w, "deletes")
		if err := s.Delete(t.Context()); err != nil {
			t.Fatal(err)
		}
		if line := w.until("session/delete"); !strings.Contains(line, `"sessionId":"s"`) {
			t.Errorf("sent %s", line)
		}
	})
	t.Run("not advertised, not asked", func(t *testing.T) {
		w := newWatch(t)
		c, s := open(t, w, "ok")
		wantCategory(t, s.Delete(t.Context()), providers.Capability)
		_ = c.Close()
		for _, line := range w.gone() {
			if strings.Contains(line, "session/delete") {
				t.Errorf("sent %s", line)
			}
		}
	})
	t.Run("the agent answers with an error, and stays usable", func(t *testing.T) {
		w := newWatch(t)
		c, s := open(t, w, "deleteerror")
		var rpc *RPCError
		if err := s.Delete(t.Context()); !errors.As(err, &rpc) || rpc.Code != -32603 {
			t.Errorf("Delete = %v, want the agent's error", err)
		}
		if _, err := c.NewSession(t.Context(), "/", nil, nil); err != nil {
			t.Errorf("the next session: %v", err)
		}
	})
	t.Run("the agent dies of it", func(t *testing.T) {
		w := newWatch(t)
		_, s := open(t, w, "deletecrash")
		if err := s.Delete(t.Context()); !errors.Is(err, ErrCrashed) {
			t.Errorf("Delete = %v, want ErrCrashed", err)
		}
		w.gone()
	})
}

// Alive tells a caller that keeps a Conn between turns when to replace it.
func TestACPKitAlive(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "deletecrash")
	s, err := c.NewSession(t.Context(), "/", nil, nil)
	if err != nil || !c.Alive() {
		t.Fatalf("NewSession: %v, alive %v", err, c.Alive())
	}
	_ = s.Delete(t.Context()) // the agent dies of it
	if c.Alive() {
		t.Error("alive after its agent died")
	}
	closed := start(t, newWatch(t), "ok")
	_ = closed.Close()
	if closed.Alive() {
		t.Error("alive after Close")
	}
}
