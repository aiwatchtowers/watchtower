package watchman

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var inputSecrets = map[string]string{
	"sk":     "sk-abcdefghijklmnop1234",                                                    // leak-check:allow
	"aws":    "AKIAABCDEFGHIJKLMNOP",                                                       // leak-check:allow
	"jwt":    "eyJhbGciOiJI.eyJzdWIiOiIx.c2lnbmF0dXJl",                                     // leak-check:allow
	"bearer": "Bearer abcdef123456.xyz789",                                                 // leak-check:allow
	"github": "ghp_abcdefghijklmnopqrstuvwxyz0123",                                         // leak-check:allow
	"slack":  "xoxb-1234567890-abcdefghij",                                                 // leak-check:allow
	"pair":   "api_key=abc123def",                                                          // leak-check:allow
	"pem":    "-----BEGIN PRIVATE KEY-----\\nMIIabc123def\\n-----END PRIVATE KEY-----\\nx", // leak-check:allow
}

// A secret is found behind any escape, in every string of the input, and
// what the escape stands for stays.
func TestRedactInput_BehindEscapes(t *testing.T) {
	for name, secret := range inputSecrets {
		for _, escape := range []string{" ", `\n`, `\t`, `\"`, `\u000a`, `\u0022`, `\r\n`, `\\ `} {
			for _, shape := range []string{
				`{"content":"x@"}`, `{"old_string":"a","new_string":"x@"}`, `{"a":{"b":[1,{"c":["x@"]}]}}`, `{"x@":1}`, `["x@"]`, `"x@"`,
			} {
				in := strings.ReplaceAll(shape, "@", escape+secret)
				out, changed := RedactInput(json.RawMessage(in))
				assert.True(t, changed, "%s: %s", name, in)
				require.True(t, json.Valid(out), "%s: %s", in, out)
				for _, part := range []string{"abcdef", "ABCDEF", "eyJ", "abc123def"} {
					assert.NotContains(t, string(out), part, "%s: %s", name, in)
				}
			}
		}
	}
}

func TestRedactInput_KeepsTheRest(t *testing.T) {
	// Nothing to cut: the bytes stay, number forms, key order and doubles too.
	same := `{ "z": 1.50, "a": "x\u003cy\n", "a": 12345678901234567890, "n": [null, true, "\\"] }`
	out, changed := RedactInput(json.RawMessage(same))
	assert.False(t, changed)
	assert.Equal(t, same, string(out))
	// A pair ends at its line, and only the string with the secret is written anew.
	out, changed = RedactInput(json.RawMessage(`{"z":1.50,"a":"\u003c","b":"TOKEN=a1\nnext <line> && x"}`)) // leak-check:allow
	assert.True(t, changed)
	assert.Equal(t, `{"z":1.50,"a":"\u003c","b":"TOKEN=[secret]\nnext <line> && x"}`, string(out))
	// Text that is no JSON is redacted as text.
	out, changed = RedactInput(json.RawMessage(`TOKEN=a1 make "x`)) // leak-check:allow
	assert.True(t, changed)
	assert.Equal(t, `TOKEN=[secret] make "x`, string(out))
	out, changed = RedactInput(nil)
	assert.False(t, changed)
	assert.Empty(t, out)
}

// The value of a key named like a secret goes whole, whatever it looks like;
// the key, the spacing and the rest of the input stay.
func TestRedactInput_SecretKeys(t *testing.T) {
	for _, key := range []string{"password", "Passwd", "SECRET", "token", "api_key", "apiKey", "authorization", "db_password",
		"X-Api-Key", "accessToken", "client.secret", `pass\u0077ord`} {
		for _, value := range []string{`"hunter2"`, `"a \"hunter2\" }"`, `12345`, `["hunter2", {"a": "}"}]`, `{ "user": "hunter2" }`} {
			in := `{"a": [{"` + key + `" : ` + value + `, "b":1.50}], "c":"d"}`
			out, changed := RedactInput(json.RawMessage(in))
			assert.True(t, changed, in)
			assert.Equal(t, `{"a": [{"`+key+`" : "[secret]", "b":1.50}], "c":"d"}`, string(out), in)
			again, changed := RedactInput(out)
			assert.False(t, changed, "already cut: %s", out)
			assert.Equal(t, string(out), string(again))
		}
	}
	for _, same := range []string{`{"password":"","token":null}`, `{"max_tokens":5,"tokenizer":"x","secret_name":"y","author":"z"}`,
		`{"a":"password","b":["token","x"]}`} {
		out, changed := RedactInput(json.RawMessage(same))
		assert.False(t, changed, same)
		assert.Equal(t, same, string(out))
	}
}
