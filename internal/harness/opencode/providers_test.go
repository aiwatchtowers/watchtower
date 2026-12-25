package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

const (
	// literalKey stands for a key written in the owner's file. It has no shape
	// of a key, so only the field it is in can give it away.
	literalKey = "marker-literal-value"
	// shapedKey is one that has it.
	shapedKey = "k9markerA7markerB3markerC5"
	keyVar    = "ACME_LLM_KEY"
)

// ownerFile writes a file of the owner's global OpenCode config, in the test's
// HOME.
func ownerFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), ".config", "opencode", name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func ownerHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(configDirEnv, "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv(keyVar, "placeholder")
}

// native is a config whose provider "acme" has these members.
func native(members string) string { return `{"providers":{"acme":{` + members + `}}}` }

// copied is what is copied of the owner's files, as one text.
func copied(t *testing.T) (string, ownerProviders) {
	t.Helper()
	p, err := readOwnerProviders(os.Environ())
	require.NoError(t, err)
	text := ""
	for _, d := range p.docs {
		require.True(t, json.Valid(d.cfg.raw()))
		text += string(d.cfg.raw())
	}
	return text, p
}

// configFiles are the files of the private folder that a call with argv had.
func configFiles(t *testing.T, bin, argv string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, kv := range opencodetest.EnvironOf(t, bin, argv) {
		dir, ok := strings.CutPrefix(kv, configDirEnv+"=")
		if !ok {
			continue
		}
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, e := range entries {
			info, err := e.Info()
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o600), info.Mode())
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			require.NoError(t, err)
			files[e.Name()] = string(raw)
		}
	}
	return files
}

func TestOpenCodeProviders_CopiesDefinitionsWithReferences(t *testing.T) {
	ownerHome(t)
	key := ownerFile(t, "key.txt", literalKey)
	ownerFile(t, configName, `{"model":"acme/large","mcp":{"x":{"command":["`+literalKey+`"]}},"plugin":["evil"],"agents":{"a":{}},
"provider":{"old":{"npm":"@ai-sdk/openai-compatible","name":"`+shapedKey+`","api":"https://llm.example.com/v1","env":["`+keyVar+`"],
 "whitelist":["a"],"options":{"apiKey":"{env:`+keyVar+`}","headers":{"X-Key":"{file:./key.txt}"},"setCacheKey":true,"timeout":false},
 "models":{"@cf/big:7b":{"name":"Big","tool_call":true,"limit":{"context":1000,"output":10},"cost":{"input":0.5},"modalities":{"input":["text"]},
  "variants":{"high":{"reasoningEffort":"high","disabled":false}}}}}}}`)
	ownerFile(t, "opencode.jsonc", `{ // native
"providers":{"new":{"package":"@opencode/ai/providers/openai-compatible","futureFlag":true,"name":null,
 "settings":{"baseURL":"https://{env:`+keyVar+`}.example.com/v1","apiKey":"{file:~/.config/opencode/key.txt}","region":"eu-west-1","apiVersion":"",
  "tls":{"key":"{file:`+key+`}"},"include":["reasoning.encrypted_content"]},
 "headers":{"Authorization":"Bearer {env:`+keyVar+`}","anthropic-version":"2023-06-01","HTTP-Referer":"https://example.com/"},"body":{"store":false,"service_tier":"auto"},
 "discovery":{"format":"openai","path":"/models"},"compatibility":{"reasoningField":"reasoning_content"},
 "models":{"m":{"modelID":"m-1","capabilities":{"tools":true,"reasoning":{"effort":["low"],"budget":{"max":3}}},"cost":[{"tier":{"type":"context","size":5},"input":1}],
  "package":"@ai-sdk/openai","variants":[{"id":"hi","settings":{"thinking":{"type":"enabled","budgetTokens":10}},"headers":{"x-y":"{env:`+keyVar+`}"}}]}},}},}`)

	_, p := copied(t)
	assert.Empty(t, p.refused)
	assert.Equal(t, []string{keyVar}, p.keyEnv)
	require.Len(t, p.docs, 2)
	assert.JSONEq(t, `{"provider":{"old":{"npm":"@ai-sdk/openai-compatible","api":"https://llm.example.com/v1","env":["`+keyVar+`"],
"options":{"apiKey":"{env:`+keyVar+`}","headers":{"X-Key":"{file:`+key+`}"},"setCacheKey":true,"timeout":false},
"models":{"@cf/big:7b":{"tool_call":true,"limit":{"context":1000,"output":10},"cost":{"input":0.5},"modalities":{"input":["text"]},
"variants":{"high":{"reasoningEffort":"high","disabled":false}}}}}}}`, string(p.docs[0].cfg.raw()))
	assert.Equal(t, "opencode.jsonc", p.docs[1].name)
	assert.JSONEq(t, `{"providers":{"new":{"package":"@opencode/ai/providers/openai-compatible",
"settings":{"baseURL":"https://{env:`+keyVar+`}.example.com/v1","apiKey":"{file:~/.config/opencode/key.txt}","region":"eu-west-1","apiVersion":"",
"tls":{"key":"{file:`+key+`}"},"include":["reasoning.encrypted_content"]},
"headers":{"Authorization":"Bearer {env:`+keyVar+`}","anthropic-version":"2023-06-01","HTTP-Referer":"https://example.com/"},"body":{"store":false,"service_tier":"auto"},
"discovery":{"format":"openai","path":"/models"},"compatibility":{"reasoningField":"reasoning_content"},
"models":{"m":{"modelID":"m-1","capabilities":{"tools":true,"reasoning":{"effort":["low"],"budget":{"max":3}}},"cost":[{"tier":{"type":"context","size":5},"input":1}],
"package":"@ai-sdk/openai","variants":[{"id":"hi","settings":{"thinking":{"type":"enabled","budgetTokens":10}},"headers":{"x-y":"{env:`+keyVar+`}"}}]}}}}}`, string(p.docs[1].cfg.raw()))
}

