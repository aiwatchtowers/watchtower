package acpkit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConfigScope(t *testing.T) {
	for name, tc := range map[string]struct{ args, want []string }{
		"none":             {nil, nil},
		"chat flags only":  {[]string{"--chat", "--today"}, nil},
		"both":             {[]string{"--config", "/o.yaml", "--workspace", "w"}, []string{"--config", "/o.yaml", "--workspace", "w"}},
		"among chat flags": {[]string{"--chat", "--config", "/o.yaml", "--today"}, []string{"--config", "/o.yaml"}},
		"joined":           {[]string{"--config=/o.yaml", "--chat"}, []string{"--config=/o.yaml"}},
		"a value like one": {[]string{"--config", "--workspace", "--chat"}, []string{"--config", "--workspace"}},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, ConfigScope(tc.args)) })
	}
}
