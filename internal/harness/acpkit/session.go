package acpkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	acp "github.com/coder/acp-go-sdk"

	"watchtower/internal/providers"
)

// MCPServer is one MCP server for the agent: a command it starts, or an http
// endpoint when URL is set.
type MCPServer struct {
	Name string

	Command string
	Args    []string
	Env     map[string]string

	URL     string
	Headers map[string]string
}

// Session is one conversation inside an agent process.
type Session struct {
	ID string
	// Model is the value of the agent's model option once NewSession is
	// done: the one asked for, else the agent's own default. "" when the
	// agent offers no model option.
	Model string
	// Watch, when set before a Prompt, is told of each Step of its turn, in
	// the order the agent sent them, from the goroutine of Prompt: ahead of
	// the chunks of the same update and behind all earlier ones. Prompt waits
	// for it, so it must return soon once the ctx of Prompt is over.
	Watch func(Step)

	conn *Conn
}

// NewSession opens a session in cwd (absolute) with the Spec's MCP servers
// and mcp; on the same name mcp wins. opts are the agent's own config
// options, id to value; one the agent does not offer is an error, and so is
// an http server for an agent that takes none. The model is set before the
// other options, because it decides which of them exist.
//
// When only the options failed, the session exists all the same: it comes back
// next to the error, to be deleted and for nothing else. A session/new that
// ctx cut off may have made one too, whose id nobody knows. After an error the
// caller closes the Conn.
func (c *Conn) NewSession(ctx context.Context, cwd string, mcp []MCPServer, opts map[string]string) (*Session, error) {
	servers, err := c.mcpServers(mcp)
	if err != nil {
		return nil, err
	}
	raw, err := c.call(ctx, acp.AgentMethodSessionNew, acp.NewSessionRequest{Cwd: cwd, McpServers: servers})
	if err != nil {
		return nil, err
	}
	var res acp.NewSessionResponse
	if err := json.Unmarshal(raw, &res); err != nil || res.SessionId == "" {
		return nil, c.badAnswer(acp.AgentMethodSessionNew, raw)
	}
	s := &Session{ID: string(res.SessionId), conn: c}
	offered, err := c.setOptions(ctx, res.SessionId, res.ConfigOptions, opts)
	if err != nil {
		return s, err
	}
	s.Model = currentModel(offered)
	return s, nil
}

// Delete asks the agent to forget the session and what it stored of it. An
// agent that does not advertise session/delete is not asked: that is a
// Capability error, as a refusal is an *RPCError and a lost agent ErrCrashed.
// nil says only that the agent answered yes. No Prompt of the session may run,
// and none may follow.
func (s *Session) Delete(ctx context.Context) error {
	if !s.conn.deletes {
		return capabilityError("the agent does not offer %s", acp.AgentMethodSessionDelete)
	}
	_, err := s.conn.call(ctx, acp.AgentMethodSessionDelete, acp.DeleteSessionRequest{SessionId: acp.SessionId(s.ID)})
	return err
}

func (c *Conn) mcpServers(own []MCPServer) ([]acp.McpServer, error) {
	all := slices.Clone(own)
	for _, s := range c.mcp {
		if !slices.ContainsFunc(own, func(o MCPServer) bool { return o.Name == s.Name }) {
			all = append(all, s)
		}
	}
	servers := []acp.McpServer{}
	for _, s := range all {
		c.addMCPSecrets(s)
		switch {
		case (s.URL == "") == (s.Command == ""):
			return nil, fmt.Errorf("acp: MCP server %q needs either a command or a URL", s.Name)
		case s.URL != "" && !c.http:
			return nil, capabilityError("the agent takes no http MCP servers, and %q is one", s.Name)
		case s.URL != "":
			h := acp.McpServerHttpInline{Type: "http", Name: s.Name, Url: s.URL, Headers: []acp.HttpHeader{}}
			for _, k := range slices.Sorted(maps.Keys(s.Headers)) {
				h.Headers = append(h.Headers, acp.HttpHeader{Name: k, Value: s.Headers[k]})
			}
			servers = append(servers, acp.McpServer{Http: &h})
		default:
			p := acp.McpServerStdio{Name: s.Name, Command: s.Command, Args: append([]string{}, s.Args...), Env: []acp.EnvVariable{}}
			for _, k := range slices.Sorted(maps.Keys(s.Env)) {
				p.Env = append(p.Env, acp.EnvVariable{Name: k, Value: s.Env[k]})
			}
			servers = append(servers, acp.McpServer{Stdio: &p})
		}
	}
	return servers, nil
}

