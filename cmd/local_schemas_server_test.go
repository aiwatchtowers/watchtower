package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/briefing"
	"watchtower/internal/digest"
	"watchtower/internal/guide"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/harness/ollama"
	"watchtower/internal/meeting"
	"watchtower/internal/reactioncmd"
	"watchtower/internal/tools"
)

const schemaProbeSystem = `You turn a short chat into JSON for a work assistant. Be very brief: at most one element per list, at most ten words per text.`

const schemaProbeUser = `Channel #general (C1), 2026-01-05.
[ts=1700000000.000100] Anna (U1): the rollout of ENG-1 starts today, we use the queue.
[ts=1700000000.000200] Boris (U2): ok, I will write the test by Friday.`

// schemaProbe is one schema sent to a server; parse reads the reply the way
// the pipeline does, nil where cmd can reach neither the parser nor its type.
type schemaProbe struct {
	name, tag string
	schema    *jsonschema.Schema
	parse     func(reply string) error
}

// into decodes a reply into the exported type its parser fills. The key set
// must fit too: a field the type does not know would be lost.
func into[T any](reply string) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(reply)))
	dec.DisallowUnknownFields()
	return dec.Decode(new(T))
}

func schemaProbes() []schemaProbe {
	parsers := map[string]func(string) error{
		"digest.channel": into[digest.DigestResult],
		"digest.channel_batch": into[struct {
			Items []digest.BatchChannelResult `json:"items"`
		}],
		"people.reduce":  into[guide.PeopleCardResult],
		"briefing.daily": into[briefing.BriefingResult],
		"meeting.recap":  into[meeting.RecapResult],
		"meeting.prep":   into[meeting.MeetingPrepResult],
		"meeting.chapters": func(reply string) error {
			_, err := meeting.ParseChapters([]byte(reply))
			return err
		},
	}
	schemas := localReplySchemas()
	var probes []schemaProbe
	for _, tag := range slices.Sorted(maps.Keys(schemas)) {
		// Under reactioncmd.command this is the schema for several tools.
		probes = append(probes, schemaProbe{name: tag, tag: tag, schema: schemas[tag], parse: parsers[tag]})
	}
	target := tools.NewCreateTarget()
	return append(probes, schemaProbe{
		name: "reactioncmd.command/create_target", tag: "reactioncmd.command",
		schema: reactioncmd.CommandSchema(target),
		parse: func(reply string) error {
			return target.Validate(context.Background(), nil, json.RawMessage(reply))
		},
	})
}

// run sends the probe and checks the reply. A refused schema comes back as the
// generator's error.
func (p schemaProbe) run(ctx context.Context, gen digest.Generator) (string, error) {
	ctx = localserver.WithCallOptions(digest.WithSource(ctx, p.tag), localserver.CallOptions{Schema: p.schema, Reasoning: "none"})
	reply, _, _, err := gen.Generate(ctx, schemaProbeSystem, schemaProbeUser, "")
	if err != nil {
		return "", fmt.Errorf("the call failed: %w", err)
	}
	var value any
	if err := json.Unmarshal([]byte(reply), &value); err != nil {
		return reply, fmt.Errorf("the reply is not JSON: %w", err)
	}
	resolved, err := p.schema.Resolve(nil)
	if err != nil {
		return reply, fmt.Errorf("resolving the schema: %w", err)
	}
	if err := resolved.Validate(value); err != nil {
		return reply, fmt.Errorf("the reply does not fit its schema: %w", err)
	}
	if p.parse != nil {
		if err := p.parse(reply); err != nil {
			return reply, fmt.Errorf("the parser refuses the reply: %w", err)
		}
	}
	return reply, nil
}

// recordRefusals forwards to the server at base and keeps the body of its last
// error reply: the generator's own error leaves the text out, because a
// server may quote the prompt. The prompts here are samples.
func recordRefusals(t *testing.T, base string) (address string, refusal func() string) {
	t.Helper()
	target, err := url.Parse(base)
	require.NoError(t, err)
	var mu sync.Mutex
	var last string
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) },
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode == http.StatusOK {
				return nil
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return err
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			mu.Lock()
			defer mu.Unlock()
			last = string(body)
			return nil
		},
	}
	srv := httptest.NewServer(proxy)
	t.Cleanup(srv.Close)
	return srv.URL, func() string {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

// TestLocalReplySchemas_RealServer asks a running server to compile and follow
// every schema. It is opt-in: it needs a model.
func TestLocalReplySchemas_RealServer(t *testing.T) {
	base, model := os.Getenv("WATCHTOWER_TEST_OLLAMA_URL"), os.Getenv("WATCHTOWER_TEST_OLLAMA_MODEL")
	if base == "" || model == "" {
		t.Skip("set WATCHTOWER_TEST_OLLAMA_URL and WATCHTOWER_TEST_OLLAMA_MODEL to run")
	}
	for _, p := range schemaProbes() {
		t.Run(p.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			address, refusal := recordRefusals(t, base)
			gen := ollama.NewGenerator(model, model, address)
			start := time.Now()
			reply, err := p.run(ctx, gen)
			t.Logf("%s: %s, parser checked: %v", p.name, time.Since(start).Round(time.Millisecond), p.parse != nil)
			if err != nil {
				t.Errorf("%v\nserver: %s\nreply: %s", err, refusal(), reply)
			}
		})
	}
}

