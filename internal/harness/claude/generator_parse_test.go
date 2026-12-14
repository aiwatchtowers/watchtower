package claude

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseGeneratorOutput_SingleJSON(t *testing.T) {
	output := []byte(`{"type":"result","result":"hello world","total_cost_usd":0.01,"is_error":false,"session_id":"s1","usage":{"input_tokens":100,"output_tokens":50}}`)
	resp, err := parseGeneratorOutput(output)
	require.NoError(t, err)
	assert.Equal(t, "hello world", resp.Result)
	assert.Equal(t, "s1", resp.SessionID)
	assert.Equal(t, 100, resp.Usage.InputTokens)
	assert.Equal(t, 50, resp.Usage.OutputTokens)
	assert.InDelta(t, 0.01, resp.CostUSD, 0.001)
	assert.False(t, resp.IsError)
}

func TestParseGeneratorOutput_StreamingArray(t *testing.T) {
	output := []byte(`[{"type":"system","result":""},{"type":"assistant","result":"partial"},{"type":"result","result":"final answer","total_cost_usd":0.005,"session_id":"s2","usage":{"input_tokens":200,"output_tokens":100}}]`)
	resp, err := parseGeneratorOutput(output)
	require.NoError(t, err)
	assert.Equal(t, "final answer", resp.Result)
	assert.Equal(t, "s2", resp.SessionID)
	assert.Equal(t, 200, resp.Usage.InputTokens)
}

func TestParseGeneratorOutput_StreamingArrayNoResult(t *testing.T) {
	output := []byte(`[{"type":"system","result":""},{"type":"assistant","result":"partial"}]`)
	_, err := parseGeneratorOutput(output)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no result event found")
}

func TestParseGeneratorOutput_InvalidFormat(t *testing.T) {
	output := []byte(`not json`)
	_, err := parseGeneratorOutput(output)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected claude CLI output format")
}

func TestParseGeneratorOutput_EmptyInput(t *testing.T) {
	_, err := parseGeneratorOutput([]byte(""))
	require.Error(t, err)
}

func TestParseGeneratorOutput_WithWhitespace(t *testing.T) {
	output := []byte(`  {"type":"result","result":"trimmed","session_id":"s3","usage":{"input_tokens":10,"output_tokens":5}}  `)
	resp, err := parseGeneratorOutput(output)
	require.NoError(t, err)
	assert.Equal(t, "trimmed", resp.Result)
}

func TestParseGeneratorOutput_WithCacheTokens(t *testing.T) {
	output := []byte(`{"type":"result","result":"cached","session_id":"s4","usage":{"input_tokens":50,"output_tokens":25,"cache_read_input_tokens":30,"cache_creation_input_tokens":10}}`)
	resp, err := parseGeneratorOutput(output)
	require.NoError(t, err)
	assert.Equal(t, 50, resp.Usage.InputTokens)
	assert.Equal(t, 30, resp.Usage.CacheReadInputTokens)
	assert.Equal(t, 10, resp.Usage.CacheCreationInputTokens)
}

func TestCappedWriter_WithinLimit(t *testing.T) {
	var buf strings.Builder
	lw := &cappedWriter{w: &buf, limit: 100}

	n, err := lw.Write([]byte("hello"))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.Equal(t, "hello", buf.String())
	assert.Equal(t, 5, lw.written)
}

func TestCappedWriter_ExceedsLimit(t *testing.T) {
	var buf strings.Builder
	lw := &cappedWriter{w: &buf, limit: 5}

	// Write more than limit.
	n, err := lw.Write([]byte("hello world"))
	require.NoError(t, err)
	assert.Equal(t, 11, n) // reports full length consumed
	assert.Equal(t, "hello", buf.String())
	assert.Equal(t, 5, lw.written)
}

func TestCappedWriter_MultipleWrites(t *testing.T) {
	var buf strings.Builder
	lw := &cappedWriter{w: &buf, limit: 10}

	n1, _ := lw.Write([]byte("hello"))
	n2, _ := lw.Write([]byte(" world!"))
	n3, _ := lw.Write([]byte("ignored"))

	assert.Equal(t, 5, n1)
	assert.Equal(t, 7, n2) // reports full length consumed
	assert.Equal(t, 7, n3) // all consumed (but written nothing)
	// "hello" (5) + " worl" (5 of " world!") = "hello worl" (10 chars = limit)
	assert.Equal(t, "hello worl", buf.String())
}

func TestCappedWriter_ExactLimit(t *testing.T) {
	var buf strings.Builder
	lw := &cappedWriter{w: &buf, limit: 5}

	n, err := lw.Write([]byte("exact"))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
	assert.Equal(t, "exact", buf.String())

	// Next write should be silently dropped.
	n, err = lw.Write([]byte("more"))
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.Equal(t, "exact", buf.String())
}

// TestParseGeneratorOutput_UnparsableOutputIsNotEchoed pins that the parse error
// describes the CLI output instead of quoting it. The output is model text
// built from private Slack content, and this error is wrapped with %w into
// the daemon log, pipeline_runs.error_msg, and the Desktop UI.
func TestParseGeneratorOutput_UnparsableOutputIsNotEchoed(t *testing.T) {
	secret := "Northwind acquisition closes Friday, legal still reviewing the terms"

	_, err := parseGeneratorOutput([]byte(secret))
	require.Error(t, err)

	assert.NotContains(t, err.Error(), secret)
	assert.NotContains(t, err.Error(), "Northwind")
	// Still diagnostic: shape, size, and a correlatable fingerprint.
	assert.Contains(t, err.Error(), "unexpected claude CLI output format")
	assert.Contains(t, err.Error(), "looks like plain text")
	assert.Contains(t, err.Error(), "sha256:")
}
