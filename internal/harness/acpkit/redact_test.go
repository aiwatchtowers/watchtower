package acpkit

import (
	"strings"
	"testing"
)

func TestACPKitRedact(t *testing.T) {
	for name, tc := range map[string]struct {
		env, value       string // where the secret came from
		text             string
		cutStart, cutEnd bool
		want             string
	}{
		"header argument":            {value: "X-Api-Key:tok-123456", text: "key tok-123456 refused", want: "key [redacted] refused"},
		"key=value argument":         {value: "--token=tok-123456", text: "tok-123456", want: "[redacted]"},
		"bearer in the environment":  {env: "MY_TOKEN=Bearer tok-123456", text: "sent tok-123456", want: "sent [redacted]"},
		"password in a URL":          {value: "https://user:hunter2x@host/mcp", text: "login hunter2x", want: "login [redacted]"},
		"password in a plain env":    {env: "DATABASE_URL=postgres://app:hunter2x@db/main", text: "login hunter2x to db/main", want: "login [redacted] to db/main"},
		"token as userinfo":          {env: "REMOTE=https://tok-123456@host/x", text: "tok-123456 at host/x", want: "[redacted] at host/x"},
		"token in a URL path":        {value: "https://host.example/hook/tok-123456/mcp", text: "tok-123456", want: "[redacted]"},
		"list":                       {value: "tok-123456,tok-654321", text: "tok-654321", want: "[redacted]"},
		"cookie":                     {value: "Cookie: sid=tok-123456; x=1", text: "sid tok-123456", want: "sid [redacted]"},
		"JSON argument":              {value: `--header={"X-Api-Key":"tok-123456"}`, text: "tok-123456", want: "[redacted]"},
		"JSON list":                  {value: `--keys=['tok-123456']`, text: "tok-123456", want: "[redacted]"},
		"password in an env query":   {env: "DATABASE_URL=postgres://db.example/main?sslmode=require&password=hunter%2F2x", text: "require hunter/2x or hunter%2F2x", want: "require [redacted] or [redacted]"},
		"password in a DSN":          {env: "DATABASE_DSN=host=db.example user=someone password=hunter2-x sslmode=require", text: "db.example someone require hunter2-x", want: "db.example someone require [redacted]"},
		"quoted password in a DSN":   {env: "DATABASE_DSN=password='two hunter2-x' host=db.example", text: "hunter2-x at db.example", want: "[redacted] at db.example"},
		"password with separators":   {env: "DATABASE_DSN=host=db.example;password=ab/hunter2-x;user=someone", text: "hunter2-x someone", want: "[redacted] someone"},
		"URL in a JSON env":          {env: `CONFIG_CONTENT={"mcp":{"x":{"url":"https://h.example/mcp?token=tok-123456"}}}`, text: "h.example tok-123456", want: "h.example [redacted]"},
		"URL before a comma":         {env: "URLS=https://h.example/?token=tok-123456,https://i.example", text: "tok-123456 i.example", want: "[redacted] i.example"},
		"URL in quotes":              {env: "OPTS=--url='https://h.example/?token=tok-123456'", text: "tok-123456", want: "[redacted]"},
		"URL before a semicolon":     {env: "URLS=https://h.example/?token=tok-123456;x", text: "tok-123456", want: "[redacted]"},
		"field of a JSON env":        {env: `CONFIG_CONTENT={"name":"someone","apiKey": "tok-123456","maxTokens":200000}`, text: "someone tok-123456 200000", want: "someone [redacted] 200000"},
		"header in a JSON env":       {env: `CONFIG_CONTENT={"Authorization":"Bearer tok-123456"}`, text: "tok-123456", want: "[redacted]"},
		"field of escaped JSON":      {env: `CONFIG_CONTENT="{\"apiKey\":\"tok-123456\"}"`, text: "tok-123456", want: "[redacted]"},
		"file in a JSON env":         {env: `CONFIG_CONTENT={"keyFile":"/private/tmp/agent.pem"}`, text: "/private/var is full", want: "/private/var is full"},
		"escaped JSON argument":      {value: `{\"k\":\"tok-123456\"}`, text: "tok-123456", want: "[redacted]"},
		"argument of several lines":  {value: "first\ntok-123456\tlast", text: "tok-123456", want: "[redacted]"},
		"fragment of an address":     {value: "v1#tok-123456", text: "tok-123456", want: "[redacted]"},
		"argument in parentheses":    {value: "bearer(tok-123456)", text: "tok-123456", want: "[redacted]"},
		"printed decoded":            {value: "https://h/?k=tok%2F123456", text: "k is tok/123456.", want: "k is [redacted]."},
		"printed encoded":            {env: "API_KEY=tok/123+456", text: "GET /?k=tok%2F123%2B456", want: "GET /?k=[redacted]"},
		"printed as JSON":            {env: "API_KEY=a\"b<c>123", text: `{"k":"a\"b<c>123"}`, want: `{"k":"[redacted]"}`},
		"printed as JSON for HTML":   {env: "API_KEY=a\"b<c>123", text: `{"k":"a\"b\u003cc\u003e123"}`, want: `{"k":"[redacted]"}`},
		"credential file path":       {env: "SSH_AUTH_SOCK=/private/tmp/agent", text: "/private/var is full", want: "/private/var is full"},
		"home, user, language, path": {env: "HOME=/home/someone", text: "/home/someone/x", want: "/home/someone/x"},
		"cut at its end":             {env: "API_KEY=tok-123456", text: `{"k":"tok-12`, cutEnd: true, want: `{"k":"`},
		"cut at its start":           {env: "API_KEY=tok-123456", text: "3456 refused", cutStart: true, want: " refused"},
		"whole at a cut":             {env: "API_KEY=tok-123456", text: "tok-123456", cutEnd: true, want: ""},
		"not cut":                    {env: "API_KEY=tok-123456", text: "a tok", want: "a tok"},
		"short values stay":          {value: "--port=1234", text: "port 1234", want: "port 1234"},
	} {
		t.Run(name, func(t *testing.T) {
			var r redactor
			r.addEnv(tc.env)
			r.addValue(tc.value)
			if got := r.redact(tc.text, tc.cutStart, tc.cutEnd); got != tc.want {
				t.Errorf("redact(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

// An MCP server's environment follows the rule of the agent's own.
func TestACPKitMCPEnvSecrets(t *testing.T) {
	c := newConn(Spec{})
	c.addMCPSecrets(MCPServer{
		Args:    []string{"--key", "arg-123456"},
		Env:     map[string]string{"NODE_ENV": "production", "HOME": "/home/someone", "DATABASE_DSN": "host=db user=app password=hunter2-x", "MY_TOKEN": "tok-123456"},
		Headers: map[string]string{"X-Any": "head-123456"},
	})
	got := c.head([]byte("production /home/someone host=db hunter2-x tok-123456 arg-123456 head-123456"))
	if want := "production /home/someone host=db [redacted] [redacted] [redacted] [redacted]"; got != want {
		t.Errorf("head = %q, want %q", got, want)
	}
}

// A clipped stderr shows no rest of the secret its kept part starts in.
func TestACPKitClippedStderr(t *testing.T) {
	var r redactor
	r.addEnv("API_KEY=" + secret)
	var out tail
	_, _ = out.Write([]byte(secret + strings.Repeat(".", keptText-5))) // no newline: 5 bytes of it are kept
	r.addEnv("OTHER_KEY=" + strings.Repeat(".", 64))                   // shrinks the rest, so that the start is shown
	if got := out.text(&r); strings.Contains(got, "value") || strings.HasPrefix(got, secret[len(secret)-5:]) {
		t.Errorf("text = %.40q", got)
	}
}