// addMCPSecrets hides everything of s that can carry a credential.
func (c *Conn) addMCPSecrets(s MCPServer) {
	values := append([]string{s.URL}, s.Args...)
	values = slices.AppendSeq(values, maps.Values(s.Headers))
	for _, v := range values {
		c.secrets.addValue(v)
	}
	for name, v := range s.Env {
		c.secrets.addEnv(name + "=" + v)
	}
}

// setOptions sets want one by one. Each answer carries the options as they
// are now: a new model brings its own. It returns the last ones.
func (c *Conn) setOptions(ctx context.Context, id acp.SessionId, offered []acp.SessionConfigOption, want map[string]string) ([]acp.SessionConfigOption, error) {
	left := maps.Clone(want)
	for len(left) > 0 {
		o := nextOption(offered, left)
		if o == nil {
			return nil, capabilityError("the agent has no option %q", slices.Sorted(maps.Keys(left)))
		}
		value := left[string(o.Id)]
		delete(left, string(o.Id))
		if !offers(o.Options, value) {
			return nil, valueError(o, "has no value %q", value)
		}
		if string(o.CurrentValue) == value {
			continue
		}
		raw, err := c.call(ctx, acp.AgentMethodSessionSetConfigOption, acp.SetSessionConfigOptionRequest{
			ValueId: &acp.SetSessionConfigOptionValueId{SessionId: id, ConfigId: o.Id, Value: acp.SessionConfigValueId(value)},
		})
		if err != nil {
			return nil, err
		}
		var res acp.SetSessionConfigOptionResponse
		if err := json.Unmarshal(raw, &res); err != nil || len(res.ConfigOptions) == 0 {
			return nil, c.badAnswer(acp.AgentMethodSessionSetConfigOption, raw)
		}
		offered = res.ConfigOptions
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		o := nextOption(offered, map[string]string{name: want[name]})
		if o == nil {
			return nil, capabilityError("the agent dropped the option %q", name)
		}
		if string(o.CurrentValue) != want[name] {
			return nil, valueError(o, "did not take the value %q", want[name])
		}
	}
	return offered, nil
}

func currentModel(offered []acp.SessionConfigOption) string {
	for _, o := range offered {
		if o.Select != nil && isModel(o.Select) {
			return string(o.Select.CurrentValue)
		}
	}
	return ""
}

// nextOption is the offered option to set next: the model, else the first in
// the agent's order. nil when none of left is offered as a list of values.
func nextOption(offered []acp.SessionConfigOption, left map[string]string) *acp.SessionConfigOptionSelect {
	var next *acp.SessionConfigOptionSelect
	for _, o := range offered {
		if o.Select == nil {
			continue
		}
		if _, wanted := left[string(o.Select.Id)]; !wanted {
			continue
		}
		if isModel(o.Select) {
			return o.Select
		}
		if next == nil {
			next = o.Select
		}
	}
	return next
}

func isModel(o *acp.SessionConfigOptionSelect) bool {
	return o.Category != nil && *o.Category == acp.SessionConfigOptionCategoryModel
}

func offers(options acp.SessionConfigSelectOptions, value string) bool {
	has := func(o acp.SessionConfigSelectOption) bool { return string(o.Value) == value }
	if options.Ungrouped != nil {
		return slices.ContainsFunc(*options.Ungrouped, has)
	}
	return options.Grouped != nil && slices.ContainsFunc(*options.Grouped,
		func(g acp.SessionConfigSelectGroup) bool { return slices.ContainsFunc(g.Options, has) })
}

// valueError types a refused value: an unknown model is a model failure.
func valueError(o *acp.SessionConfigOptionSelect, format, value string) error {
	err := fmt.Errorf("the agent's option %q "+format, o.Id, value)
	if isModel(o) {
		return providers.WithFailure("", providers.Model, err)
	}
	return providers.WithFailure("", providers.Capability, err)
}

func capabilityError(format string, args ...any) error {
	return providers.WithFailure("", providers.Capability, fmt.Errorf(format, args...))
}
