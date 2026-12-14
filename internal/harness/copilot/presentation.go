package copilot

import "watchtower/internal/harness"

// Presentation is Copilot's Swift-side row: no session profile until the
// session agent (Task C2), and no plan usage, because the CLI has no
// account-wide read-out of its limits (spec P6, C0 capture 0.7).
func (Module) Presentation() harness.Presentation {
	return harness.Presentation{
		Copy: harness.Copy{
			NotInstalled: "GitHub Copilot CLI is not installed. Install it with `brew install copilot-cli` or `npm install -g @github/copilot`, then run `copilot login`.",
		},
	}
}

var _ harness.Presenter = Module{}
