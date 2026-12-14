package ollama

import (
	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/providers/transport"
)

// The module builds Ollama's generator and querier for transport.For.
var _ transport.Constructors = Module{}

// NewGenerator implements transport.Constructors. An HTTP call has no
// child to isolate.
func (Module) NewGenerator(o transport.Options) digest.Generator {
	light, strong := o.Models("ollama")
	return NewGenerator(light, strong, o.Config.AI.OllamaURL)
}

// NewQuerier implements transport.Constructors: the plain HTTP client, no
// tools, no folder, no child (the tool-bearing ollama chat is the runtime-B
// loop, built in cmd).
func (Module) NewQuerier(o transport.Options) ai.Provider {
	c := NewClient(o.QuerierModel("ollama"), o.Config.AI.OllamaURL)
	if o.ToolEvents {
		c.EmitToolEvents()
	}
	return c
}
