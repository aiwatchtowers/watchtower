package harness

import (
	"fmt"
	"reflect"
	"regexp"
	"sync"

	"watchtower/internal/config"
	"watchtower/internal/providers/caps"
)

// idPattern is every harness id: lowercase, starting with a letter, 2 to 32
// characters.
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// registry is the set of registered modules, in registration order (the
// display order).
type registry struct {
	mu   sync.RWMutex
	list []Harness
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

// Lookup is the registered module with id; ErrUnknown for any id no module
// registers, the empty id included.
func Lookup(id ID) (Harness, error) { return global.lookup(id) }

// Resolve is Lookup with the empty legacy id mapped to the configured
// default agent (DefaultID for a config that names none). An unknown id is
// ErrUnknown: it never falls back to the default or the first module.
func Resolve(id ID, cfg *config.Config) (Harness, error) { return global.resolve(id, cfg) }

// All is every registered module, in registration order.
func All() []Harness { return global.all() }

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
	if err := checkFacets(h); err != nil {
		panic(fmt.Sprintf("harness %q: %v", string(id), err))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, have := range r.list {
		if have.ID() == id {
			panic(fmt.Sprintf("harness: duplicate id %q", string(id)))
		}
	}
	r.list = append(r.list, h)
}

func (r *registry) lookup(id ID) (Harness, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, h := range r.list {
		if h.ID() == id {
			return h, nil
		}
	}
	return nil, unknown(id)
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
	return append([]Harness(nil), r.list...)
}

// checkFacets holds a module's Caps to the facets it implements: a cap row
// or flag that only a facet can serve needs that facet, and a facet needs
// its row, so no consumer reading the caps reaches a module that cannot
// answer, and no facet hides behind a zero row.
func checkFacets(h Harness) error {
	c := h.Caps()
	_, llm := As[LLM](h)
	_, session := As[SessionAgent](h)
	hasLLM := c.LLM != (caps.Capabilities{})
	hasSession := !reflect.ValueOf(c.Session).IsZero()
	switch {
	case hasLLM && !llm:
		return fmt.Errorf("Caps.LLM is set but the module does not implement LLM")
	case llm && !hasLLM:
		return fmt.Errorf("the module implements LLM but Caps.LLM is zero")
	case c.Quota && !llm:
		return fmt.Errorf("Caps.Quota is set but the module does not implement LLM")
	case hasSession && !session:
		return fmt.Errorf("Caps.Session is set but the module does not implement SessionAgent")
	case session && !hasSession:
		return fmt.Errorf("the module implements SessionAgent but Caps.Session is zero")
	case c.LaunchViaCLI && !session:
		return fmt.Errorf("Caps.LaunchViaCLI is set but the module does not implement SessionAgent")
	}
	return nil
}