// Wherever a key is written, the provider is not copied, the error for its
// model names the provider and never the key, and the other provider stays.
func TestOpenCodeProviders_RefusesWhatCanBeAKey(t *testing.T) {
	const good = `"good":{"settings":{"baseURL":"http://127.0.0.1:1234/v1"}}`
	k := `"` + literalKey + `"`
	for name, members := range map[string]string{
		"apiKey":                  `"settings":{"apiKey":` + k + `}`,
		"apiKey, v1":              `"options":{"apiKey":` + k + `}`,
		"a number":                `"settings":{"apiKey":12345678}`,
		"unknown setting":         `"settings":{"foo":` + k + `}`,
		"nested setting":          `"settings":{"a":{"b":[{"c":` + k + `}]}}`,
		"behind a reference":      `"settings":{"apiKey":"{env:` + keyVar + `}` + literalKey + `"}`,
		"tls":                     `"settings":{"tls":{"passphrase":` + k + `}}`,
		"header":                  `"headers":{"X-Api":` + k + `}`,
		"authorization":           `"headers":{"Authorization":"Bearer ` + literalKey + `"}`,
		"header of the options":   `"options":{"headers":{"X-Api":` + k + `}}`,
		"known header, a key":     `"headers":{"X-Title":"` + shapedKey + `"}`,
		"header name":             `"headers":{"` + shapedKey + `":"{env:` + keyVar + `}"}`,
		"body":                    `"body":{"token":` + k + `}`,
		"known setting, a key":    `"settings":{"region":"` + shapedKey + `"}`,
		"setting name":            `"settings":{"` + shapedKey + `":true}`,
		"model settings":          `"models":{"m":{"settings":{"apiKey":` + k + `}}}`,
		"model options":           `"models":{"m":{"options":{"apiKey":` + k + `}}}`,
		"model headers":           `"models":{"m":{"headers":{"X-Api":` + k + `}}}`,
		"model body":              `"models":{"m":{"body":{"key":` + k + `}}}`,
		"model name":              `"models":{"` + shapedKey + `":{}}`,
		"variant, v1":             `"models":{"m":{"variants":{"high":{"apiKey":` + k + `}}}}`,
		"variant, native":         `"models":{"m":{"variants":[{"id":"high","settings":{"apiKey":` + k + `}}]}}`,
		"variant headers":         `"models":{"m":{"variants":[{"id":"high","headers":{"x":` + k + `}}]}}`,
		"URL user":                `"settings":{"baseURL":"https://u:` + literalKey + `@example.com/v1"}`,
		"URL user, encoded":       `"api":"https://` + literalKey + `%40@example.com/v1"`,
		"URL query":               `"settings":{"baseURL":"https://example.com/v1?key=` + literalKey + `"}`,
		"URL fragment":            `"settings":{"baseURL":"https://example.com/v1#` + literalKey + `"}`,
		"URL path":                `"settings":{"baseURL":"https://example.com/` + shapedKey + `/v1"}`,
		"URL reference as a user": `"settings":{"baseURL":"https://{env:` + keyVar + `}@example.com/v1"}`,
		"other scheme":            `"settings":{"baseURL":"file:///x"}`,
		"unknown field":           `"apiToken":` + k,
		"unknown field, deep":     `"extra":{"a":[` + k + `]}`,
		"unknown model field":     `"models":{"m":{"extra":` + k + `}}`,
		"limits":                  `"models":{"m":{"limit":{"key":` + k + `}}}`,
		"env is a key":            `"env":["` + shapedKey + `"]`,
		"reference is a key":      `"settings":{"apiKey":"{env:` + shapedKey + `}"}`,
		"canonical":               `"canonical":"` + shapedKey + `"`,
		"identity":                `"identity":"corp"`,
		"wrong form":              `"settings":` + k,
		"package":                 `"package":"` + literalKey + `"`,
		"package file":            `"package":"file:///opt/provider.js"`,
		"package path":            `"npm":"/opt/provider.js"`,
		"package, other scope":    `"npm":"@acme/opencode-provider"`,
		"package version":         `"npm":"@ai-sdk/openai@1.0.0"`,
		"package of a model":      `"models":{"m":{"provider":{"npm":"evil"}}}`,
		"brace in a path":         `"settings":{"apiKey":"{file:a\\b}"}`,
	} {
		t.Run(name, func(t *testing.T) {
			ownerHome(t)
			ownerFile(t, configName, `{"providers":{"acme":{`+members+`},`+good+`}}`)
			text, p := copied(t)
			assert.JSONEq(t, `{"providers":{`+good+`}}`, text)
			err := p.refusalOf("acme/m")
			require.Error(t, err)
			assert.Equal(t, providers.Model, failureOf(t, err).Category)
			full := logredact.Full(err)
			assert.Contains(t, full, `"acme"`)
			for _, secret := range []string{literalKey, shapedKey, "12345678"} {
				assert.NotContains(t, full, secret)
			}
			assert.NoError(t, p.refusalOf("good/m"))
		})
	}
	t.Run("the id is a key", func(t *testing.T) {
		ownerHome(t)
		ownerFile(t, configName, `{"providers":{"`+shapedKey+`":{},`+good+`}}`)
		text, p := copied(t)
		assert.NotContains(t, text, shapedKey)
		assert.NotContains(t, logredact.Full(p.refusalOf(shapedKey+"/m")), shapedKey)
	})
}

