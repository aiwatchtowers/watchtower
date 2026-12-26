package harness

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sync"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// idPattern is every harness id: lowercase, starting with a letter, 2 to 32
// characters.
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// reserved are ids the pattern allows that name something other than a
// harness: "shell" is the workbench's plain terminal kind.
var reserved = map[ID]bool{"shell": true}

// registry is the set of registered modules, in registration order (the
// display order).
type registry struct {
	mu   sync.RWMutex
	list []entry
	// classes is the tool-class map toolClasses built from list, nil until
	// first read and after any change to list; gen counts those changes, so
	// a map built from an older list is never stored.
	classes map[string]string
	// settings is the settings-directory set settingsDirs built from list,
	// kept as classes is.
	settings map[string]bool
	gen      uint64
}

// changed drops the views built from list. Call it with mu held.
func (r *registry) changed() {
	r.classes, r.settings = nil, nil
	r.gen++
}

// entry is a registered module with the rows it declared at Register. The
// views (views.go) serve these copies, never call back into the module: a
// module may build its rows from agentkind's or providers' tables, and a
// view calling Info or Caps on every read would then recurse into itself.
type entry struct {
	h    Harness
	info Info
	caps Caps
}

func newRegistry() *registry { return &registry{} }

// global is the program's registry: the modules' init functions fill it
// before main runs, so every later read sees the whole set.
var global = newRegistry()

// Register adds a module to the program's registry; a module calls it from
// its init. It panics on a duplicate id, an id outside idPattern, or Caps
// that promise a facet the module does not implement (or the reverse), so
// a bad module fails at start and in its unit test, never in use.
func Register(h Harness) { global.register(h) }

// RegisterTemporary is Register for a test's fake module: it returns the
// function that removes the module again, so the program's registry holds
// only its real modules after the test. Only tests call it, through
// internal/harness/harnesstest.
func RegisterTemporary(h Harness) (unregister func()) {
	global.register(h)
	id := h.ID()
	return func() { global.unregister(id) }
}

// Lookup is the registered module with id; ErrUnknown for any id no module
// registers, the empty id included.
func Lookup(id ID) (Harness, error) { return global.lookup(id) }

// Resolve is Lookup with the empty legacy id mapped to the configured
// default agent (DefaultID for a config that names none). An unknown id is
// ErrUnknown: it never falls back to the default or the first module.
func Resolve(id ID, cfg *config.Config) (Harness, error) { return global.resolve(id, cfg) }

// All is every registered module, in registration order.
func All() []Harness { return global.all() }

// Order moves the named modules to the front of the registry, in the order
// given; the rest keep their registration order after them. Go runs the
// modules' init functions in dependency order, then by import path, so
// registration order alone cannot hold the display order: internal/harness/all
// calls Order from its init, which runs after every module it imports has
// registered. A named id no module registers is skipped (a build may ship
// without it); a duplicate or malformed id panics, as Register does.
func Order(ids ...ID) { global.order(ids) }

// As is h's facet T, false when h does not implement it.
func As[T any](h Harness) (T, bool) {
	t, ok := h.(T)
	return t, ok
}

// With is every registered module implementing facet T, in registration
// order.
func With[T any]() []Harness { return with[T](global) }

func with[T any](r *registry) []Harness {
	var out []Harness
	for _, h := range r.all() {
		if _, ok := As[T](h); ok {
			out = append(out, h)
		}
	}
	return out
}

