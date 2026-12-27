package chatsandbox

import (
	"path/filepath"
	"slices"
	"strings"
)

type agentSpec struct {
	env, folder string
	rels        []string
}

// agentSpecs are the files in which other coding agents and their MCP clients
// keep a sign-in or a copy of one: the reach of the folder tools of `watchtower
// mcp --read-folder`, on top of secretSpecs. They are not in the chat's list:
// its gate and sandbox decide on secretSpecs alone.
//
// folder is relative to a home and env the variable that moves it, "" for none.
// Only the sign-ins are named, because a person opens these folders for their
// skills and instructions. A rel ending in "*" is a Prefix family, one
// ending in "/" a folder, refused whole (keep the slash: without it "opencode/"
// reads as a harness name to HARNESS-03).
//
// The names come from the agents' documentation and sources. A key that a
// person wrote into another file (opencode.json, config.toml) is not known
// here.
var agentSpecs = []agentSpec{
	{"", "", []string{".claude.json*"}},
	{"CLAUDE_CONFIG_DIR", ".claude", []string{
		".credentials*", ".claude.json*", "backups/", // backups of .claude.json
	}},
	{"CODEX_HOME", ".codex", []string{
		"auth.json*", ".credentials*", // the second is the MCP servers'
	}},
	{"COPILOT_HOME", ".copilot", []string{
		"config.json*", "mcp-config.json*", "mcp-oauth-config/", "mcp-secrets/", "providers.json*",
	}},
	// The variable names the home that .gemini is in, not .gemini itself. Inside
	// sandbox-exec the CLI keeps its runtime files in .cache/.gemini instead.
	{"GEMINI_CLI_HOME", "", []string{
		".gemini/oauth_creds.json*", ".gemini/google_accounts.json*", ".gemini/gemini-credentials.json*",
		".gemini/mcp-oauth-tokens*", ".gemini/a2a-oauth-tokens*", ".gemini/.env",
		".cache/.gemini/google_accounts.json*", ".cache/.gemini/mcp-oauth-tokens*", ".cache/.gemini/a2a-oauth-tokens*",
	}},
	{"", ".gemini", []string{
		"antigravity/antigravity-oauth-token*", "antigravity/mcp_oauth_tokens*",
		"antigravity-acp/antigravity-oauth-token*", "antigravity-acp/mcp_oauth_tokens*",
		"antigravity-cli/antigravity-oauth-token*", "antigravity-cli/mcp_oauth_tokens*",
	}},
	{"XDG_CONFIG_HOME", ".config", []string{"github-copilot/", "opencode/service.json*"}},
	{"OPENCODE_CONFIG_DIR", ".config/opencode", []string{"service.json*"}},
	{"XDG_DATA_HOME", ".local/share", []string{"opencode/"}},
	{"XDG_STATE_HOME", ".local/state", []string{"opencode/service.json*"}},
}

// AgentSignIns are the sign-ins of agentSpecs under every home, as
// ExpandSecrets spells them, and under the folder that a variable of getenv
// names. A relative value names no folder and is passed over.
func AgentSignIns(homes []string, getenv func(string) string) []SecretPath {
	var out []SecretPath
	add := func(folder string, rels []string) {
		for _, rel := range rels {
			rel, prefix := strings.CutSuffix(rel, "*")
			out = append(out, SecretPath{Path: filepath.Join(folder, rel), Kind: GateDenied, Prefix: prefix})
		}
	}
	at := spellings(homes, homes)
	for _, s := range agentSpecs {
		for _, home := range at {
			add(filepath.Join(home, s.folder), s.rels)
		}
		if s.env == "" {
			continue
		}
		for _, moved := range spellings([]string{getenv(s.env)}, homes) {
			add(moved, s.rels)
		}
	}
	return out
}

// MovedAgentFolders picks from env ("NAME=value") the variables that
// AgentSignIns looks up. An agent CLI need not hand its environment to the MCP
// servers it starts, or has moved these folders for the call itself, so the
// folder tools' server gets the owner's values in its own entry.
func MovedAgentFolders(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		name, v, _ := strings.Cut(kv, "=")
		if name != "" && slices.ContainsFunc(agentSpecs, func(s agentSpec) bool { return s.env == name }) {
			out[name] = v
		}
	}
	return out
}