// A reference that OpenCode would take for an empty text is told of before the
// call, and by name only.
func TestOpenCodeProviders_References(t *testing.T) {
	for name, tc := range map[string]struct {
		ref, say string
		category providers.ErrorCategory
	}{
		"unset":             {"{env:ACME_UNSET}", "ACME_UNSET", providers.Auth},
		"breaks the JSON":   {"{env:ACME_QUOTED}", "ACME_QUOTED", providers.Auth},
		"no file":           {"{file:gone.txt}", "names a file for the key", providers.Auth},
		"a folder":          {"{file:.}", "names a file for the key", providers.Auth},
		"PATH":              {"{env:PATH}", "PATH", providers.Model},
		"home":              {"{env:HOME}", "HOME", providers.Model},
		"loader":            {"{env:DYLD_INSERT_LIBRARIES}", "DYLD_", providers.Model},
		"linker":            {"{env:LD_PRELOAD}", "LD_", providers.Model},
		"node":              {"{env:NODE_OPTIONS}", "NODE_OPTIONS", providers.Model},
		"OpenCode's":        {"{env:OPENCODE_CONFIG}", "OPENCODE_CONFIG", providers.Model},
		"ours":              {"{env:WATCHTOWER_SESSION_ID}", "WATCHTOWER_SESSION_ID", providers.Model},
		"another sign-in":   {"{env:CLAUDE_CODE_OAUTH_TOKEN}", "CLAUDE_CODE_OAUTH_TOKEN", providers.Model},
		"not a name":        {"{env:A-B}", "no name of an environment variable", providers.Model},
		"another's API key": {"{env:ANTHROPIC_API_KEY}", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			ownerHome(t)
			t.Setenv("ACME_QUOTED", literalKey+`"`)
			t.Setenv("ANTHROPIC_API_KEY", literalKey)
			t.Setenv("OPENCODE_CONFIG", literalKey)
			ownerFile(t, configName, native(`"settings":{"apiKey":"`+tc.ref+`"}`))
			text, p := copied(t)
			assert.NotContains(t, text, literalKey)
			err := p.refusalOf("acme/m")
			if tc.category == "" {
				require.NoError(t, err)
				assert.Contains(t, text, tc.ref)
				return
			}
			assert.Empty(t, text)
			assert.Equal(t, tc.category, failureOf(t, err).Category)
			assert.Contains(t, logredact.Full(err), tc.say)
			assert.NotContains(t, logredact.Full(err), literalKey)
		})
	}
	t.Run("a reserved name in env", func(t *testing.T) {
		ownerHome(t)
		ownerFile(t, configName, native(`"env":["NODE_OPTIONS"]`))
		_, p := copied(t)
		assert.Contains(t, logredact.Full(p.refusalOf("acme/m")), "NODE_OPTIONS")
	})
}

