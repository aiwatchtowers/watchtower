package ollama

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/localserver"
	"watchtower/internal/providers"
)

// bodyServer answers every chat completion with answer and keeps the last
// request body as it was sent.
func bodyServer(t *testing.T, answer string) (url string, body *string) {
	t.Helper()
	body = new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*body = string(b)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, body
}

const okReply = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`

func TestChatRequest_WithoutOptionsIsUnchanged(t *testing.T) {
	const messages = `"messages":[{"role":"system","content":"sys"},{"role":"user","content":"msg"}]`
	const plain = `{"model":"m",` + messages + `,"stream":false}`

	for name, ctx := range map[string]context.Context{
		"no options":    context.Background(),
		"empty options": localserver.WithCallOptions(context.Background(), localserver.CallOptions{}),
	} {
		t.Run(name, func(t *testing.T) {
			url, body := bodyServer(t, okReply)
			_, _, _, err := NewGenerator("m", "m", url).Generate(ctx, "sys", "msg", "")
			require.NoError(t, err)
			require.Equal(t, plain, *body)
		})
	}

	url, body := bodyServer(t, okReply)
	_, _, err := NewClient("m", url).QuerySync(context.Background(), "sys", "msg", "")
	require.NoError(t, err)
	require.Equal(t, plain, *body)

	url, body = bodyServer(t, "data: [DONE]\n")
	textCh, errCh, _ := NewClient("m", url).Query(context.Background(), "sys", "msg", "")
	drain(textCh)
	require.NoError(t, <-errCh)
	require.Equal(t, `{"model":"m",`+messages+`,"stream":true,"stream_options":{"include_usage":true}}`, *body)
}

func TestGenerator_SendsSchemaAndReasoning(t *testing.T) {
	url, body := bodyServer(t, okReply)
	g := NewGenerator("m", "m", url)
	schema := &jsonschema.Schema{
		Type:       "object",
		Properties: map[string]*jsonschema.Schema{"items": {Type: "array"}},
		Required:   []string{"items"},
	}

	_, _, _, err := g.Generate(localserver.WithCallOptions(context.Background(), localserver.CallOptions{Schema: schema, Reasoning: "none"}), "", "msg", "")
	require.NoError(t, err)
	require.JSONEq(t, `{
		"model": "m",
		"messages": [{"role": "user", "content": "msg"}],
		"stream": false,
		"response_format": {"type": "json_schema", "json_schema": {
			"name": "reply",
			"strict": true,
			"schema": {"type": "object", "properties": {"items": {"type": "array"}}, "required": ["items"]}
		}},
		"reasoning_effort": "none"
	}`, *body)

	_, _, _, err = g.Generate(localserver.WithCallOptions(context.Background(), localserver.CallOptions{Reasoning: "medium"}), "", "msg", "")
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"m","messages":[{"role":"user","content":"msg"}],"stream":false,"reasoning_effort":"medium"}`, *body)
}

func TestGenerator_CutReply(t *testing.T) {
	withOptions := localserver.WithCallOptions(context.Background(), localserver.CallOptions{})
	for name, content := range map[string]string{
		"partial text": `{\"items\":[`,
		"no text":      ``, // reasoning used up the whole limit
	} {
		t.Run(name, func(t *testing.T) {
			calls := captureCalls(t)
			url, _ := bodyServer(t, `{"choices":[{"message":{"content":"`+content+`"},"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":9}}`)
			out, _, _, err := NewGenerator("m", "m", url).Generate(withOptions, "", "msg", "")
			require.ErrorIs(t, err, localserver.ErrCutReply)
			var failure *providers.Failure
			require.ErrorAs(t, err, &failure)
			require.Equal(t, providers.InvalidOutput, failure.Category)
			require.Empty(t, out)

			got := calls.all()
			require.Len(t, got, 1)
			require.False(t, got[0].OK)
			require.Equal(t, int64(9), got[0].Output, "a cut reply still cost its tokens")
		})
	}
}

// Without options a cut reply keeps today's behaviour: its text is returned.
func TestGenerator_CutReplyWithoutOptionsIsUnchanged(t *testing.T) {
	url, _ := bodyServer(t, `{"choices":[{"message":{"content":"half"},"finish_reason":"length"}]}`)
	out, _, _, err := NewGenerator("m", "m", url).Generate(context.Background(), "", "msg", "")
	require.NoError(t, err)
	require.Equal(t, "half", out)
}
