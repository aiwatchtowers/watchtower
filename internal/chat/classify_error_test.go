package chat

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifyErrorText(t *testing.T) {
	cases := []struct {
		msg       string
		code      string
		retryable bool
	}{
		{"No conversation found with session ID: 0000", CodeSessionLost, false},
		{"Invalid API key · Please run /login", CodeAuth, false},
		{"API Error: 401 authentication_error", CodeAuth, false},
		{"API Error: 429 rate_limit_error", CodeRateLimit, true},
		{"Claude AI usage limit reached|1760000000", CodeRateLimit, true},
		{"API Error: 529 overloaded_error", CodeRateLimit, true},
		{`exec: "claude": executable file not found in $PATH`, CodeProviderUnavailable, true},
		{"issue PROJ-4291 is blocked", CodeInternal, true},
		{"something odd", CodeInternal, true},
	}
	for _, c := range cases {
		code, retry := ClassifyErrorText(c.msg)
		assert.Equal(t, c.code, code, c.msg)
		assert.Equal(t, c.retryable, retry, c.msg)
	}
}