// Both forms of one provider are copied as they are, and OpenCode joins them
// by its rule (the native one wins); a key in one refuses the provider in all.
func TestOpenCodeProviders_OneIDInMorePlaces(t *testing.T) {
	const v1 = `"provider":{"acme":{"api":"https://old.example.com"}}`
	const v2 = `"providers":{"acme":{"settings":{"baseURL":"https://new.example.com"}}}`
	ownerHome(t)
	ownerFile(t, configName, `{`+v1+`,`+v2+`}`)
	text, _ := copied(t)
	assert.JSONEq(t, `{`+v1+`,`+v2+`}`, text)

	key := `"provider":{"acme":{"options":{"apiKey":"` + literalKey + `"}}}`
	ownerFile(t, configName, `{`+v2+`,`+key+`}`)
	text, p := copied(t)
	assert.Empty(t, text)
	require.Error(t, p.refusalOf("acme/m"))

	ownerFile(t, configName, `{`+v2+`}`)
	ownerFile(t, "opencode.jsonc", `{`+key+`}`)
	text, p = copied(t)
	assert.Empty(t, text)
	require.Error(t, p.refusalOf("acme/m"))

	// OpenCode 2 has two ids of OpenCode 1 under another.
	ownerFile(t, configName, `{}`)
	ownerFile(t, "opencode.jsonc", strings.ReplaceAll(`{`+key+`}`, "acme", "google-vertex-anthropic"))
	_, p = copied(t)
	require.Error(t, p.refusalOf("google-vertex/m"))
	require.Error(t, p.refusalOf("google-vertex-anthropic/m"))
}

