// Package localserver is the neutral side of the harness whose models can run
// on this Mac: what On This Mac Only (internal/localonly) and the tool loop ask
// of it, and the options of a call that must stay here. It sits beside the
// harness core, not in it, because internal/digest imports that.
package localserver

import (
	"context"
	"errors"

	"github.com/google/jsonschema-go/jsonschema"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
)

// DefaultBaseURL is the server's address when the settings name none.
const DefaultBaseURL = "http://localhost:11434"

// State is what a check found out. It is valid next to an error too: what
// could not be confirmed stays false or 0.
type State struct {
	Reachable bool // a server listed its models at the address
	Installed bool // the server lists the model, or describes it under this name
	// OnThisMac is true only when the address is loopback and the server
	// described the model with no sign of it running elsewhere.
	OnThisMac bool
	// ContextTokens is the context the loaded model runs with, which is
	// often smaller than the model's own maximum. 0 when unknown.
	ContextTokens int
}

// Server is the facet of a harness module whose models can run on this Mac.
type Server interface {
	harness.Harness
	// ServerAddress is the server's address in the AI settings.
	ServerAddress(ai config.AIConfig) string
	// CheckAddress refuses an address the client cannot call; "" is the
	// default one. It sends no request.
	CheckAddress(baseURL string) error
	// CheckOnThisMac reports whether model on the server runs on this Mac. It
	// fails closed and does not load the model, so it is cheap enough to run
	// right before each call.
	CheckOnThisMac(ctx context.Context, baseURL, model string) (State, error)
	// CheckLocal is CheckOnThisMac plus the context size, which loads the
	// model when it is on this Mac.
	CheckLocal(ctx context.Context, baseURL, model string) (State, error)
	// CheckLoaded is CheckLocal without the loading.
	CheckLoaded(ctx context.Context, baseURL, model string) (State, error)
	// Look is CheckLoaded that also lists the installed models that run on
	// this Mac. With no model it only lists.
	Look(ctx context.Context, baseURL, model string) (names []string, st State, err error)
	// Version is the server's version. An address that is not loopback gets no
	// request; AnswerOf reads its error as AnswerElsewhere.
	Version(ctx context.Context, baseURL string) (string, error)
	// OtherProgram reports whether another kind of program answers at baseURL.
	// It is for an address whose answer was AnswerInvalid.
	OtherProgram(ctx context.Context, baseURL string) bool
	// Pull has the server download model and calls progress for each line of
	// its answer. It has no time limit; what the server has stays there.
	Pull(ctx context.Context, baseURL, model string, progress func(PullProgress)) error
	// SameModel reports whether two names are one model for the server.
	SameModel(a, b string) bool
	// HasCloudName reports the server's naming of models that run elsewhere.
	HasCloudName(model string) bool
	// NewServerGenerator is a generator that uses model for both tiers.
	NewServerGenerator(baseURL, model string) digest.Generator
}

// Registered is the registered module with the facet. A build without one
// cannot keep raw text on this Mac, so it panics.
func Registered() Server {
	for _, h := range harness.With[Server]() {
		s, _ := harness.As[Server](h)
		return s
	}
	panic("localserver: no registered harness runs models on this Mac")
}

// CallOptions shapes one Generator call.
type CallOptions struct {
	Schema    *jsonschema.Schema // the JSON the reply must be; nil for free text
	Reasoning string             // reasoning_effort, "none" or "medium"; "" leaves it to the server
}

// ErrCutReply is a reply the server stopped at its token limit.
var ErrCutReply = errors.New("the reply was cut at the token limit")

type callOptionsKey struct{}

// WithCallOptions sets o for the Generator calls made with ctx. Options, even
// empty ones, also mark the call as one that must stay on its server and come
// back whole: a redirect elsewhere is refused, and a cut reply fails with
// ErrCutReply. Without options the redirect is followed and the cut text is
// returned.
func WithCallOptions(ctx context.Context, o CallOptions) context.Context {
	return context.WithValue(ctx, callOptionsKey{}, o)
}

// CallOptionsOf is the options ctx is marked with by WithCallOptions.
func CallOptionsOf(ctx context.Context) (CallOptions, bool) {
	o, ok := ctx.Value(callOptionsKey{}).(CallOptions)
	return o, ok
}

// HasCallOptions reports whether ctx is marked by WithCallOptions.
func HasCallOptions(ctx context.Context) bool {
	_, ok := CallOptionsOf(ctx)
	return ok
}