// bytesPerTokenSamples are about 6 KB each of the text a prompt is made of.
func bytesPerTokenSamples() map[string]string {
	lines := func(line func(i int) string) string {
		var b strings.Builder
		for i := 0; b.Len() < 6000; i++ {
			b.WriteString(line(i))
		}
		return b.String()
	}
	english := []string{"We moved the queue to the new cluster", "Please review the plan before the call",
		"The release waits for one more test", "Nobody has answered the customer yet"}
	russian := []string{"Мы перенесли очередь на новый кластер", "Посмотрите план до созвона, пожалуйста",
		"Релиз ждёт ещё одного теста", "Клиенту пока никто не ответил"}
	return map[string]string{
		"english": lines(func(i int) string { return fmt.Sprintf("%s, part %d.\n", english[i%len(english)], i) }),
		"russian": lines(func(i int) string { return fmt.Sprintf("%s, часть %d.\n", russian[i%len(russian)], i) }),
		"ids": lines(func(i int) string {
			return fmt.Sprintf("[ts=17%08d.%06d] C%09d U%09d ENG-%d https://example.com/archives/p%016d\n",
				i*7919, i*104729%1000000, i*15485863%1000000000, i*32452843%1000000000, i*37, i*49979687)
		}),
	}
}

// TestLocalBytesPerToken_RealServer measures what the prompt limit assumes
// (promptTokens in internal/localonly counts three bytes per token): a server
// may cut a prompt with fewer bytes per token without a word. Opt-in, as
// TestLocalReplySchemas_RealServer.
func TestLocalBytesPerToken_RealServer(t *testing.T) {
	base, model := os.Getenv("WATCHTOWER_TEST_OLLAMA_URL"), os.Getenv("WATCHTOWER_TEST_OLLAMA_MODEL")
	if base == "" || model == "" {
		t.Skip("set WATCHTOWER_TEST_OLLAMA_URL and WATCHTOWER_TEST_OLLAMA_MODEL to run")
	}
	gen := ollama.NewGenerator(model, model, base)
	tokens := func(t *testing.T, text string) int64 {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		ctx = localserver.WithCallOptions(ctx, localserver.CallOptions{Reasoning: "none"})
		_, usage, _, err := gen.Generate(ctx, "Answer with the word ok.", text, "")
		require.NoError(t, err)
		require.NotNil(t, usage, "the server reports no usage")
		return usage.AllInput()
	}
	// The system prompt and the chat template, left out of the measurement.
	frame := tokens(t, ".")
	for name, text := range bytesPerTokenSamples() {
		t.Run(name, func(t *testing.T) {
			n := tokens(t, text) - frame
			require.Positive(t, n)
			ratio := float64(len(text)) / float64(n)
			t.Logf("%s: %d bytes, %d tokens, %.2f bytes per token", name, len(text), n, ratio)
			assert.GreaterOrEqual(t, ratio, 3.0, "the prompt limit counts fewer tokens than the model reads")
		})
	}
}

// The opt-in test's own checks, against a fake server.
func TestLocalReplySchemas_ServerProbe(t *testing.T) {
	const good = `{"text":"Write the test","reason":"Boris said so"}`
	probes := schemaProbes()
	probe := probes[len(probes)-1]

	for name, tc := range map[string]struct {
		status  int
		content string
		wantErr string
	}{
		"good reply":      {http.StatusOK, good, ""},
		"schema refused":  {http.StatusBadRequest, "", "HTTP 400"},
		"not JSON":        {http.StatusOK, "Sure!", "not JSON"},
		"outside schema":  {http.StatusOK, `{"text":"Write the test"}`, "does not fit its schema"},
		"parser says no":  {http.StatusOK, `{"text":" ","reason":"Boris said so"}`, "parser refuses"},
		"unknown command": {http.StatusOK, `{"summary":"Rollout","reason":"Boris said so"}`, "does not fit its schema"},
	} {
		t.Run(name, func(t *testing.T) {
			var sent struct {
				ReasoningEffort string `json:"reasoning_effort"`
				ResponseFormat  struct {
					JSONSchema struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"json_schema"`
				} `json:"response_format"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.NoError(t, json.Unmarshal(body, &sent))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				if tc.status != http.StatusOK {
					_, _ = io.WriteString(w, `{"error":{"message":"failed to parse grammar"}}`)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"choices": []any{
					map[string]any{"message": map[string]string{"content": tc.content}, "finish_reason": "stop"},
				}}))
			}))
			defer srv.Close()

			address, refusal := recordRefusals(t, srv.URL)
			_, err := probe.run(t.Context(), ollama.NewGenerator("m", "m", address))
			if tc.status != http.StatusOK {
				assert.Contains(t, refusal(), "failed to parse grammar")
			}
			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			assert.Equal(t, "none", sent.ReasoningEffort)
			want, err := json.Marshal(probe.schema)
			require.NoError(t, err)
			assert.JSONEq(t, string(want), string(sent.ResponseFormat.JSONSchema.Schema))
		})
	}
}
