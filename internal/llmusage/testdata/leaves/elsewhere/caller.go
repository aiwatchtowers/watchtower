// Package elsewhere names no model endpoint and does not import net/http:
// calling ollama.Do is enough to be scanned.
package elsewhere

import (
	"context"

	"watchtower/internal/harness/ollama"
	"watchtower/internal/llmusage"
)

type client struct{ r request }

// send records nothing: reported.
func (c client) send() error {
	_, err := ollama.Do(c.r.client, c.r.req)
	return err
}

// asValue takes Do without calling it and records nothing: reported.
func asValue() any { return ollama.Do }

// sendRecorded records: not reported.
func (c client) sendRecorded(ctx context.Context) error {
	_, err := ollama.Do(c.r.client, c.r.req)
	llmusage.Record(ctx, llmusage.Call{OK: err == nil})
	return err
}
