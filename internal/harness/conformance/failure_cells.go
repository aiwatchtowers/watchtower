package conformance

import (
	"fmt"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
)

// FailureReplayer is how a module with the LLM facet turns a recorded
// failed call (its CLI's output, or its server's HTTP answer, as the
// transport suite's fail-* fixtures hold them) into the error its
// transport returns. The failure cells hand that error to ClassifyFailure.
// A module implements it on its harness value; the suite finds it by type
// assertion, so no module imports this package.
type FailureReplayer interface {
	ReplayFailure(recorded []byte) error
}

// failureKinds are the typed-failure cells: the recorded fixture
// failure/<kind>.recorded must classify as the category.
var failureKinds = []struct {
	kind string
	want providers.ErrorCategory
}{
	{"auth", providers.Auth},
	{"overload", providers.Overload},
	{"quota", providers.Quota},
	{"rate-limit", providers.RateLimit},
}

// failureCells: each recorded failure, replayed by the module and typed by
// its ClassifyFailure, is today's category of this provider, cell
// failure/<kind>.
func failureCells(h harness.Harness, fx Fixtures) []cell {
	llm, _ := harness.As[harness.LLM](h)
	replay, canReplay := harness.As[FailureReplayer](h)
	out := make([]cell, 0, len(failureKinds))
	for _, k := range failureKinds {
		c := cell{id: "failure/" + k.kind}
		raw, missing := readFixture(fx, "failure/"+k.kind+".recorded")
		switch {
		case !canReplay:
			c.status = "the module has no ReplayFailure (conformance.FailureReplayer)"
		case missing != "":
			c.status = missing
		default:
			c.status = failureStatus(h.ID(), llm.ClassifyFailure(replay.ReplayFailure(raw)), k.want)
		}
		out = append(out, c)
	}
	return out
}

func failureStatus(id harness.ID, got providers.Failure, want providers.ErrorCategory) string {
	if got.Category != want || got.Provider != string(id) {
		return fmt.Sprintf("classified as %q of provider %q, want %q of %q", got.Category, got.Provider, want, id)
	}
	return statusPass
}