func (r *registry) register(h Harness) {
	id := h.ID()
	if !idPattern.MatchString(string(id)) {
		panic(fmt.Sprintf("harness: bad id %q (want %s)", string(id), idPattern))
	}
	if reserved[id] {
		panic(fmt.Sprintf("harness: bad id %q (reserved)", string(id)))
	}
	e := entry{h: h, info: h.Info(), caps: h.Caps()}
	if err := checkFacets(h, e.caps); err != nil {
		panic(fmt.Sprintf("harness %q: %v", string(id), err))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, have := range r.list {
		if have.h.ID() == id {
			panic(fmt.Sprintf("harness: duplicate id %q", string(id)))
		}
	}
	r.list = append(r.list, e)
	r.changed()
}

func (r *registry) unregister(id ID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = slices.DeleteFunc(r.list, func(e entry) bool { return e.h.ID() == id })
	r.changed()
}

func (r *registry) order(ids []ID) {
	seen := make(map[ID]bool, len(ids))
	for _, id := range ids {
		if !idPattern.MatchString(string(id)) {
			panic(fmt.Sprintf("harness: bad id %q in order (want %s)", string(id), idPattern))
		}
		if seen[id] {
			panic(fmt.Sprintf("harness: duplicate id %q in order", string(id)))
		}
		seen[id] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]entry, 0, len(r.list))
	for _, id := range ids {
		for _, e := range r.list {
			if e.h.ID() == id {
				out = append(out, e)
			}
		}
	}
	for _, e := range r.list {
		if !seen[e.h.ID()] {
			out = append(out, e)
		}
	}
	r.list = out
	r.changed()
}

// entries is a copy of the registered entries, in registration order.
func (r *registry) entries() []entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]entry(nil), r.list...)
}

func (r *registry) lookup(id ID) (Harness, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, e := range r.list {
		if e.h.ID() == id {
			return e.h, nil
		}
	}
	return nil, Unknown(id)
}

func (r *registry) resolve(id ID, cfg *config.Config) (Harness, error) {
	if id == "" {
		id = DefaultID
		if cfg != nil && cfg.Workbench.DefaultAgent != "" {
			id = ID(cfg.Workbench.DefaultAgent)
		}
	}
	return r.lookup(id)
}

func (r *registry) all() []Harness {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Harness, len(r.list))
	for i, e := range r.list {
		out[i] = e.h
	}
	return out
}

// checkFacets holds a module's Caps to the facets it implements: a cap row
// or flag that only a facet can serve needs that facet, and a facet needs
// its row, so no consumer reading the caps reaches a module that cannot
// answer, and no facet hides behind a zero row.
func checkFacets(h Harness, c Caps) error {
	_, llm := As[LLM](h)
	_, session := As[SessionAgent](h)
	_, lines := As[NativeLines](h)
	_, gated := As[GatedChild](h)
	_, row := As[ProviderRow](h)
	hasLLM := c.LLM != (caps.Capabilities{})
	hasSession := !reflect.ValueOf(c.Session).IsZero()
	switch {
	case hasLLM && !llm:
		return fmt.Errorf("Caps.LLM is set but the module does not implement LLM")
	case llm && !hasLLM:
		return fmt.Errorf("the module implements LLM but Caps.LLM is zero")
	case row && !llm:
		return fmt.Errorf("the module implements ProviderRow but not LLM")
	case c.Quota && !llm:
		return fmt.Errorf("Caps.Quota is set but the module does not implement LLM")
	case hasSession && !session:
		return fmt.Errorf("Caps.Session is set but the module does not implement SessionAgent")
	case session && !hasSession:
		return fmt.Errorf("the module implements SessionAgent but Caps.Session is zero")
	case c.LaunchViaCLI && !session:
		return fmt.Errorf("Caps.LaunchViaCLI is set but the module does not implement SessionAgent")
	case lines != (c.Session.NativeRoute != ""):
		return fmt.Errorf("Caps.Session.NativeRoute is %q but NativeLines implemented is %v", c.Session.NativeRoute, lines)
	case gated != c.LLM.ChatGate:
		return fmt.Errorf("Caps.LLM.ChatGate is %v but GatedChild implemented is %v (the gate reads the child's PATH from it)", c.LLM.ChatGate, gated)
	case c.Quota != c.LLM.Quota:
		return fmt.Errorf("Caps.Quota disagrees with Caps.LLM.Quota (the fallback reads one, the quota status the other)")
	}
	return nil
}