// A file that cannot be read whole starts nothing: it can define the provider
// of the call. The error has the file and the place, nothing of its text.
func TestOpenCodeProviders_FileThatCannotBeRead(t *testing.T) {
	big := `{"x":"` + strings.Repeat("a", maxOwnerConfig) + `"}`
	for name, tc := range map[string]struct {
		file string
		make func(t *testing.T, path string)
		say  string
	}{
		"broken JSON":     {configName, func(t *testing.T, p string) { put(t, p, "{\n\"providers\": "+literalKey) }, "is not valid JSON at line 2"},
		"broken JSONC":    {"opencode.jsonc", func(t *testing.T, p string) { put(t, p, `{} /* `+literalKey) }, "is not valid JSON at line 1"},
		"no object":       {configName, func(t *testing.T, p string) { put(t, p, `["`+literalKey+`"]`) }, "is not valid JSON"},
		"no provider map": {configName, func(t *testing.T, p string) { put(t, p, `{"providers":["`+literalKey+`"]}`) }, "a list of providers"},
		"too large":       {configName, func(t *testing.T, p string) { put(t, p, big) }, "too large"},
		"a folder":        {configName, func(t *testing.T, p string) { require.NoError(t, os.Mkdir(p, 0o700)) }, "not a file"},
		"a pipe":          {configName, func(t *testing.T, p string) { require.NoError(t, syscall.Mkfifo(p, 0o600)) }, "not a file"},
		"a dead link":     {configName, func(t *testing.T, p string) { require.NoError(t, os.Symlink("/nowhere/x", p)) }, "points nowhere"},
		"not readable": {configName, func(t *testing.T, p string) {
			if os.Getuid() == 0 {
				t.Skip("root reads everything")
			}
			put(t, p, "{}")
			require.NoError(t, os.Chmod(p, 0))
		}, "permission denied"},
	} {
		t.Run(name, func(t *testing.T) {
			f := scripted(t, nil)
			path := ownerFile(t, tc.file, "")
			require.NoError(t, os.Remove(path))
			tc.make(t, path)
			calls := ledger(t)
			_, _, err := generateWith(t, f, paidModel)
			assert.Equal(t, providers.Capability, failureOf(t, err).Category)
			assert.Contains(t, logredact.Full(err), tc.say)
			assert.Contains(t, logredact.Full(err), "~/.config/opencode/"+tc.file)
			assert.NotContains(t, logredact.Full(err), literalKey)
			assert.Empty(t, opencodetest.Calls(t, f.bin), "nothing was started")
			assert.Empty(t, calls())
			_, err = Models(t.Context(), f.env)
			require.Error(t, err)
		})
	}
	t.Run("a link to a file", func(t *testing.T) {
		ownerHome(t)
		target := filepath.Join(t.TempDir(), "dotfiles.json")
		put(t, target, native(`"settings":{"apiKey":"{file:key}"}`))
		key := ownerFile(t, "key", literalKey)
		require.NoError(t, os.Symlink(target, filepath.Join(filepath.Dir(key), configName)))
		text, _ := copied(t)
		assert.Contains(t, text, "{file:"+key+"}", "relative to the config folder, as OpenCode reads it")
	})
}

func TestOpenCodeProviders_FileReplacedWhileRead(t *testing.T) {
	ownerHome(t)
	path := ownerFile(t, configName, native(`"api":"https://old.example.com"`))
	reads := 0
	swap := func(times int) {
		reads = 0
		was := readOwnerConfig
		readOwnerConfig = func(p string) ([]byte, error) {
			data, err := readOwnerFile(p)
			if p == path {
				if reads++; reads <= times {
					next := filepath.Join(filepath.Dir(path), "next")
					put(t, next, native(fmt.Sprintf(`"api":"https://new%d.example.com"`, reads)))
					require.NoError(t, os.Rename(next, path))
				}
			}
			return data, err
		}
		t.Cleanup(func() { readOwnerConfig = was })
	}
	swap(1)
	text, _ := copied(t)
	assert.Contains(t, text, "new1.example.com")
	assert.Equal(t, 2, reads)
	readOwnerConfig = readOwnerFile

	swap(100)
	_, err := readOwnerProviders(os.Environ())
	assert.Contains(t, logredact.Full(err), "changed while it was read")
}

