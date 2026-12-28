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
	providers.SetCapsView(func(id string) (caps.Capabilities, bool) { return global.llmCaps(id) })
	providers.SetAccountView(providers.AccountView{
		IDs: func() []string {
			var ids []string
			for _, h := range with[Account](global) {
				ids = append(ids, string(h.ID()))
			}
			return ids
		},
		Row: func(id string) (providers.Account, bool) { return global.account(id) },
	})
	caps.SetRegistryView(caps.RegistryView{
		IDs: func() []string { return global.llmIDs() },
		Row: func(id string) (caps.Capabilities, bool) { return global.llmCaps(id) },
	})
}

// sessionKinds is every registered module with the SessionAgent facet as an
// agent kind, in registration order.
func (r *registry) sessionKinds() []agentkind.Descriptor {
	var out []agentkind.Descriptor
	for _, e := range r.entries() {
		if _, ok := As[SessionAgent](e.h); ok {
			tools, reports := As[ToolCallReporter](e.h)
			out = append(out, agentkind.Descriptor{
				Kind: agentkind.Kind(e.h.ID()), Label: e.info.Label, DisplayName: e.info.DisplayName, Unguarded: e.caps.Unguarded,
				HookPlugin: e.caps.HookPlugin, ReportsToolCalls: reports && tools.ReportsToolCalls(), NotLaunchable: notLaunchable(e.h),
			})
		}
	}
	return out
}

// llmCaps is the transport row of the registered module id, false when no
// module with the LLM facet has that id.
func (r *registry) llmCaps(id string) (caps.Capabilities, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, e := range r.list {
		if e.h.ID() == ID(id) {
			if _, ok := As[LLM](e.h); ok {
				return e.caps.LLM, true
			}
			return caps.Capabilities{}, false
		}
	}
	return caps.Capabilities{}, false
}

// ToolCallReporter is the facet of a session agent whose hooks report each
// tool call's start and end, because none reports a permission prompt: a
// Return of ours waits while a call is open, or while a change of the calls
// may be missing (db.ToolsUnrecorded).
type ToolCallReporter interface {
	ReportsToolCalls() bool
}

// LaunchPending is the facet of a session agent whose launch is not built
// yet: the registry knows the kind (rows, hooks, feeds), but every start,
// default agent and agent flag refuses it with the reason
// (agentkind.Kind.LaunchError).
type LaunchPending interface {
	LaunchPending() string
}

func notLaunchable(h Harness) string {
	if p, ok := As[LaunchPending](h); ok {
		return p.LaunchPending()
	}
	return ""
}

// account is the registered module id's account, false when it has none.
func (r *registry) account(id string) (providers.Account, bool) {
	h, err := r.lookup(ID(id))
	if err != nil {
		return providers.Account{}, false
	}
	a, ok := As[Account](h)
	if !ok {
		return providers.Account{}, false
	}
	return a.Account(), true
}
