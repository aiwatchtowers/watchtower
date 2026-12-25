package digest

import "context"

type sendCheckKey struct{}

// WithSendCheck makes every call under ctx ask check right before its prompt
// goes to a model, local or cloud, after any wait for a free one. An error of
// check ends the call with it, and nothing is sent. It is for a prompt whose
// source the owner may close, delete or change during such a wait.
func WithSendCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, sendCheckKey{}, check)
}

// CheckSend asks ctx's check, if it has one. A generator that sends a prompt
// or waits before sending it calls this last.
func CheckSend(ctx context.Context) error {
	if check, ok := ctx.Value(sendCheckKey{}).(func() error); ok {
		return check()
	}
	return nil
}
