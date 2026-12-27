package ollama

import (
	"context"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
)

// This file is the module's localserver.Server facet: its models can run on
// this Mac, so On This Mac Only and the tool loop ask it.

var _ localserver.Server = Module{}

// ServerAddress implements localserver.Server.
func (Module) ServerAddress(ai config.AIConfig) string { return ai.OllamaURL }

// CheckAddress implements localserver.Server.
func (Module) CheckAddress(baseURL string) error { return CheckAddress(baseURL) }

// CheckOnThisMac implements localserver.Server.
func (Module) CheckOnThisMac(ctx context.Context, baseURL, model string) (localserver.State, error) {
	return CheckOnThisMac(ctx, baseURL, model)
}

// CheckLocal implements localserver.Server.
func (Module) CheckLocal(ctx context.Context, baseURL, model string) (localserver.State, error) {
	return CheckLocal(ctx, baseURL, model)
}

// CheckLoaded implements localserver.Server.
func (Module) CheckLoaded(ctx context.Context, baseURL, model string) (localserver.State, error) {
	return CheckLoaded(ctx, baseURL, model)
}

// Look implements localserver.Server.
func (Module) Look(ctx context.Context, baseURL, model string) (names []string, st localserver.State, err error) {
	return Look(ctx, baseURL, model)
}

// Version implements localserver.Server.
func (Module) Version(ctx context.Context, baseURL string) (string, error) {
	return Version(ctx, baseURL)
}

// OtherProgram implements localserver.Server.
func (Module) OtherProgram(ctx context.Context, baseURL string) bool {
	return OtherProgram(ctx, baseURL)
}

// Pull implements localserver.Server.
func (Module) Pull(ctx context.Context, baseURL, model string, progress func(localserver.PullProgress)) error {
	return Pull(ctx, baseURL, model, progress)
}

// SameModel implements localserver.Server.
func (Module) SameModel(a, b string) bool { return SameModel(a, b) }

// HasCloudName implements localserver.Server.
func (Module) HasCloudName(model string) bool { return HasCloudName(model) }

// NewServerGenerator implements localserver.Server.
func (Module) NewServerGenerator(baseURL, model string) digest.Generator {
	return NewGenerator(model, model, baseURL)
}
