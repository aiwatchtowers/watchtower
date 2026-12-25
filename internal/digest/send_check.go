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

type providerNoteKey struct{}

// WithProviderNote makes every call under ctx tell note which provider it is
// about to ask, right before it asks the check (WithSendCheck), so a check can
// decide by the provider. A call tried with a second provider notes that one too.
func WithProviderNote(ctx context.Context, note func(provider string)) context.Context {
	return context.WithValue(ctx, providerNoteKey{}, note)
}

// NoteProvider tells ctx's note, if it has one, that the call goes to provider
// next; "" is the default provider. A generator that sends a prompt calls this
// and then CheckSend.
func NoteProvider(ctx context.Context, provider string) {
	if note, ok := ctx.Value(providerNoteKey{}).(func(string)); ok {
		note(provider)
	}
}
