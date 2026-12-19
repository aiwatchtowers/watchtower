package linear

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateCommentWithID_SendsTheClientID(t *testing.T) {
	var got capturedMutation
	c := mutationClient(t, map[string]any{"commentCreate": map[string]any{"success": true,
		"comment": map[string]any{"id": "6f1c2a3e-0000-4000-8000-000000000002"}}}, &got)
	id, err := c.CreateCommentWithID(context.Background(), "6f1c2a3e-0000-4000-8000-000000000002", "i-1", "hello")
	require.NoError(t, err)
	assert.Equal(t, "6f1c2a3e-0000-4000-8000-000000000002", id)
	in, _ := got.Vars["input"].(map[string]any)
	assert.Equal(t, "6f1c2a3e-0000-4000-8000-000000000002", in["id"], "the client-chosen id rides along")
	assert.Equal(t, "i-1", in["issueId"])
	assert.Equal(t, "hello", in["body"])

	_, err = c.CreateCommentWithID(context.Background(), "", "i-1", "hello")
	require.NoError(t, err)
	in, _ = got.Vars["input"].(map[string]any)
	assert.NotContains(t, in, "id", "no client id unless one is given")

	c = mutationClient(t, map[string]any{"commentCreate": map[string]any{"success": false}}, &got)
	_, err = c.CreateCommentWithID(context.Background(), "x", "i-1", "hello")
	require.Error(t, err)
}

func TestFetchCommentRef_FoundAndNotFound(t *testing.T) {
	var got capturedMutation
	c := mutationClient(t, map[string]any{"comment": map[string]any{"id": "c-1", "url": "https://linear.app/acme/issue/ENG-9#comment-c1"}}, &got)
	ref, found, err := c.FetchCommentRef(context.Background(), "c-1")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, CommentRef{ID: "c-1", URL: "https://linear.app/acme/issue/ENG-9#comment-c1"}, ref)
	assert.Equal(t, "c-1", got.Vars["id"])

	c = rawClient(t, `{"data":null,"errors":[{"message":"Entity not found: Comment","extensions":{"code":"INVALID_INPUT"}}]}`)
	_, found, err = c.FetchCommentRef(context.Background(), "c-2")
	require.NoError(t, err)
	assert.False(t, found)

	c = mutationClient(t, map[string]any{"comment": nil}, &got)
	_, found, err = c.FetchCommentRef(context.Background(), "c-3")
	require.NoError(t, err)
	assert.False(t, found)

	c = rawClient(t, `{"errors":[{"message":"boom","extensions":{"code":"INTERNAL"}}]}`)
	_, found, err = c.FetchCommentRef(context.Background(), "c-4")
	require.Error(t, err, "any other failure is an error, never 'not found'")
	assert.False(t, found)
}
