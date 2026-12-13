package harness

import (
	"watchtower/internal/agentkind"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// agentkind and providers keep their public API during the move (plan
// 2026-12-13-harness-modules-phase0) and become views over the registry:
// a registered module's row wins over their tables, a kind or provider with
// no module keeps its table row. Both sit below this package, so the views
// are handed down here instead of imported there.
func init() {
	agentkind.SetView(func() []agentkind.Descriptor { return global.sessionKinds() })
	providers.SetCapsView(global.llmCaps)
}

// sessionKinds is every registered module with the SessionAgent facet as an
// agent kind, in registration order.
func (r *registry) sessionKinds() []agentkind.Descriptor {
	var out []agentkind.Descriptor
	for _, h := range with[SessionAgent](r) {
		info := h.Info()
		out = append(out, agentkind.Descriptor{
			Kind: agentkind.Kind(h.ID()), Label: info.Label, DisplayName: info.DisplayName,
		})
	}
	return out
}

// llmCaps is the transport row of the registered module id, false when no
// module with the LLM facet has that id.
func (r *registry) llmCaps(id string) (caps.Capabilities, bool) {
	h, err := r.lookup(ID(id))
	if err != nil {
		return caps.Capabilities{}, false
	}
	if _, ok := As[LLM](h); !ok {
		return caps.Capabilities{}, false
	}
	return h.Caps().LLM, true
}