// Only the global config counts: where the environment moves it, and never a
// folder of ours that this process inherited.
func TestOpenCodeProviders_WhichFile(t *testing.T) {
	f := scripted(t, nil)
	ownerFile(t, configName, native(`"api":"https://default.example.com"`))
	moved := t.TempDir()
	put(t, filepath.Join(moved, "opencode", configName), native(`"api":"https://xdg.example.com"`))
	t.Chdir(t.TempDir())
	put(t, configName, native(`"api":"https://project.example.com"`))
	text, _ := copied(t)
	assert.Contains(t, text, "default.example.com")
	t.Setenv("XDG_CONFIG_HOME", moved)
	text, p := copied(t)
	assert.Contains(t, text, "xdg.example.com")

	dir, err := writeCallConfig(f.env, ownTools, p)
	require.NoError(t, err)
	put(t, filepath.Join(dir, configName), native(`"api":"https://ours.example.com"`))
	t.Setenv(configDirEnv, dir)
	text, _ = copied(t)
	assert.Contains(t, text, "xdg.example.com")
	t.Setenv(configDirEnv, filepath.Join(moved, "opencode"))
	t.Setenv("XDG_CONFIG_HOME", "")
	text, _ = copied(t)
	assert.Contains(t, text, "xdg.example.com")
}

// The call, the sign-in check and the model list run on one copy, with the
// private permissions in it, and the key reaches the child only as its
// variable.
func TestOpenCodeProviders_OneCopyForACall(t *testing.T) {
	calls := ledger(t)
	f := scripted(t, map[string]string{"session/new": newSession("acme/m")})
	t.Setenv(keyVar, literalKey)
	bin := opencodetest.FakeBinary(t, opencodetest.Script{
		versionCall: v2, authCall: {Stdout: "[]"}, modelsCall: {Stdout: "acme/m\nshut/m\n"},
		"acp": {Exec: acpOf(t, f)},
	})
	f.bin, f.env.Overrides = bin, envFor(bin).Overrides
	ownerFile(t, configName, native(`"settings":{"apiKey":"{env:`+keyVar+`}"},"models":{"m":{}}`))
	ownerFile(t, "opencode.jsonc", `{"providers":{"shut":{"settings":{"apiKey":"`+shapedKey+`"}}}}`)
	_, usage, err := generateWith(t, f, "")
	require.NoError(t, err)
	assert.Equal(t, "acme/m", usage.Model)
	list, err := Models(t.Context(), f.env)
	require.NoError(t, err)
	assert.Equal(t, []string{"acme/m"}, list, "a refused provider is not offered")
	for _, argv := range []string{authCall, modelsCall, "acp"} {
		assert.Equal(t, map[string]string{configName: `{"permissions":[{"action":"*","resource":"*","effect":"deny"}],"agents":{"title":{"disabled":true}},` +
			`"providers":{"acme":{"settings":{"apiKey":"{env:` + keyVar + `}"},"models":{"m":{}}}}}`}, configFiles(t, bin, argv), argv)
		assert.Contains(t, opencodetest.EnvironOf(t, bin, argv), keyVar+"="+literalKey)
	}
	raw, err := json.Marshal(calls())
	require.NoError(t, err)
	assert.NotContains(t, string(raw), literalKey)
	workspace := os.DirFS(f.env.Config.WorkspaceDir())
	require.NoError(t, fs.WalkDir(workspace, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(workspace, path)
		assert.NotContains(t, string(raw), literalKey, path)
		assert.NotContains(t, string(raw), shapedKey, path)
		return err
	}))
}

// acpOf is the argv of f's scripted agent.
func acpOf(t *testing.T, f *fakeLLM) []string {
	t.Helper()
	return []string{f.bin, "acp"}
}

