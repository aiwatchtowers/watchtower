package opencode

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// pluginSource is the per-session plugin as OpenCode loads it, with two
// string literals to fill in. It runs inside the owner's OpenCode and turns
// events into `watchtower workbench hook --agent opencode <event>` calls; the
// `workbench watchman-guard` check is its tool.execute.before.
//
//go:embed plugin/watchtower/index.ts
var pluginSource string

// pluginParams is what one session's plugin knows.
type pluginParams struct {
	Binary string // the watchtower binary the hook calls start
	Dir    string // <session dir>/opencode: events.jsonl and plugin.log
}

// renderPlugin is the plugin's source for one session. Each value goes in as
// a JSON string, which is also a JavaScript string literal, in one pass, so
// nothing inside a value is read as code or as another placeholder. The file
// is the same for every launch of a session: the conversation is not in it
// (WATCHTOWER_SESSION_ID of the run's environment names it).
func renderPlugin(p pluginParams) ([]byte, error) {
	var pairs []string
	for _, v := range []struct{ name, value string }{
		{"BINARY", p.Binary}, {"DIR", p.Dir},
	} {
		if v.value == "" || !utf8.ValidString(v.value) {
			return nil, fmt.Errorf("opencode plugin: unusable %s %q", v.name, v.value)
		}
		lit, err := json.Marshal(v.value)
		if err != nil {
			return nil, fmt.Errorf("opencode plugin: %s: %w", v.name, err)
		}
		pairs = append(pairs, `"__WATCHTOWER_`+v.name+`__"`, string(lit))
	}
	return []byte(strings.NewReplacer(pairs...).Replace(pluginSource)), nil
}
