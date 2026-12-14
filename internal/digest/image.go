package digest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"watchtower/internal/providers"
)

// ImageGenerator is a Generator backend that can also take one image with
// the prompt. The call runs with no tools and no session, like Generate; the
// reply is the model's text.
type ImageGenerator interface {
	GenerateWithImage(ctx context.Context, systemPrompt, userMessage, imagePath, mediaType string) (string, *Usage, error)
}

// errNotImageCapable is what a wrapper's GenerateWithImage returns when the
// generator it wraps takes no images; ImageCapable says so before a call.
var errNotImageCapable = providers.CapabilityError("", providers.Image, errors.New("the AI provider does not take images"))

// maxImageInput bounds the image file one call sends (the pass downscales
// anything larger before it gets here).
const maxImageInput = 5 << 20

// workDirKey is the context key for WithWorkDir.
type workDirKey struct{}

// WithWorkDir names the root under which GenerateWithImage creates the call's
// own empty 0700 working directory (removed when the call returns), so no
// project or local settings, hooks or MCP config are found where the child
// runs. The media pass passes <workspace>/tmp/media. An image call without it
// fails before starting anything.
func WithWorkDir(ctx context.Context, root string) context.Context {
	return context.WithValue(ctx, workDirKey{}, root)
}

// WorkDirFromContext returns the root WithWorkDir set, for an image
// generator outside this package.
func WorkDirFromContext(ctx context.Context) (string, bool) {
	root, ok := ctx.Value(workDirKey{}).(string)
	return root, ok && root != ""
}

// generatorWrapper is a decorator around another Generator.
type generatorWrapper interface {
	wrappedGenerator() Generator
}

// ImageCapable returns g's image call when g, through any of the daemon's
// wrappers (PooledGenerator, WithCallTimeout), ends in a generator that takes
// images.
func ImageCapable(g Generator, contexts ...context.Context) (ImageGenerator, bool) {
	ctx := context.Background()
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	g = ResolveGenerator(ctx, g)
	if c, ok := g.(interface{ ImageCapability() bool }); ok && !c.ImageCapability() {
		return nil, false
	}
	if w, ok := g.(generatorWrapper); ok {
		if _, ok := ImageCapable(w.wrappedGenerator(), ctx); !ok {
			return nil, false
		}
	}
	ig, ok := g.(ImageGenerator)
	return ig, ok
}

// CheckImageFile requires path to be a regular file within the image input
// cap, so a missing or oversized image fails before any model call starts.
func CheckImageFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening the image: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("reading the image: %w", err)
	}
	if !st.Mode().IsRegular() {
		return errors.New("the image is not a regular file")
	}
	if st.Size() > maxImageInput {
		return fmt.Errorf("the image is over %d bytes", maxImageInput)
	}
	return nil
}

// ReadImage reads the image file, refusing one over maxImageInput.
func ReadImage(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening the image: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxImageInput+1))
	if err != nil {
		return nil, fmt.Errorf("reading the image: %w", err)
	}
	if len(data) > maxImageInput {
		return nil, fmt.Errorf("the image is over %d bytes", maxImageInput)
	}
	return data, nil
}