func TestOpenCodeProviders_RefusedCallStartsNothing(t *testing.T) {
	calls := ledger(t)
	f := scripted(t, map[string]string{"session/new": newSession("acme/m")})
	ownerFile(t, configName, native(`"settings":{"apiKey":"`+literalKey+`"}`))
	_, _, err := generateWith(t, f, "acme/m#high")
	assert.Equal(t, providers.Model, failureOf(t, err).Category)
	assert.Contains(t, logredact.Full(err), `"acme"`)
	assert.Empty(t, opencodetest.Calls(t, f.bin))

	// OpenCode's own default can be of it, through a stored sign-in.
	_, _, err = generateWith(t, f, "")
	assert.Equal(t, providers.Model, failureOf(t, err).Category)
	assert.Contains(t, logredact.Full(err), `"acme"`)
	assert.Empty(t, f.requests(t, "session/prompt"))

	// Signed out, and the refused one is likely why.
	out := installLLM(t, nil, opencodetest.Script{authCall: {Stdout: "[]"}, modelsCall: {Stdout: "opencode/free-one\n"}})
	ownerFile(t, configName, native(`"settings":{"apiKey":"`+literalKey+`"}`))
	_, _, err = generateWith(t, out, "")
	assert.Equal(t, providers.Auth, failureOf(t, err).Category)
	assert.Contains(t, logredact.Full(err), signInText)
	assert.Contains(t, logredact.Full(err), `"acme"`)
	assert.NotContains(t, logredact.Full(err), literalKey)
	assert.Empty(t, calls())
}

// An automation's child has no key (AUTO-07), so a provider that needs one
// from the environment is told of; one with its key in a file runs.
func TestOpenCodeProviders_LimitedEnvironmentGetsNoKey(t *testing.T) {
	f := scripted(t, map[string]string{"session/new": strings.ReplaceAll(newSession(paidModel), paidModel, "acme/m"),
		"session/set_config_option": options(strings.ReplaceAll(modelOption("acme/m"), paidModel, "acme/m"))})
	t.Setenv(keyVar, literalKey)
	child := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin"}
	ownerFile(t, configName, native(`"settings":{"apiKey":"{env:`+keyVar+`}"}`))
	c := f.client(t, "acme/m", "")
	c.SetChildEnv(child)
	_, _, err := c.QuerySync(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Auth, failureOf(t, err).Category)
	assert.Contains(t, logredact.Full(err), keyVar)
	assert.Zero(t, f.launches(t))

	ownerFile(t, "key", literalKey)
	ownerFile(t, configName, native(`"settings":{"apiKey":"{file:key}"}`))
	_, _, err = c.QuerySync(t.Context(), "", "hi", "")
	require.NoError(t, err)
	assert.False(t, hasVar(opencodetest.EnvironOf(t, f.bin, "acp"), keyVar))
}

// What OpenCode says of a key never reaches the owner's error, whatever the
// variable is called.
func TestOpenCodeProviders_ErrorHidesTheReferencedValue(t *testing.T) {
	f := scripted(t, map[string]string{"session/new": newSession("acme/m"), "session/prompt": rpcFails("-32603", "bad value "+literalKey, `{"message":"sent `+literalKey+`"}`)})
	t.Setenv("ACME_GATE", literalKey)
	ownerFile(t, configName, native(`"headers":{"x-gate":"{env:ACME_GATE}"}`))
	_, _, err := generateWith(t, f, "")
	require.Error(t, err)
	assert.Contains(t, logredact.Full(err), "[redacted]")
	assert.NotContains(t, logredact.Full(err), literalKey)
}

