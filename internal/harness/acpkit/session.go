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

	conn *Conn
}

// NewSession opens a session in cwd (absolute) with the Spec's MCP servers
// and mcp; on the same name mcp wins. opts are the agent's own config
// options, id to value; one the agent does not offer is an error, and so is
// an http server for an agent that takes none. The model is set before the
// other options, because it decides which of them exist.
//
// The agent keeps a session whose options failed, and there is no way to
// drop it: after an error the caller closes the Conn.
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
	if err := c.setOptions(ctx, res.SessionId, res.ConfigOptions, opts); err != nil {
		return nil, err
	}
	return &Session{ID: string(res.SessionId), conn: c}, nil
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
// are now: a new model brings its own.
func (c *Conn) setOptions(ctx context.Context, id acp.SessionId, offered []acp.SessionConfigOption, want map[string]string) error {
	left := maps.Clone(want)
	for len(left) > 0 {
		o := nextOption(offered, left)
		if o == nil {
			return capabilityError("the agent has no option %q", slices.Sorted(maps.Keys(left)))
		}
		value := left[string(o.Id)]
		delete(left, string(o.Id))
		if !offers(o.Options, value) {
			return valueError(o, "has no value %q", value)
		}
		if string(o.CurrentValue) == value {
			continue
		}
		raw, err := c.call(ctx, acp.AgentMethodSessionSetConfigOption, acp.SetSessionConfigOptionRequest{
			ValueId: &acp.SetSessionConfigOptionValueId{SessionId: id, ConfigId: o.Id, Value: acp.SessionConfigValueId(value)},
		})
		if err != nil {
			return err
		}
		var res acp.SetSessionConfigOptionResponse
		if err := json.Unmarshal(raw, &res); err != nil || len(res.ConfigOptions) == 0 {
			return c.badAnswer(acp.AgentMethodSessionSetConfigOption, raw)
		}
		offered = res.ConfigOptions
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		o := nextOption(offered, map[string]string{name: want[name]})
		if o == nil {
			return capabilityError("the agent dropped the option %q", name)
		}
		if string(o.CurrentValue) != want[name] {
			return valueError(o, "did not take the value %q", want[name])
		}
	}
	return nil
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
