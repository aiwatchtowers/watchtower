package agentlog

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestShellTarget_FirstRealCommand(t *testing.T) {
	cases := map[string]string{
		"cd /x/y && make test":                        "make test",
		"cd /x && FOO=1 go test ./internal/db":        "go test",
		"S=/tmp/a; timeout 300 swift test --filter X": "swift test",
		"export A=1; pushd d && git status":           "git status",
		"time nice -n 5 go build ./...":               "go build",
		"go test ./... | tail -5":                     "go test",
		"bash scripts/dev-health.sh --quiet":          "bash dev-health.sh",
		"sh ./run.sh":                                 "sh run.sh",
		"bash -c 'echo hi'":                           "bash",
		"cd /only/cd":                                 "",
		"env X=1 gh pr create --title secret":         "gh pr",
	}
	for in, want := range cases {
		assert.Equal(t, want, ShellTarget(in), in)
	}
}

func TestShellTarget_ContentSafe(t *testing.T) {
	cases := map[string]string{
		`TOKEN="abc def" git status`: "git status",
		`A='x y' B=2 make test`:      "make test",
		`/usr/bin/git push`:          "git push",
		`git -C d commit`:            "git",
		`"$(evil)" x`:                "",
		`echo SECRET | tee f`:        "echo",
	}
	for in, want := range cases {
		got := ShellTarget(in)
		assert.Equal(t, want, got, in)
		for _, bad := range []string{"abc", "def", "SECRET", "x y"} {
			assert.NotContains(t, got, bad)
		}
	}
}

func TestToolTarget_WorkbenchTargetID(t *testing.T) {
	tt := func(name, in string) string { return ToolTarget(name, json.RawMessage(in), "/w") }
	assert.Equal(t, "#298", tt("mcp__watchtower-workbench__update_target", `{"target_id":298,"reason":"SENTINEL"}`))
	assert.Equal(t, "#298", tt("mcp__watchtower_workbench__add_comment", `{"target_id":298,"text":"SENTINEL"}`))
	assert.Equal(t, "#296", tt("mcp__watchtower-workbench__create_targets", `{"items":[{"text":"x"},{"text":"SENTINEL","parent_id":296},{"parent_id":5}]}`))
	assert.Equal(t, "", tt("mcp__watchtower-workbench__create_targets", `{"items":[{"text":"x"}]}`))
	assert.Equal(t, "", tt("mcp__watchtower-workbench__ask_owner", `{"question":"SENTINEL"}`))
	assert.Equal(t, "", tt("mcp__watchtower-workbench__list_targets", `{"target_id":3}`))
	assert.Equal(t, "", tt("mcp__other__update_target", `{"target_id":3}`))
}