// A kept chat goes on in its process while the definitions are the same, also
// when they change during its turn; the next turn has the new ones.
func TestOpenCodeProviders_KeptProcessFollowsTheDefinitions(t *testing.T) {
	f := scripted(t, map[string]string{"session/new": newSession("acme/m")})
	ownerFile(t, configName, native(`"api":"https://one.example.com"`))
	c := f.client(t, "", "")
	c.KeepSession()
	_, id := ask(t, c, "")
	_, id = ask(t, c, id)
	assert.Equal(t, 1, f.launches(t))

	first := configFiles(t, f.bin, "acp")[configName]
	r := c.request("", "hi")
	require.NoError(t, c.admit())
	_, id, _, _, err := c.call(t.Context(), r, id, false, func(ai.StreamChunk) {
		ownerFile(t, configName, native(`"api":"https://two.example.com"`))
	})
	require.NoError(t, err)
	assert.Equal(t, 1, f.launches(t))
	assert.Equal(t, first, configFiles(t, f.bin, "acp")[configName], "the running call keeps its definitions")

	_, id = ask(t, c, id)
	assert.Equal(t, 2, f.launches(t))
	assert.Contains(t, configFiles(t, f.bin, "acp")[configName], "two.example.com")
	assert.Equal(t, 2, countOf(opencodetest.Calls(t, f.bin), authCall), "the sign-in is of the definitions")

	// The same copy, but now the chat's provider must not be used.
	ownerFile(t, configName, native(`"options":{"apiKey":"`+literalKey+`"}`))
	_, _, err = c.QuerySync(t.Context(), "", "hi", id)
	assert.Equal(t, providers.Model, failureOf(t, err).Category)
}

// Calls on different definitions at once each start on their own; what a
// writer that died left is repaired, and one that cannot write starts nothing.
func TestOpenCodeProviders_Writers(t *testing.T) {
	f := scripted(t, nil)
	var copies []ownerProviders
	for _, host := range []string{"one", "two"} {
		ownerFile(t, configName, native(`"api":"https://`+host+`.example.com"`))
		ownerFile(t, "opencode.jsonc", native(`"env":["`+keyVar+`"]`))
		_, p := copied(t)
		copies = append(copies, p)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			dir, err := writeCallConfig(f.env, noTools, copies[i%2])
			if !assert.NoError(t, err) {
				return
			}
			raw, err := os.ReadFile(filepath.Join(dir, configName))
			assert.NoError(t, err)
			assert.Contains(t, string(raw), []string{"one", "two"}[i%2]+".example.com")
			raw, err = os.ReadFile(filepath.Join(dir, "opencode.jsonc"))
			assert.NoError(t, err)
			assert.Equal(t, native(`"env":["`+keyVar+`"]`), string(raw))
		})
	}
	wg.Wait()

	// Died between its two files, and half-way in one.
	dir, err := writeCallConfig(f.env, noTools, copies[0])
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "opencode.jsonc")))
	put(t, filepath.Join(dir, configName), `{"permissions":[`)
	_, _, err = generateWith(t, f, "")
	require.NoError(t, err)
	_, err = writeCallConfig(f.env, noTools, copies[0])
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	require.NoError(t, err)
	assert.True(t, json.Valid(raw))
	assert.FileExists(t, filepath.Join(dir, "opencode.jsonc"))

	was := writeFile
	writeFile = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) != configName {
			return errors.New("disk full")
		}
		return was(path, data, mode)
	}
	t.Cleanup(func() { writeFile = was })
	require.NoError(t, os.Remove(filepath.Join(dir, "opencode.jsonc")))
	_, err = writeCallConfig(f.env, noTools, copies[0])
	require.ErrorIs(t, err, ErrIsolationUnavailable)
}

func TestOpenCodeKeyLike(t *testing.T) {
	for s, want := range map[string]bool{
		shapedKey: true, "sk-live-abcdef": true, "0f8fad5b-d9cb-469f-a165-70867728950e": true, strings.Repeat("ab", 16): true,
		"claude-sonnet-4-5-20250929": false, "Meta-Llama-3.1-70B-Instruct": false, "https://llm-gateway.example.com/openai/v1": false,
		"anthropic.claude-3-5-sonnet-20241022-v2:0": false, "openai-compatible": false, "ACME_CORP2_LLM_GATEWAY_PRODUCTION_API_KEY": false,
	} {
		assert.Equal(t, want, keyLike(s), s)
	}
}
